package tun

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/0990/gotun/pkg/linkprobe"
)

// 配置了 GCM 密钥的 UDP 入口自动应答通过认证的单跳请求。请求与应答等长、方向分离。
const hopPrefix = "GOTUN-HOP-1"
const hopBody = len(hopPrefix) + 1 + 8 + 16

const RelayCheckHeader = "X-Gotun-Relay"

func hopSign(b []byte, key string) {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(b[:hopBody])
	copy(b[hopBody:], mac.Sum(nil))
}
func hopRequest(key string, now time.Time) []byte {
	b := make([]byte, hopBody+sha256.Size)
	copy(b, hopPrefix)
	binary.BigEndian.PutUint64(b[len(hopPrefix)+1:], uint64(now.Unix()))
	rand.Read(b[hopBody-16 : hopBody])
	hopSign(b, key)
	return b
}
func hopReply(b []byte, key string, now time.Time) bool {
	if key == "" || len(b) != hopBody+sha256.Size || !bytes.HasPrefix(b, []byte(hopPrefix)) || b[len(hopPrefix)] != 0 {
		return false
	}
	ts := int64(binary.BigEndian.Uint64(b[len(hopPrefix)+1:]))
	if ts < now.Unix()-60 || ts > now.Unix()+60 {
		return false
	}
	tag := bytes.Clone(b[hopBody:])
	hopSign(b, key)
	if !hmac.Equal(tag, b[hopBody:]) {
		copy(b[hopBody:], tag)
		return false
	}
	b[len(hopPrefix)] = 1
	hopSign(b, key)
	return true
}
func (l *linkMonitor) hop(ctx context.Context) error {
	_, addr, _ := parseProtocol(l.cfg.Output)
	c, err := (&net.Dialer{}).DialContext(ctx, "udp", addr)
	if err != nil {
		return err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	c.SetDeadline(deadline)
	b := hopRequest(l.cfg.OutCryptKey, time.Now())
	if _, err = c.Write(b); err != nil {
		return err
	}
	b[len(hopPrefix)] = 1
	hopSign(b, l.cfg.OutCryptKey)
	got := make([]byte, len(b)+1)
	n, err := c.Read(got)
	if err != nil {
		return err
	}
	if !hmac.Equal(got[:n], b) {
		return errors.New("UDP 单跳应答校验失败")
	}
	return nil
}

// 只允许带证书校验的 HTTPS 或本机回环 HTTP。
func relayURL(address string) (*url.URL, error) {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) {
		return nil, errors.New("请填写 HTTPS 管理地址或本机回环 HTTP 地址")
	}
	return u, nil
}

type HopSample struct {
	At     int64 `json:"at"`
	RTT    int64 `json:"rtt"`
	Failed bool  `json:"failed"`
}

func (m *Manager) LocalHop(name string) (HopSample, bool) {
	svc, _ := m.GetService(name)
	s, ok := svc.(*Server)
	if !ok || !memberRunning(s) || s.links == nil {
		return HopSample{}, false
	}
	t := s.links.series["hop"]
	if t == nil {
		return HopSample{}, false
	}
	a, ok := t.Last()
	return HopSample{a.At.UnixMilli(), a.RTT.Milliseconds(), a.Error != ""}, ok
}

type UpstreamHopView struct {
	Stats linkprobe.Stats `json:"stats"`
	Error string          `json:"error,omitempty"`
}

func (m *Manager) RefreshUpstreamHop(ctx context.Context, uuid string) (UpstreamHopView, error) {
	svc, _ := m.GetServiceByUUID(uuid)
	s, ok := svc.(*Server)
	if !ok || !memberRunning(s) || s.links == nil || s.links.series["remote"] == nil {
		return UpstreamHopView{}, errors.New("隧道未运行或未配置上游")
	}
	l := s.links
	t := l.series["remote"]
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(l.ctx, cancel)
	defer stop()
	started := time.Now()
	h, err := l.fetchHop(ctx)

	l.remoteMu.Lock()
	defer l.remoteMu.Unlock()
	if err := ctx.Err(); err != nil {
		return UpstreamHopView{}, err
	}
	if err := l.ctx.Err(); err != nil {
		return UpstreamHopView{}, err
	}
	now := time.Now()
	if !started.Before(l.remoteChecked) {
		l.remoteChecked = started
		l.remoteError = ""
		if err != nil {
			l.remoteError = err.Error()
		} else if h.At != l.remoteSample {
			l.remoteSample = h.At
			a := linkprobe.Sample{At: now, RTT: time.Duration(h.RTT) * time.Millisecond}
			if h.Failed {
				a.Error = "上游单跳探测失败"
			}
			t.Add(a)
		}
	}
	return UpstreamHopView{Stats: t.Snapshot(now), Error: l.remoteError}, nil
}
func (l *linkMonitor) fetchHop(ctx context.Context) (HopSample, error) {
	var h HopSample
	up := l.mgr.relayUpstream(l.cfg.Probe.RemoteNode)
	if up.Address == "" {
		return h, errors.New("请在 RELAY 中配置上游节点")
	}
	r, err := requestRelayHop(ctx, up, url.Values{"name": {l.cfg.Probe.RemoteTunnel}})
	if err != nil {
		return h, err
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return h, fmt.Errorf("上游查询返回 HTTP %d", r.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2048)).Decode(&h); err != nil {
		return h, errors.New("上游响应无效")
	}
	age := time.Since(time.UnixMilli(h.At))
	if age > 30*time.Second || age < -30*time.Second || h.RTT < 0 || h.RTT > 60000 {
		return h, errors.New("上游样本已过期或无效")
	}
	return h, nil
}

func requestRelayHop(ctx context.Context, up relayUpstream, query url.Values) (*http.Response, error) {
	target, err := relayURL(up.Address)
	if err != nil {
		return nil, err
	}
	if len(up.Token) < 24 {
		return nil, errors.New("上游查询令牌未配置或过短")
	}
	target.Path = "/api/link/hop"
	target.RawPath = ""
	target.RawQuery = query.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+up.Token)
	client := http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, err := client.Do(req)
	if err != nil {
		return nil, errors.New("上游节点连接失败")
	}
	return r, nil
}
