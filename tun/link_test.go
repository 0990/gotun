package tun

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/0990/gotun/pkg/linkprobe"
	"github.com/0990/gotun/server/echo"
	"golang.org/x/net/dns/dnsmessage"
)

func reserveLinkUDP(t *testing.T) string {
	t.Helper()
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().String()
}

func TestLinkTwoHopEchoAndDNS(t *testing.T) {
	upstream, port := startSocks5X(t)
	defer upstream.Close()
	// Echo 同时监听 TCP 和 UDP，Windows 分配的 TCP 端口可能落在 UDP 保留区。
	var target string
	var srv *echo.Server
	var err error
	for range 10 {
		target = fmt.Sprintf("127.0.0.1:%d", 49152+rand.IntN(16384))
		srv = echo.NewServer(target)
		if err = srv.Run(); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	dns, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer dns.Close()
	go func() {
		b := make([]byte, 1024)
		n, addr, err := dns.ReadFrom(b)
		if err != nil {
			return
		}
		var q dnsmessage.Message
		if q.Unpack(b[:n]) != nil || len(q.Questions) != 1 {
			return
		}
		q.Response = true
		q.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: q.Questions[0].Name, Class: dnsmessage.ClassINET, TTL: 5}, Body: &dnsmessage.AResource{A: [4]byte{127, 0, 0, 1}}}}
		a, _ := q.Pack()
		dns.WriteTo(a, addr)
	}()
	m := NewManager(t.TempDir())
	if err := m.OpenProbeHistory(); err != nil {
		t.Fatal(err)
	}
	defer m.CloseProbeHistory()
	defer func() {
		for _, s := range m.AllService() {
			s.Close()
		}
	}()
	add := func(c Config) *Server {
		t.Helper()
		if err := m.AddService(c, true); err != nil {
			t.Fatal(err)
		}
		s, _ := m.GetService(c.Name)
		return s.(*Server)
	}
	remote := fmt.Sprintf("127.0.0.1:%d", port)
	relayTCP, relayUDP := reserveTCPAddr(t), reserveLinkUDP(t)
	exitTCP, exitUDP := reserveTCPAddr(t), reserveLinkUDP(t)
	localUDP := reserveLinkUDP(t)
	_, uport, _ := net.SplitHostPort(localUDP)
	add(Config{Name: "exit-tcp", Input: "tcp@" + exitTCP, Output: "tcp@" + remote, InDecryptMode: "gcm", InDecryptKey: "b"})
	add(Config{Name: "relay-tcp", Input: "tcp@" + relayTCP, Output: "tcp@" + exitTCP, InDecryptMode: "gcm", InDecryptKey: "a", OutCryptMode: "gcm", OutCryptKey: "b"})
	add(Config{Name: "exit-udp", Input: "udp@" + exitUDP, Output: "udp@" + remote, InDecryptMode: "gcm", InDecryptKey: "b", Probe: LinkConfig{HopReply: true}})
	add(Config{Name: "relay-udp", Input: "udp@" + relayUDP, Output: "udp@" + exitUDP, InDecryptMode: "gcm", InDecryptKey: "a", OutCryptMode: "gcm", OutCryptKey: "b", Probe: LinkConfig{HopReply: true, UDPHop: true}})
	tcp := add(Config{Name: "member", Input: "socks5x@" + reserveTCPAddr(t), Output: "tcp@" + relayTCP, InProtoCfg: fmt.Sprintf(`{"username":"user","password":"pass","udp_advertised_ip":"127.0.0.1","udp_advertised_port":%s}`, uport), OutCryptMode: "gcm", OutCryptKey: "a", Probe: LinkConfig{Enabled: true, Target: target, IntervalMS: 120}})
	udp := add(Config{Name: "datagram", Input: "udp@" + localUDP, Output: "udp@" + relayUDP, OutCryptMode: "gcm", OutCryptKey: "a", Probe: LinkConfig{Enabled: true, Target: target, IntervalMS: 120, SocksMember: "member", UDPHop: true, DNS: dns.LocalAddr().String()}})
	end := time.Now().Add(6 * time.Second)
	for _, tr := range []*linkprobe.Tracker{tcp.links.series["echo"], tcp.links.series["first"], udp.links.series["echo"], udp.links.series["hop"], udp.links.series["dns"]} {
		for time.Now().Before(end) {
			if s := tr.Snapshot(time.Now()); s.Count > s.Failed {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if v := tr.Snapshot(time.Now()); v.Count == v.Failed {
			t.Fatalf("多跳验证失败 %+v，详情 %+v", v, m.Links())
		}
	}
	if h, ok := m.LocalHop("relay-udp"); !ok || h.Failed {
		t.Fatalf("上游 UDP 单跳异常 %+v", h)
	}
	if err := m.SetServiceDisabled("datagram", true); err != nil {
		t.Fatal(err)
	}
	if udp.links.ctx.Err() == nil {
		t.Fatal("未取消 UDP 探测")
	}
	if err := m.history.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	h, err := m.LinkHistory(context.Background(), udp.cfg.UUID, time.Hour)
	if err != nil || len(h.Trends) < 3 {
		t.Fatalf("历史丢失 %+v %v", h, err)
	}
}

func TestLinkHopSecurityAndRemote(t *testing.T) {
	now := time.Now()
	b := hopRequest("key", now)
	saved := bytes.Clone(b)
	if hopReply(b, "invalid", now) || !bytes.Equal(b, saved) || hopReply(b, "key", now.Add(2*time.Minute)) {
		t.Fatal("错误签名、过期报文或破坏业务载荷")
	}
	if !hopReply(b, "key", now) || hopReply(b, "key", now) {
		t.Fatal("应答必须校验方向")
	}
	token := strings.Repeat("a", 30)
	t.Setenv("GOTUN_HOP_TOKEN", token)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token || r.URL.Query().Get("name") != "中转" {
			t.Error("认证或隧道名错误")
		}
		json.NewEncoder(w).Encode(HopSample{At: now.UnixMilli(), RTT: 39})
	}))
	defer srv.Close()
	t.Setenv("GOTUN_HOP_TEST", srv.URL)
	l := &linkMonitor{mgr: NewManager(t.TempDir()), cfg: Config{Probe: LinkConfig{RemoteNode: "TEST", RemoteTunnel: "中转"}}}
	if h, err := l.fetchHop(t.Context()); err != nil || h.RTT != 39 {
		t.Fatal(h, err)
	}
	t.Setenv("GOTUN_HOP_TEST", "http://example.org")
	if _, err := l.fetchHop(t.Context()); err == nil {
		t.Fatal("非回环明文地址不应允许")
	}
}

