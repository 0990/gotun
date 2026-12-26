package tun

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/0990/gotun/core"
	"github.com/hashicorp/yamux"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func startMuxTest(t *testing.T, slots int) (*muxMonitor, *prometheus.Registry) {
	t.Helper()
	reg := prometheus.NewPedanticRegistry()
	t.Cleanup(StartTCPMuxMetrics(reg, slots))
	return currentMuxMonitor.Load(), reg
}

func muxTestInput(t *testing.T, addr string, handler func(core.IStream)) *inputTcpMux {
	t.Helper()
	in, err := NewInputTcpMux(addr, "", NewCommonCounter("lab", "rx"), NewCommonCounter("lab", "tx"))
	if err != nil {
		t.Fatal(err)
	}
	in.name = "lab"
	in.SetOnNewStream(handler)
	if err = in.Run(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close() })
	return in
}

func muxTestOutput(t *testing.T, in *inputTcpMux, n int) *Output {
	t.Helper()
	o, err := NewOutput("lab", "tcpmux@"+in.listener.(net.Listener).Addr().String(), "", fmt.Sprintf(`{"mux_conn":%d}`, n), NewCommonCounter("lab", "rx"), NewCommonCounter("lab", "tx"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = o.Close() })
	return o.(*Output)
}

func muxGauge(t *testing.T, r *prometheus.Registry, name, side, slot, purpose string) float64 {
	t.Helper()
	families, err := r.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() != "gotun_tcpmux_"+name {
			continue
		}
		for _, metric := range f.Metric {
			labels := map[string]string{}
			for _, l := range metric.Label {
				labels[l.GetName()] = l.GetValue()
			}
			if labels["side"] == side && labels["slot"] == slot && labels["purpose"] == purpose && labels["tunnel"] == "lab" {
				return metric.GetGauge().GetValue()
			}
		}
	}
	return -1
}

func TestTCPMuxCountersAndMissingSamples(t *testing.T) {
	m, r := startMuxTest(t, 1)
	// 使用独立采样器，避免模拟读数被定时任务消费。
	fake := &muxMonitor{detail: m.detail, sockets: make(map[*muxSocket]struct{}), rx: m.rx, tx: m.tx, retrans: m.retrans, failures: m.failures}
	r.Unregister(m)
	r.MustRegister(fake)
	t.Cleanup(func() { r.Unregister(fake) })
	info := muxTCPInfo{rtt: .1, cwnd: 23, notsent: 99, hasQueue: true, hasRetrans: true, retrans: 100}
	var fault error
	fake.readInfo = func(net.Conn) (muxTCPInfo, error) { return info, fault }
	check := func(name, slot string, want float64) {
		t.Helper()
		if got := muxGauge(t, r, name, "dial", slot, ""); got != want {
			t.Fatalf("%s/%s = %v，期望 %v", name, slot, got, want)
		}
	}
	s := fake.attach("lab", "dial", 0, &StatsConn{readBytes: 50}, nil)
	s.sample()
	check("tcp_srtt_seconds", "0", .1)
	check("tcp_delivery_bytes_per_second", "0", -1)
	info.retrans += 25
	info.notsent = 1
	s.sample()
	check("tcp_notsent_peak_bytes", "all", 99)
	check("tcp_notsent_bytes", "all", 1)
	fault = errTCPUnsupported
	s.sample()
	check("tcp_srtt_seconds", "0", -1)
	check("sampled_connections", "all", 0)
	if testutil.ToFloat64(m.failures.WithLabelValues("lab", "dial", "0", "unsupported")) != 1 {
		t.Fatal("缺少失败计数")
	}
	s.detach()
	s.detach()
	check("connections", "all", -1)
	if testutil.ToFloat64(m.rx.WithLabelValues("lab", "dial", "all")) != 50 {
		t.Fatal("收包字节数重复累计")
	}
	fault = nil
	info.retrans = 300
	next := fake.attach("lab", "dial", 0, &StatsConn{}, nil)
	next.sample()
	info.retrans += 7
	next.sample()
	other := fake.attach("lab", "dial", 1, &StatsConn{}, nil)
	other.sample()
	check("connections", "all", 2)
	check("connections", "1", -1)
	check("tcp_notsent_bytes", "all", 2)
	if got := testutil.ToFloat64(m.retrans.WithLabelValues("lab", "dial", "all")); got != 32 {
		t.Fatalf("重连增量错误 %v", got)
	}
}

