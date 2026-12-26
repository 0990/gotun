package tun

import (
	"context"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/0990/gotun/core"
	"github.com/0990/gotun/pkg/stats"
	"github.com/prometheus/client_golang/prometheus"
)

func TestTCPMuxPoolConfig(t *testing.T) {
	for _, tc := range []struct {
		raw      string
		min, max int
	}{
		{"", 2, 50}, {`{}`, 2, 50}, {`{"mux_conn":10}`, 10, 10},
		{`{"mux_min_conn":1}`, 1, 50}, {`{"mux_max_conn":100}`, 2, 100},
		{`{"mux_conn":8,"mux_min_conn":3,"mux_max_conn":6}`, 3, 6},
		{`{"mux_min_conn":2,"mux_max_conn":2}`, 2, 2},
	} {
		out, err := NewOutput("lab", "tcp_mux@localhost:1", "", tc.raw, nil, nil)
		if err != nil {
			t.Fatal(tc.raw, err)
		}
		o := out.(*Output)
		if o.pool == nil || len(o.makerPools) != tc.min || o.extend.MuxMaxConn != tc.max || o.extend.MuxMinConn != tc.min {
			t.Fatalf("配置 %s 未生效: %+v", tc.raw, o.extend)
		}
		_ = o.Close()
	}
	for _, raw := range []string{`{`, `null`, `{"mux_min_conn":null}`, `{"mux_min_conn":0}`, `{"mux_max_conn":-1}`, `{"mux_min_conn":8,"mux_max_conn":4}`, `{"mux_min_conn":1.2}`, `{"mux_conn":-1}`} {
		if _, err := NewOutput("lab", "tcpmux@localhost:1", "", raw, nil, nil); err == nil {
			t.Fatalf("错误配置未被拒绝: %s", raw)
		}
	}
	for _, proto := range []string{"quic", "kcp_mux", "kcpx_mux"} {
		out, err := NewOutput("lab", proto+"@localhost:1", "", `{"mux_conn":3,"mux_min_conn":1}`, nil, nil)
		if err != nil || out.(*Output).pool != nil || len(out.(*Output).makerPools) != 3 {
			t.Fatal(proto, err)
		}
	}
}

func adaptiveOutput(t *testing.T, raw string) *Output {
	t.Helper()
	in := muxTestInput(t, "127.0.0.1:0", func(s core.IStream) { defer s.Close(); _, _ = io.Copy(s, s) })
	out, err := NewOutput("lab", "tcp_mux@"+in.listener.(net.Listener).Addr().String(), "", raw, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close() })
	return out.(*Output)
}

func waitPool(t *testing.T, p *tcpMuxPool, ready, draining int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		p.mu.Lock()
		r, d, changing := 0, 0, 0
		for _, s := range p.slots {
			switch s.state {
			case poolReady:
				r++
			case poolDraining:
				d++
			case poolConnecting, poolClosing:
				changing++
			}
		}
		p.mu.Unlock()
		if r == ready && d == draining && changing == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("就绪 %d，排空 %d，切换中 %d，预期 %d/%d", r, d, changing, ready, draining)
		}
		time.Sleep(time.Millisecond)
	}
}

// 以虚拟时间驱动相同的采样逻辑，不让测试实际等待两分钟。
func poolTick(p *tcpMuxPool, delta time.Duration) {
	p.mu.Lock()
	now := p.lastSample.Add(delta)
	p.mu.Unlock()
	p.maintain(now)
}

func checkPoolEvent(t *testing.T, r *prometheus.Registry, action, reason string, want float64) {
	t.Helper()
	n := muxCounterValue(t, r, "pool_events_total", map[string]string{"tunnel": "lab", "action": action, "reason": reason})
	if n != want {
		t.Fatalf("事件 %s/%s 次数 %v，预期 %v", action, reason, n, want)
	}
}