func TestLinkHTTPConnect(t *testing.T) {
	const target = "[::1]:8082"
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.RequestURI != target || r.Host != target {
			t.Errorf("CONNECT 目标错误: %s %s %s", r.Method, r.RequestURI, r.Host)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		c, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		io.WriteString(c, "HTTP/1.0 200 OK\r\n\r\n")
		io.Copy(c, rw.Reader)
	}))
	defer proxy.Close()
	cfg := Config{Input: "tcp@127.0.0.1:3128", Output: "tcp@" + proxy.Listener.Addr().String(), Probe: LinkConfig{Enabled: true, HTTPConnect: true, Target: target}}
	if err := cfg.validateLink(); err != nil {
		t.Fatal(err)
	}
	l := &linkMonitor{proto: TCP, cfg: cfg, addr: proxy.Listener.Addr().String()}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	c, err := l.dialTCP(ctx)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(2 * time.Second))
	for _, msg := range []string{"第一包", "第二包"} {
		if _, err := io.WriteString(c, msg); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, len(msg))
		if _, err := io.ReadFull(c, buf); err != nil || string(buf) != msg {
			t.Fatalf("回声不匹配: %q %v", buf, err)
		}
	}
}

func TestLinkHTTPConnectFailure(t *testing.T) {
	for _, code := range []int{407, 502, 0} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if code == 0 {
					<-r.Context().Done()
					return
				}
				w.WriteHeader(code)
			}))
			defer proxy.Close()
			l := &linkMonitor{proto: TCP, addr: proxy.Listener.Addr().String(), cfg: Config{Probe: LinkConfig{HTTPConnect: true, Target: "127.0.0.1:8082"}}}
			ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
			defer cancel()
			c, err := l.dialTCP(ctx)
			if c != nil || err == nil || code != 0 && !strings.Contains(err.Error(), fmt.Sprint(code)) {
				t.Fatalf("代理未建立隧道时必须拒绝探测: %v %v", c, err)
			}
		})
	}
}

