package tun

import (
	"io"
	"net"
	"testing"
	"time"
)

func TestTCPMuxPingThresholds(t *testing.T) {
	var h muxPingHealth
	for _, tc := range []struct {
		ms       int
		isolated bool
	}{
		{40, false}, {300, false}, {45, false}, // 偶发抖动
		{300, false}, {310, true}, {45, true}, {320, true},
		{50, true}, {60, false}, // 连续恢复
		{750, true}, {50, true}, {60, false},
		{-1, true},
	} {
		h.record(time.Duration(tc.ms) * time.Millisecond)
		if h.isolated != tc.isolated {
			t.Fatalf("耗时 %d ms 后隔离状态不符：%+v", tc.ms, h)
		}
	}
	var long muxPingHealth
	for _, ms := range []int{200, 500, 500} {
		long.record(time.Duration(ms) * time.Millisecond)
	}
	if long.isolated {
		t.Fatal("长延迟线路未使用独立基线")
	}
	long.record(time.Second)
	if !long.isolated {
		t.Fatal("长延迟线路未隔离严重卡顿")
	}
}

// 将一个在途 Ping 推到判定时限之外，随后通过真实的 Yamux 回包恢复。
func TestTCPMuxPingStallAndRecovery(t *testing.T) {
	_, reg := startMuxTest(t, 2)
	o := adaptiveOutput(t, "")
	if err := o.Run(); err != nil {
		t.Fatal(err)
	}
	p := o.pool
	held := holdBusiness(t, o, 1)[0]
	p.mu.Lock()
	stalled := p.slots[0]
	y := stalled.maker.(*TCPYamuxSession)
	result := make(chan time.Duration, 1)
	started := time.Now().Add(-time.Second)
	stalled.ping = muxPingHealth{result: result, started: started}
	p.mu.Unlock()

	// 下一次维护之前，未返回的慢 Ping 已降级。
	others := holdBusiness(t, o, 4)
	if y.business.Load() != 1 {
		t.Fatal("慢 Ping 仍获得优先分配")
	}
	closeHeld(others)
	poolTick(p, time.Second)
	poolTick(p, time.Second)
	p.mu.Lock()
	isolated := stalled.ping.isolated && stalled.ping.started == started && p.load().isolated == 1
	p.mu.Unlock()
	if !isolated {
		t.Fatal("在途 Ping 未隔离或重复发起")
	}
	checkPoolEvent(t, reg, "isolate", "ping_stall", 1)
	others = holdBusiness(t, o, 4)
	if y.business.Load() != 1 {
		t.Fatal("仍向隔离槽分配新业务")
	}
	closeHeld(others)
	// 已有流仍可双向通信。
	if _, err := held.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	_ = held.SetReadDeadline(time.Now().Add(time.Second))
	var reply [2]byte
	if _, err := io.ReadFull(held, reply[:]); err != nil || string(reply[:]) != "ok" {
		t.Fatal("原流中断", err)
	}
	result <- time.Second
	for i := range 3 {
		poolTick(p, time.Second)
		p.mu.Lock()
		got := stalled.ping.isolated
		p.mu.Unlock()
		if got != (i < 2) {
			t.Fatalf("第 %d 次正常响应后隔离状态有误", i)
		}
		if i == 2 {
			break
		}
		deadline := time.Now().Add(time.Second)
		for len(result) == 0 {
			if time.Now().After(deadline) {
				t.Fatal("未收到 Ping 回包")
			}
			time.Sleep(time.Millisecond)
		}
	}
	checkPoolEvent(t, reg, "recover", "ping_ok", 1)
	holdBusiness(t, o, 3)
	if y.business.Load() <= 1 {
		t.Fatal("恢复后未重新分配业务")
	}
}

func TestTCPMuxPingAllIsolated(t *testing.T) {
	o := adaptiveOutput(t, "")
	if err := o.Run(); err != nil {
		t.Fatal(err)
	}
	p := o.pool
	p.mu.Lock()
	for _, s := range p.slots {
		s.ping.isolated = true
	}
	p.mu.Unlock()
	holdBusiness(t, o, 9)
	waitPool(t, p, 2, 0)
}

func TestTCPMuxPingFixedPool(t *testing.T) {
	o := adaptiveOutput(t, `{"mux_conn":2}`)
	if err := o.Run(); err != nil {
		t.Fatal(err)
	}
	p := o.pool
	poolTick(p, time.Second)
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, s := range p.slots {
		if s.ping.result != nil {
			t.Fatal("固定池不应主动 Ping")
		}
	}
}

func TestTCPMuxPingRedial(t *testing.T) {
	o := adaptiveOutput(t, "")
	if err := o.Run(); err != nil {
		t.Fatal(err)
	}
	p := o.pool
	p.mu.Lock()
	s := p.slots[0]
	old := s.maker.(*TCPYamuxSession)
	late := make(chan time.Duration, 1)
	s.ping = muxPingHealth{result: late, started: time.Now(), isolated: true, minRTT: time.Second}
	p.mu.Unlock()
	_ = old.session.Close()
	poolTick(p, time.Second)
	waitPool(t, p, 2, 0)
	late <- -1
	poolTick(p, time.Second)
	p.mu.Lock()
	defer p.mu.Unlock()
	if s.gen.Load() != 2 || s.ping.result == late || s.ping.isolated || s.ping.minRTT == time.Second {
		t.Fatal("重拨后仍有旧会话的探测状态")
	}
}

func TestTCPMuxPingDrainAndFallback(t *testing.T) {
	o := adaptiveOutput(t, `{"mux_min_conn":1,"mux_max_conn":2}`)
	if err := o.Run(); err != nil {
		t.Fatal(err)
	}
	held := holdBusiness(t, o, 5)
	waitPool(t, o.pool, 2, 0)
	closeHeld(held)
	p := o.pool
	p.mu.Lock()
	first, second := p.slots[0], p.slots[1]
	first.ping.isolated = true
	p.mu.Unlock()
	poolTick(p, time.Second)
	poolTick(p, muxShrinkDelay)
	waitPool(t, p, 1, 1)
	p.mu.Lock()
	if first.state != poolDraining || second.state != poolReady {
		p.mu.Unlock()
		t.Fatal("缩容未优先排空隔离槽")
	}
	// 已排空的连接恢复，另一条刚被隔离。新请求应先撤销排空。
	first.ping.isolated = false
	second.ping.isolated = true
	p.mu.Unlock()
	holdBusiness(t, o, 1)
	waitPool(t, p, 2, 0)
	if first.maker.(*TCPYamuxSession).business.Load() != 1 {
		t.Fatal("未优先恢复健康排空槽")
	}
}

// 对端只读不回，关闭池必须打断在途 Ping，不能等到 Yamux 的 10 秒超时。
func TestTCPMuxPingShutdown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	out, err := NewOutput("lab", "tcp_mux@"+ln.Addr().String(), "", `{"mux_min_conn":1,"mux_max_conn":2}`, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := out.Run(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = out.Close() })
	conn, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	poolTick(out.(*Output).pool, time.Second)
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var frame [12]byte
	if _, err := io.ReadFull(conn, frame[:]); err != nil {
		t.Fatal("未收到探测帧", err)
	}
	done := make(chan error, 1)
	go func() { done <- out.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("关闭连接池仍在等待探测")
	}
}