func openMany(t *testing.T, get func() (core.IStream, error), n int) {
	t.Helper()
	for range n {
		s, err := get()
		if err != nil {
			t.Fatal(err)
		}
		_ = s.Close()
	}
}

func TestTCPMuxPoolGrowDrainResume(t *testing.T) {
	_, r := startMuxTest(t, 3)
	o := adaptiveOutput(t, `{"mux_min_conn":1,"mux_max_conn":2}`)
	if err := o.Run(); err != nil {
		t.Fatal(err)
	}
	p := o.pool
	openMany(t, o.GetProbeStream, 35)
	openMany(t, o.GetBandwidthStream, 35)
	poolTick(p, time.Second)
	waitPool(t, p, 1, 0)
	openMany(t, o.GetStream, 40)
	poolTick(p, time.Second)
	waitPool(t, p, 2, 0)
	checkPoolEvent(t, r, "grow", "burst", 1)
	checkPoolEvent(t, r, "ready", "growth", 1)
	openMany(t, o.GetStream, 80)
	poolTick(p, 2*time.Second)
	waitPool(t, p, 2, 0)
	checkPoolEvent(t, r, "suppress", "limit", 1)
	// 每槽保留一个业务流，验证缩容只停止分配，不会中断现有流。
	var held []core.IStream
	for range 2 {
		s, err := o.GetStream()
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, s)
	}
	poolTick(p, time.Second)
	poolTick(p, muxShrinkDelay-time.Second)
	waitPool(t, p, 2, 0)
	poolTick(p, time.Second)
	waitPool(t, p, 1, 1)
	for _, s := range held {
		if _, err := s.Write([]byte("ok")); err != nil {
			t.Fatal(err)
		}
		_ = s.SetReadDeadline(time.Now().Add(time.Second))
		b := make([]byte, 2)
		if _, err := io.ReadFull(s, b); err != nil || string(b) != "ok" {
			t.Fatal("排空期间回声失败", err)
		}
	}
	openMany(t, o.GetStream, 40)
	poolTick(p, time.Second)
	waitPool(t, p, 2, 0)
	checkPoolEvent(t, r, "resume", "burst", 1)
	for _, s := range held {
		_ = s.Close()
	}
	poolTick(p, time.Second)
	poolTick(p, muxShrinkDelay)
	waitPool(t, p, 1, 1)
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		poolTick(p, time.Second)
		if muxGauge(t, r, "connections", "dial", "all", "") == 1 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	waitPool(t, p, 1, 0)
	checkPoolEvent(t, r, "retire", "drained", 1)
	if n := muxCounterValue(t, r, "session_closes_total", map[string]string{"tunnel": "lab", "side": "dial", "slot": "all", "reason": "scale_down"}); n != 1 {
		t.Fatalf("缩容关闭次数 %v", n)
	}
	if n := muxHistogramCount(t, r, "redial_duration_seconds", map[string]string{"tunnel": "lab", "slot": "all", "result": "success"}); n != 0 {
		t.Fatal("扩缩容被计入重拨")
	}
	assertNoHighCardinalityLabels(t, r)
	_ = o.Close()
	families, err := r.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() == "gotun_tcpmux_pool_connections" {
			t.Fatal("关闭后仍有连接池状态")
		}
	}
}

func TestTCPMuxPoolHeavyWithoutMonitor(t *testing.T) {
	o := adaptiveOutput(t, `{"mux_min_conn":1,"mux_max_conn":3}`)
	if err := o.Run(); err != nil {
		t.Fatal(err)
	}
	s, err := o.GetStream()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for range 2 {
		b := make([]byte, muxHeavyRate)
		if _, err := s.Write(b); err != nil {
			t.Fatal(err)
		}
		_ = s.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.ReadFull(s, b); err != nil {
			t.Fatal(err)
		}
		poolTick(o.pool, time.Second)
	}
	waitPool(t, o.pool, 2, 0)
	for range 3 {
		next, err := o.GetStream()
		if err != nil {
			t.Fatal(err)
		}
		_ = next.Close()
		if next.LocalAddr().String() == s.LocalAddr().String() {
			t.Fatal("未避让大流量连接")
		}
	}
}

