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
	"os"
	"time"

	"github.com/0990/gotun/pkg/linkprobe"
)

// 独立的单跳消息只在显式启用的 GCM 入口本地消费。请求与应答等长、方向分离。
const hopPrefix = "GOTUN-HOP-1"
const hopBody = len(hopPrefix) + 1 + 8 + 16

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

// 地址和凭据只来自部署环境，管理页面只保存别名，禁止自动跳转或携带凭据访问任意 URL。
func remoteURL(alias, name string) (string, error) {
	u, err := url.Parse(os.Getenv("GOTUN_HOP_" + alias))
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && !(u.Scheme == "http" && net.ParseIP(u.Hostname()).IsLoopback())) {
		return "", errors.New("请为下游节点配置 HTTPS 地址或本机回环 HTTP 地址")
	}
	u.Path = "/api/link/hop"
	u.RawPath = ""
	u.RawQuery = url.Values{"name": {name}}.Encode()
	return u.String(), nil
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

func (l *linkMonitor) remote(ctx context.Context, t *linkprobe.Tracker) {
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	var last int64
	for ctx.Err() == nil {
		h, err := l.fetchHop(ctx)
		if ctx.Err() != nil {
			return
		}
		if err == nil && h.At == last {
			err = errors.New("下游尚无新样本")
		}
		l.remoteMu.Lock()
		if err != nil {
			l.remoteError = err.Error()
		} else {
			l.remoteError = ""
		}
		l.remoteMu.Unlock()
		if err == nil {
			last = h.At
			a := linkprobe.Sample{At: time.Now(), RTT: time.Duration(h.RTT) * time.Millisecond}
			if h.Failed {
				a.Error = "下游单跳探测失败"
			}
			t.Add(a)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}
func (l *linkMonitor) fetchHop(ctx context.Context) (HopSample, error) {
	var h HopSample
	target, err := remoteURL(l.cfg.Probe.RemoteNode, l.cfg.Probe.RemoteTunnel)
	if err != nil {
		return h, err
	}
	token := os.Getenv("GOTUN_HOP_TOKEN")
	if len(token) < 24 {
		return h, errors.New("下游查询令牌未配置或过短")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return h, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r, err := client.Do(req)
	if err != nil {
		return h, errors.New("下游节点连接失败")
	}
	defer r.Body.Close()
	if r.StatusCode != 200 {
		return h, fmt.Errorf("下游查询返回 HTTP %d", r.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 2048)).Decode(&h); err != nil {
		return h, errors.New("下游响应无效")
	}
	age := time.Since(time.UnixMilli(h.At))
	if age > 30*time.Second || age < -30*time.Second || h.RTT < 0 || h.RTT > 60000 {
		return h, errors.New("下游样本已过期或无效")
	}
	return h, nil
}