func TestTCPMuxLifecycle(t *testing.T) {
	m, r := startMuxTest(t, 2)
	in := muxTestInput(t, "127.0.0.1:0", func(s core.IStream) { defer s.Close(); _, _ = io.Copy(s, s) })
	o := muxTestOutput(t, in, 2)
	if err := o.Run(); err != nil {
		t.Fatal(err)
	}
	check := func(slot, purpose string, want float64) {
		t.Helper()
		if got := muxGauge(t, r, "active_streams", "dial", slot, purpose); got != want {
			t.Fatalf("槽 %s 用途 %s 活跃流 %v，期望 %v", slot, purpose, got, want)
		}
	}
	check("all", "business", 0)
	var streams []core.IStream
	for _, get := range []func() (core.IStream, error){o.GetStream, o.GetProbeStream, o.GetBandwidthStream} {
		s, err := get()
		if err != nil {
			t.Fatal(err)
		}
		streams = append(streams, s)
		if _, err = s.Write([]byte("ok")); err != nil {
			t.Fatal(err)
		}
		if _, err = io.ReadFull(s, make([]byte, 2)); err != nil {
			t.Fatal(err)
		}
	}
	check("0", "business", 1)
	check("1", "probe", 1)
	check("0", "bandwidth", 1)
	if muxGauge(t, r, "connections", "accept", "all", "") != 2 || muxGauge(t, r, "connections", "accept", "0", "") != -1 {
		t.Fatal("接收端只能汇总")
	}
	for _, s := range m.snapshot() {
		s.sample()
	}
	if runtime.GOOS == "linux" && muxGauge(t, r, "sampled_connections", "accept", "all", "") != 2 {
		t.Fatal("Linux TCP_INFO 读取失败")
	}
	old, _ := o.makerPools[0].GetMaker()
	replacement := o.waitCreateStreamMaker()
	o.makerPools[0].SetMaker(replacement, 0)
	o.makerPools[0].invalidate(old)
	if got, ok := o.makerPools[0].GetMaker(); !ok || got != replacement {
		t.Fatal("迟到的失败关闭了新连接")
	}
	if _, err := old.OpenStream(); err == nil {
		t.Fatal("旧会话仍能打开")
	}
	if old.(*TCPYamuxSession).socket.pending[0].Load() != 0 {
		t.Fatal("失败后仍有预占")
	}
	check("0", "business", 0)
	var wg sync.WaitGroup
	for _, s := range streams {
		for range 4 {
			wg.Go(func() { _ = s.Close() })
		}
	}
	wg.Wait()
	for _, purpose := range muxPurposes {
		check("all", purpose, 0)
	}
	if err := o.Close(); err != nil {
		t.Fatal(err)
	}
	check("all", "business", -1)
	deadline := time.Now().Add(time.Second)
	for len(m.snapshot()) != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if len(m.snapshot()) != 0 {
		t.Fatal("关闭后仍在采样")
	}
}