func TestLinkEchoInterval(t *testing.T) {
	if interval := (LinkConfig{}).options().Interval; interval != 2*time.Second {
		t.Fatalf("默认回声间隔为 %v，期望 2 秒", interval)
	}
	if interval := (LinkConfig{IntervalMS: 500}).options().Interval; interval != 500*time.Millisecond {
		t.Fatalf("已配置的回声间隔为 %v，期望 500 毫秒", interval)
	}
}

func TestLinkGuardrails(t *testing.T) {
	for _, c := range []Config{
		{Input: "tcp@127.0.0.1:3128", Output: "tcp@127.0.0.1:80", Probe: LinkConfig{Enabled: true, HTTPConnect: true}},
		{Input: "tcp@127.0.0.1:3128", Output: "tcp@127.0.0.1:80", Probe: LinkConfig{Enabled: true, HTTPConnect: true, Target: "127.0.0.1:8082\r\nX: 1"}},
		{Input: "tcp@127.0.0.1:3128", Output: "tcp@127.0.0.1:80", Probe: LinkConfig{Enabled: true, HTTPConnect: true, Target: "127.0.0.1:8082", EchoOnly: true}},
		{Input: "udp@127.0.0.1:3128", Output: "udp@127.0.0.1:80", Probe: LinkConfig{Enabled: true, HTTPConnect: true, Target: "127.0.0.1:8082"}},
		{Input: "tcp@127.0.0.1:9999", Output: "tcp@127.0.0.1:80", Probe: LinkConfig{Enabled: true}},
		{Input: "udp@127.0.0.1:9999", Output: "udp@127.0.0.1:80", Probe: LinkConfig{UDPHop: true}},
		{Input: "socks5x@127.0.0.1:9999", Output: "tcp@127.0.0.1:80", Probe: LinkConfig{Enabled: true, Target: "127.0.0.1:8082", IntervalMS: -1}},
	} {
		if c.validateLink() == nil {
			t.Errorf("误接受 %+v", c)
		}
	}
	if localUDPMatch("udp@0.0.0.0:1080", "192.0.2.34:1080") || localUDPMatch("udp@127.0.0.1:1080", "127.0.0.1:1090") {
		t.Fatal("不应通过错误 UDP 线路探测")
	}
}

func scoreServer(name string, now time.Time, poor bool) *Server {
	tr := &linkprobe.Tracker{}
	for i := 0; i < 80; i++ {
		p := linkprobe.Sample{At: now.Add(time.Duration(i-79) * time.Second), RTT: 60 * time.Millisecond}
		if poor && i%4 == 0 {
			p.RTT = time.Second
			p.Error = "超时"
			p.Timeout = true
		}
		tr.Add(p)
	}
	s := &Server{outputService: outputService{cfg: Config{Name: name}}, links: &linkMonitor{series: map[string]*linkprobe.Tracker{"echo": tr}}}
	s.SetStatus("running")
	return s
}

func TestLinkPolicyModesAndCooldown(t *testing.T) {
	for _, test := range []struct {
		mode                string
		cool, stale, common bool
		want                string
	}{
		{"observe", false, false, false, "a"}, {"auto", false, false, false, "b"}, {"auto", true, false, false, "a"}, {"auto", false, true, false, "a"}, {"auto", false, false, true, "a"},
	} {
		q, now := qualityMonitorForTest(t)
		q.cfg.Quality.LinkMode = test.mode
		if test.cool {
			q.lastSwitch = now
		}
		q.states["a"].service = scoreServer("a", now, true)
		when := now
		if test.stale {
			when = now.Add(-30 * time.Second)
		}
		q.states["b"].service = scoreServer("b", when, false)
		q.states["b"].ConsecutiveNormal = 3
		status := routeProbeNormal
		if test.common {
			status = routeProbeFailed
		}
		qualityRound(q, status, status, now)
		if q.current != test.want {
			t.Errorf("%+v 选中 %s", test, q.current)
		}
	}
}