func TestTCPMuxPoolGrowthFailureAndShutdown(t *testing.T) {
	_, r := startMuxTest(t, 0)
	o := adaptiveOutput(t, `{"mux_min_conn":1,"mux_max_conn":3}`)
	entered := make(chan struct{})
	calls := 0
	o.makeStreamMaker = func(ctx context.Context, addr, cfg string, rc, wc stats.Counter) (core.IStreamMaker, error) {
		calls++
		switch calls {
		case 1:
			return dialTCPYamuxBuilder(ctx, addr, cfg, rc, wc)
		case 2:
			return nil, context.DeadlineExceeded
		default:
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		}
	}
	if err := o.Run(); err != nil {
		t.Fatal(err)
	}
	openMany(t, o.GetStream, 40)
	poolTick(o.pool, time.Second)
	waitPool(t, o.pool, 1, 0)
	checkPoolEvent(t, r, "grow_failed", "timeout", 1)
	openMany(t, o.GetStream, 40)
	poolTick(o.pool, time.Second)
	checkPoolEvent(t, r, "grow", "burst", 1)
	openMany(t, o.GetStream, 40)
	poolTick(o.pool, time.Second)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("未启动异步扩容")
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			for range 3 {
				s, err := o.GetStream()
				if err != nil {
					t.Error(err)
					return
				}
				_ = s.Close()
			}
		})
	}
	wg.Wait()
	_ = o.Close()
	if _, err := o.GetStream(); err == nil {
		t.Fatal("关闭后仍可打开流")
	}
}

func TestTCPMuxPoolCongestionAndRecovery(t *testing.T) {
	_, r := startMuxTest(t, 2)
	o := adaptiveOutput(t, "")
	if err := o.Run(); err != nil {
		t.Fatal(err)
	}
	waitPool(t, o.pool, 2, 0)
	var sessions []*TCPYamuxSession
	for _, w := range o.makerPools {
		m, _ := w.GetMaker()
		y := m.(*TCPYamuxSession)
		sessions = append(sessions, y)
		y.socket.mu.Lock()
		y.socket.info = muxTCPInfo{rtt: 0.05, cwnd: 20, hasRetrans: true}
		y.socket.lastOK = time.Now()
		y.socket.valid = true
		y.socket.mu.Unlock()
	}
	poolTick(o.pool, time.Second)
	openMany(t, o.GetStream, 50)
	for _, y := range sessions {
		y.socket.mu.Lock()
		y.socket.info.rtt = 0.8
		y.socket.info.retrans = 1024
		y.socket.mu.Unlock()
	}
	poolTick(o.pool, time.Second)
	waitPool(t, o.pool, 2, 0)
	checkPoolEvent(t, r, "suppress", "congestion", 1)
	families, err := r.Gather()
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]int{}
	for _, f := range families {
		if f.GetName() == "gotun_tcpmux_pool_connections" {
			for _, metric := range f.Metric {
				for _, label := range metric.Label {
					if label.GetName() == "state" {
						states[label.GetValue()] = int(metric.GetGauge().GetValue())
					}
				}
			}
		}
	}
	if states["ready"] != 2 || states["min"] != 2 || states["max"] != 50 || states["congested"] != 2 {
		t.Fatalf("连接池指标异常 %v", states)
	}
	// 不发起新请求也要补足掉线的最小连接数。
	_ = sessions[0].session.Close()
	poolTick(o.pool, time.Second)
	waitPool(t, o.pool, 2, 0)
	if o.makerPools[0].gen.Load() != 2 {
		t.Fatal("未补齐最小连接数")
	}
	if n := muxCounterValue(t, r, "redial_total", map[string]string{"tunnel": "lab", "slot": "all", "result": "success", "reason": "closed"}); n != 1 {
		t.Fatalf("重拨次数 %v", n)
	}
}