func TestTCPMuxConcurrentScrape(t *testing.T) {
	m, r := startMuxTest(t, 0)
	in := muxTestInput(t, "127.0.0.1:0", func(s core.IStream) { defer s.Close(); _, _ = io.Copy(s, s) })
	o := muxTestOutput(t, in, 1)
	if err := o.Run(); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 12 {
				s, err := o.GetStream()
				if err != nil {
					t.Error(err)
					return
				}
				if _, err = s.Write([]byte{1}); err != nil {
					t.Error(err)
				}
				if _, err = io.ReadFull(s, make([]byte, 1)); err != nil {
					t.Error(err)
				}
				_ = s.Close()
			}
		})
	}
	wg.Go(func() {
		for range 10 {
			for _, s := range m.snapshot() {
				s.sample()
			}
			if _, err := r.Gather(); err != nil {
				t.Error(err)
			}
		}
	})
	wg.Wait()
	if muxGauge(t, r, "active_streams", "dial", "all", "business") != 0 || muxGauge(t, r, "connections", "dial", "0", "") != -1 {
		t.Fatal("活跃流未归零或默认开启了明细")
	}
	if runtime.GOOS != "linux" {
		if _, err := readMuxTCPInfo(nil); !errors.Is(err, errTCPUnsupported) {
			t.Fatal("不支持的平台应报告缺测")
		}
	}
}

func TestTCPMuxPendingAndShutdown(t *testing.T) {
	m, r := startMuxTest(t, 1)
	a, b := net.Pipe()
	defer b.Close()
	cfg := yamux.DefaultConfig()
	cfg.AcceptBacklog = 1
	cfg.StreamOpenTimeout = 0
	session, err := yamux.Client(a, cfg)
	if err != nil {
		t.Fatal(err)
	}
	y := &TCPYamuxSession{session: session, conn: &StatsConn{Conn: a}}
	y.socket = m.attach("lab", "dial", 0, y.conn, session.CloseChan())
	defer y.Close()
	// 对端读取首个 SYN 但不确认，第二次打开会阻塞在 Yamux 的并发上限。
	go func() { _, _ = io.Copy(io.Discard, b) }()
	first, err := y.OpenStream()
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	done := make(chan error, 1)
	go func() { _, err := y.OpenStream(); done <- err }()
	deadline := time.Now().Add(time.Second)
	for y.socket.pending[0].Load() != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if muxGauge(t, r, "pending_opens", "dial", "0", "business") != 1 {
		t.Fatal("没有观察到等待的打开请求")
	}
	if err := y.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil || y.socket.pending[0].Load() != 0 {
			t.Fatal("关闭时未撤销等待")
		}
	case <-time.After(time.Second):
		t.Fatal("打开请求未退出")
	}
	if len(m.snapshot()) != 0 {
		t.Fatal("关闭后仍有采样对象")
	}
}

func TestTCPMuxProbeMetricsHTTP(t *testing.T) {
	_, r := startMuxTest(t, 1)
	ext := Extend{FrameHeaderEnable: true}
	helper, err := NewCryptoHelper("", "", "", "", ext, ext)
	if err != nil {
		t.Fatal(err)
	}
	in := muxTestInput(t, "127.0.0.1:0", func(s core.IStream) {
		defer s.Close()
		wrapped, role, err := helper.WrapSrcWithRole(s)
		if err != nil || role != streamRoleProbe {
			return
		}
		_ = wrapped.(*FrameStream).ServeControlLoop()
	})
	o := muxTestOutput(t, in, 1)
	if err := o.Run(); err != nil {
		t.Fatal(err)
	}
	ch := NewProbeChannel(o, helper)
	defer ch.Close()
	if _, err = ch.Probe(time.Second); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	promhttp.HandlerFor(r, promhttp.HandlerOpts{}).ServeHTTP(recorder, httptest.NewRequest("GET", "/metrics", nil))
	for _, line := range []string{
		`gotun_tcpmux_probe_duration_seconds_count{result="success",slot="0",tunnel="lab"} 1`,
		`gotun_tcpmux_open_duration_seconds_count{purpose="probe",result="success",tunnel="lab"} 1`,
		`gotun_tcpmux_active_streams{purpose="probe",side="dial",slot="all",tunnel="lab"} 0`,
	} {
		if !strings.Contains(recorder.Body.String(), line) {
			t.Fatalf("缺少指标 %s，HTTP %d", line, recorder.Code)
		}
	}
	if err = in.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for muxGauge(t, r, "connections", "dial", "all", "") != -1 {
		if time.Now().After(deadline) {
			t.Fatal("接收端关闭未释放会话")
		}
		time.Sleep(time.Millisecond)
	}
}