func TestLinkDecisionAudit(t *testing.T) {
	q, now := qualityMonitorForTest(t)
	q.cfg.UUID = "route"
	q.cfg.Quality.LinkMode = "observe"
	q.mgr = NewManager(t.TempDir())
	if err := q.mgr.OpenProbeHistory(); err != nil {
		t.Fatal(err)
	}
	defer q.mgr.CloseProbeHistory()
	q.mgr.routes["route"] = &routeService{cfg: q.cfg}
	for _, name := range []string{"a", "b"} {
		s := scoreServer(name, now, name == "a")
		s.cfg.UUID = name
		q.states[name].service = s
		q.states[name].ConsecutiveNormal = 3
	}
	qualityRound(q, routeProbeNormal, routeProbeNormal, now)
	q.cfg.Quality.LinkMode = "auto"
	qualityRound(q, routeProbeNormal, routeProbeNormal, now)
	qualityRound(q, routeProbeFailed, routeProbeFailed, now)
	if err := q.mgr.history.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	events, err := q.mgr.LinkDecisions(t.Context(), "route")
	if err != nil || len(events) != 4 {
		t.Fatalf("选路记录缺失 %v %+v", err, events)
	}
	var suggestions, applied, actual, common int
	for _, e := range events {
		if e.Step == -2 {
			actual++
			continue
		}
		var d linkDecision
		if err := json.Unmarshal(e.Data, &d); err != nil {
			t.Fatal(err)
		}
		if d.From != d.To {
			suggestions++
		}
		if d.Applied {
			applied++
		}
		if strings.Contains(d.Reason, "共同失败") {
			common++
		}
	}
	if actual != 1 || suggestions != 2 || applied != 1 || common != 1 {
		t.Fatalf("建议、切换与共同故障没有分开记录 %+v", events)
	}
}

func TestLinkIndependentUDP(t *testing.T) {
	q, now := qualityMonitorForTest(t)
	q.cfg.Quality.LinkMode = "auto"
	q.cfg.Quality.IndependentUDP = true
	q.mgr = NewManager(t.TempDir())
	for i, name := range []string{"a", "b"} {
		s := scoreServer(name, now, false)
		s.cfg.Input = "socks5x@127.0.0.1:9000"
		s.cfg.InProtoCfg = fmt.Sprintf(`{"udp_advertised_port":%d,"udp_advertised_ip":"127.0.0.1"}`, 9001+i)
		q.states[name].service = s
		q.mgr.services[name] = s
		u := scoreServer(name+"-udp", now, name == "a")
		u.links.proto = UDP
		u.cfg.Input = fmt.Sprintf("udp@127.0.0.1:%d", 9001+i)
		u.cfg.Probe = LinkConfig{Enabled: true, SocksMember: name}
		q.mgr.services[u.cfg.Name] = u
	}
	qualityRound(q, routeProbeNormal, routeProbeNormal, now)
	if q.current != "a" || q.udpCurrent != "b" {
		t.Fatalf("TCP %s，UDP %s", q.current, q.udpCurrent)
	}
	// 验证新会话实际通告备用 UDP 端口，原有成员配置保持不变。
	upstream, port := startSocks5X(t)
	defer upstream.Close()
	cfg := q.states["a"].service.Cfg()
	cfg.Output = fmt.Sprintf("tcp@127.0.0.1:%d", port)
	primary, err := NewServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer primary.Close()
	if err := primary.output.Run(); err != nil {
		t.Fatal(err)
	}
	client, server := net.Pipe()
	client.SetDeadline(time.Now().Add(3 * time.Second))
	done := make(chan bool, 1)
	go func() { defer server.Close(); done <- q.forwardWithUDP(server, primary) }()
	got, err := associate(client, InProtoSocks5X{})
	client.Close()
	if err != nil || got != "127.0.0.1:9002" || !<-done {
		t.Fatalf("UDP 独立通告 %s %v", got, err)
	}
	if primary.input.(*inputSocks5X).cfg.UDPAdvertisedPort != 9001 {
		t.Fatal("污染原成员通告")
	}
	delete(q.mgr.services, "b-udp")
	if q.forwardWithUDP(nil, primary) {
		t.Fatal("已删除的 UDP 隧道不应继续被选择")
	}
}
