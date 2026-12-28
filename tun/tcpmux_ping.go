package tun

import "time"

// 每个槽只允许一次调度探测在途。状态由池锁保护，重拨时连同结果通道一起重置，
// 旧会话即使晚返回，也只能写入旧通道。Yamux 自带的保活仍独立负责关闭失效会话。
type muxPingHealth struct {
	result     chan time.Duration
	started    time.Time
	minRTT     time.Duration
	slow       bool
	recovering bool
	isolated   bool
}

func (h *muxPingHealth) slowLimit() time.Duration {
	return max(250*time.Millisecond, 3*h.minRTT)
}

// 两次维护之间已经超时的在途探测先降级。池锁内只有维护任务会取走结果，
// 已有回包待采样时不能把等待维护的时间误算进往返耗时。
func (h *muxPingHealth) delayed() bool {
	return h.slow || (!h.started.IsZero() && len(h.result) == 0 && time.Since(h.started) > h.slowLimit())
}

func (h *muxPingHealth) stallLimit() time.Duration {
	return max(750*time.Millisecond, 5*h.minRTT)
}

// 单次严重卡顿或连续两次偏慢才隔离，连续两次正常才恢复。
// 首次遇到长时间阻塞时不拿该样本建立基线。
func (h *muxPingHealth) record(elapsed time.Duration) string {
	if elapsed < 0 || elapsed >= h.stallLimit() {
		h.slow, h.recovering, h.isolated = false, false, true
		if elapsed < 0 {
			return "ping_error"
		}
		return "ping_stall"
	}
	if h.minRTT == 0 || elapsed < h.minRTT {
		h.minRTT = elapsed
	}
	if elapsed > h.slowLimit() {
		h.isolated = h.isolated || h.slow
		h.slow, h.recovering = true, false
		return "ping_slow"
	}
	h.slow = false
	if h.recovering {
		h.isolated, h.recovering = false, false
	} else if h.isolated {
		h.recovering = true
	}
	return "ping_ok"
}

// 每秒随连接池维护检查结果。Ping 可能阻塞在写队列或等待回包，不能持锁等待，
// 也不能等到 Yamux 的写超时后才避让。计时覆盖发送排队和往返全程。
func (p *tcpMuxPool) checkPing(s *tcpMuxSlot, y *TCPYamuxSession) {
	h := &s.ping
	if h.result == nil {
		h.result = make(chan time.Duration, 1)
	}
	if !h.started.IsZero() {
		wasIsolated := h.isolated
		var elapsed time.Duration
		select {
		case elapsed = <-h.result:
			h.started = time.Time{}
		default:
			elapsed = time.Since(h.started)
			if elapsed < h.stallLimit() || h.isolated && !h.recovering {
				return
			}
		}
		reason := h.record(elapsed)
		if wasIsolated != h.isolated {
			if h.isolated {
				p.event(s, "isolate", reason)
			} else {
				p.event(s, "recover", reason)
			}
		}
		if !h.started.IsZero() {
			return
		}
	}
	result := h.result
	h.started = time.Now()
	p.pingWG.Go(func() {
		start := time.Now()
		_, err := y.session.Ping()
		elapsed := time.Since(start)
		if err != nil {
			elapsed = -1
		}
		result <- elapsed
	})
}
