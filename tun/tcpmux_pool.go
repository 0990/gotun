package tun

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/0990/gotun/core"
	"github.com/sirupsen/logrus"
)

const (
	muxGrowCooldown   = 2 * time.Second
	muxShrinkDelay    = 120 * time.Second
	muxHeavyRate      = 256 * 1024
	muxOpensPerSecond = 16
)

type poolState uint8

const (
	poolEmpty poolState = iota
	poolConnecting
	poolReady
	poolDraining
	poolClosing
)

// 槽号在池的整个生命周期内不变，缩容后复用空槽，代次继续递增。
type tcpMuxSlot struct {
	*streamMakerContainer
	state            poolState
	opening          int
	heavy, congested bool
	busySince        time.Time
	minRTT           float64
	retrans          uint64
	sampled          bool
}

// mu 保护选槽、打开预占和状态切换。拨号、流打开和会话关闭都在锁外执行。
type tcpMuxPool struct {
	out                            *Output
	ctx                            context.Context
	cancel                         context.CancelFunc
	wg                             sync.WaitGroup
	mu                             sync.Mutex
	slots                          []*tcpMuxSlot
	next                           int
	started                        bool
	available                      chan struct{} // 没有可用连接时等待下一次就绪通知
	lastSample, lastGrow, lowSince time.Time
	opens, pending, slow           int
	monitor                        *muxMonitor
	load                           poolLoad
}

func newTCPMuxPool(out *Output) *tcpMuxPool {
	ctx, cancel := context.WithCancel(context.Background())
	p := &tcpMuxPool{out: out, ctx: ctx, cancel: cancel}
	for _, w := range out.makerPools {
		p.slots = append(p.slots, &tcpMuxSlot{streamMakerContainer: w})
	}
	return p
}

func (p *tcpMuxPool) start() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ctx.Err() != nil {
		return errors.New("TCPMux 出口已关闭")
	}
	if p.started {
		return errors.New("TCPMux 连接池已启动")
	}
	p.started = true
	for _, s := range p.slots {
		s.state = poolReady
	}
	p.lastSample = time.Now()
	p.monitor = currentMuxMonitor.Load()
	p.publish()
	logrus.WithFields(logrus.Fields{"tunnel": p.out.name, "min": p.out.poolNum, "max": p.out.extend.MuxMaxConn}).Info("TCPMux 连接池已启动")
	p.wg.Go(func() {
		tick := time.Tick(time.Second)
		for {
			select {
			case <-p.ctx.Done():
				return
			case now := <-tick:
				p.maintain(now)
			}
		}
	})
	return nil
}

func (p *tcpMuxPool) stop() {
	p.mu.Lock()
	p.cancel()
	p.mu.Unlock()
	p.wg.Wait()
	for _, s := range p.slots {
		_ = s.Close()
	}
	if m := p.monitor; m != nil {
		m.mu.Lock()
		delete(m.pools, p)
		m.mu.Unlock()
	}
}

// 正常连接轮询。仅业务请求避让拥塞和持续大流量的槽，满池时仍可复用。
func (p *tcpMuxPool) reserve(kind int) (*tcpMuxSlot, *TCPYamuxSession, <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ctx.Err() != nil || !p.started {
		return nil, nil, nil
	}
	var chosen *tcpMuxSlot
	var session *TCPYamuxSession
	best := 3
	for i := range len(p.slots) {
		s := p.slots[(p.next+i)%len(p.slots)]
		if s.state != poolReady {
			continue
		}
		score := 0
		if kind == 0 {
			if s.congested {
				score = 2
			} else if s.heavy {
				score = 1
			}
		}
		if score >= best {
			continue
		}
		maker, ok := s.GetMaker()
		if !ok {
			p.dial(s, s.consumeTrigger())
			p.publish()
			continue
		}
		chosen, session, best = s, maker.(*TCPYamuxSession), score
		if score == 0 {
			break
		}
	}
	// 全部就绪槽故障时可撤销一次排空，避免业务空等重拨。
	if chosen == nil && kind == 0 {
		for _, s := range p.slots {
			if s.state != poolDraining || s.congested {
				continue
			}
			if maker, ok := s.GetMaker(); ok {
				chosen, session = s, maker.(*TCPYamuxSession)
				s.state = poolReady
				p.notifyReady()
				p.event(s, "resume", "unavailable")
				p.publish()
				break
			}
		}
	}
	if chosen == nil {
		if p.available == nil {
			p.available = make(chan struct{})
		}
		return nil, nil, p.available
	}
	p.next = (chosen.slot + 1) % len(p.slots)
	chosen.opening++
	if kind == 0 {
		p.opens++
		p.pending++
	}
	return chosen, session, nil
}

func (p *tcpMuxPool) notifyReady() {
	if p.available != nil {
		close(p.available)
		p.available = nil
	}
}

func (p *tcpMuxPool) open(kind int) (core.IStream, error) {
	start := time.Now()
	s, y, wait := p.reserve(kind)
	for s == nil {
		if wait == nil {
			return nil, errors.New("TCPMux 连接池未运行")
		}
		select {
		case <-p.ctx.Done():
			return nil, errors.New("TCPMux 出口已关闭")
		case <-time.After(time.Until(start.Add(time.Second))):
			return nil, errors.New("等待 TCPMux 连接超时")
		case <-wait:
			s, y, wait = p.reserve(kind)
		}
	}
	connStreamGauge.WithLabelValues(strconv.Itoa(s.slot)).Inc()
	stream, err := y.open(kind)
	if err != nil {
		s.invalidate(y)
	}
	p.mu.Lock()
	s.opening--
	if kind == 0 {
		p.pending--
		if err == nil && p.out.poolNum < p.out.extend.MuxMaxConn {
			stream.(*TCPYamuxStream).businessBytes = &y.businessBytes
			if time.Since(start) >= 25*time.Millisecond {
				p.slow++
			}
		}
	}
	p.mu.Unlock()
	return stream, err
}

// 调用方持有 mu。故障重拨沿用原有退避和指标，扩容只尝试一次，避免形成重试风暴。
func (p *tcpMuxPool) dial(s *tcpMuxSlot, trigger string) {
	s.state = poolConnecting
	p.wg.Go(func() {
		o := p.out
		var maker core.IStreamMaker
		var err error
		if trigger != "" {
			maker = o.waitCreateStreamMakerForSlot(s.streamMakerContainer, true, trigger)
		} else {
			ctx, cancel := context.WithTimeout(p.ctx, 10*time.Second)
			maker, err = o.makeStreamMaker(withMuxDialMeta(ctx, o.name, s.slot, s.nextGen()), o.addr, o.config, o.readCounter, o.writeCounter)
			cancel()
		}
		if maker != nil {
			s.SetMaker(maker, o.autoExpire)
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.ctx.Err() != nil {
			return
		}
		if err != nil {
			s.state = poolEmpty
			p.event(s, "grow_failed", classifyRedialError(err))
		} else {
			s.state = poolReady
			p.notifyReady()
			s.heavy, s.congested, s.sampled = false, false, false
			s.minRTT, s.busySince = 0, time.Time{}
			if trigger == "" {
				p.event(s, "ready", "growth")
			}
		}
		p.publish()
	})
}

type poolLoad struct {
	ready, connecting, heavy, congested int
	opens, pending, slow                int
}

// 下限始终生效。新流速率与打开积压按可分配槽数折算，长时间存活的空闲流不会推高目标。
func (l poolLoad) demand(minimum int) (int, string) {
	target, reason := minimum, "low_load"
	if n := l.heavy + 1; n > target {
		target, reason = n, "heavy"
	}
	if n := (l.opens + muxOpensPerSecond - 1) / muxOpensPerSecond; n > target {
		target, reason = n, "burst"
	}
	if l.ready > 0 && (l.pending >= l.ready*2 || l.slow >= l.ready*2) {
		target, reason = max(target, l.ready+1), "opening"
	}
	return target, reason
}

func (p *tcpMuxPool) maintain(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ctx.Err() != nil || !now.After(p.lastSample) {
		return
	}
	elapsed := now.Sub(p.lastSample)
	p.lastSample = now
	load := poolLoad{opens: int(float64(p.opens) / elapsed.Seconds()), pending: p.pending, slow: p.slow}
	p.opens, p.slow = 0, 0
	var drain, spare, empty *tcpMuxSlot
	var fewest int
	// 先判断本轮是否要恢复分配，再回收已经排空的会话。
	var drained []*tcpMuxSlot
	defer func() {
		for _, s := range drained {
			if s.state == poolDraining {
				p.retire(s)
			}
		}
		p.publish()
	}()
	for _, s := range p.slots {
		switch s.state {
		case poolEmpty:
			if empty == nil {
				empty = s
			}
		case poolConnecting:
			load.connecting++
		case poolDraining:
			s.mu.RLock()
			y := s.maker.(*TCPYamuxSession)
			s.mu.RUnlock()
			if s.opening == 0 && (y.IsClosed() || y.session.NumStreams() == 0) {
				drained = append(drained, s)
			}
			if !y.IsClosed() {
				s.observe(y, now, elapsed)
				if !s.congested && !s.heavy {
					spare = s
				}
			}
		case poolReady:
			maker, ok := s.GetMaker()
			if !ok {
				p.dial(s, s.consumeTrigger())
				load.connecting++
				continue
			}
			load.ready++
			if p.out.poolNum == p.out.extend.MuxMaxConn {
				continue
			}
			y := maker.(*TCPYamuxSession)
			s.observe(y, now, elapsed)
			if s.heavy {
				load.heavy++
			}
			if s.congested {
				load.congested++
			}
			// 优先排空流数最少的槽。业务流量与探测/测速分开计量。
			active := y.session.NumStreams()
			if !s.heavy && s.opening == 0 && (drain == nil || active <= fewest) {
				drain, fewest = s, active
			}
		}
	}
	p.load = load
	if p.out.poolNum == p.out.extend.MuxMaxConn {
		return
	}
	target, reason := load.demand(p.out.poolNum)
	if load.ready <= target || load.connecting > 0 {
		p.lowSince = time.Time{}
	}
	if load.connecting > 0 || load.ready == target {
		return
	}
	if load.ready < target {
		if now.Sub(p.lastGrow) < muxGrowCooldown {
			return
		}
		p.lastGrow = now
		if load.ready > 0 && load.congested == load.ready {
			p.event(nil, "suppress", "congestion")
			return
		}
		if spare != nil {
			spare.state = poolReady
			p.notifyReady()
			p.event(spare, "resume", reason)
			return
		}
		if empty == nil {
			if len(p.slots) >= p.out.extend.MuxMaxConn {
				p.event(nil, "suppress", "limit")
				return
			}
			empty = &tcpMuxSlot{streamMakerContainer: &streamMakerContainer{name: p.out.name, slot: len(p.slots)}}
			p.slots = append(p.slots, empty)
		}
		p.event(empty, "grow", reason)
		p.dial(empty, "")
		return
	}
	if p.lowSince.IsZero() {
		p.lowSince = now
	}
	if drain != nil && now.Sub(p.lowSince) >= muxShrinkDelay {
		drain.state = poolDraining
		p.event(drain, "drain", "low_load")
	}
}

func (s *tcpMuxSlot) observe(y *TCPYamuxSession, now time.Time, elapsed time.Duration) {
	rate := float64(y.businessBytes.Swap(0)) / elapsed.Seconds()
	if rate < muxHeavyRate {
		s.busySince = time.Time{}
	} else if s.busySince.IsZero() {
		s.busySince = now.Add(-elapsed)
	}
	s.heavy = !s.busySince.IsZero() && now.Sub(s.busySince) >= 2*time.Second
	s.congested = false
	var info muxTCPInfo
	if sock := y.socket; sock != nil {
		sock.mu.Lock()
		info = sock.info
		valid := sock.valid && now.Sub(sock.lastOK) <= 3*muxSampleInterval
		sock.mu.Unlock()
		if !valid {
			return
		}
	} else {
		var err error
		info, err = readMuxTCPInfo(y.conn.Conn)
		if err != nil {
			return
		}
	}
	if info.rtt > 0 && (s.minRTT == 0 || info.rtt < s.minRTT) {
		s.minRTT = info.rtt
	}
	retry := s.sampled && info.hasRetrans && info.retrans > s.retrans
	s.retrans, s.sampled = info.retrans, true
	stalled := info.hasQueue && info.notsent > 0 && now.Sub(y.conn.LastWriteTime()) >= 2*time.Second
	s.congested = stalled || (info.rtt > max(0.2, s.minRTT*3) && (retry || info.cwnd <= 2))
}

// 只有已停止分配且无在途打开、无存活流的槽才能释放。关闭完成前不复用槽号。
func (p *tcpMuxPool) retire(s *tcpMuxSlot) {
	s.state = poolClosing
	p.wg.Go(func() {
		s.mu.Lock()
		y := s.maker.(*TCPYamuxSession)
		s.maker = nil
		s.mu.Unlock()
		reason := muxCloseScaleDown
		if y.IsClosed() {
			reason = ""
		}
		_ = y.closeWithReason(reason)
		p.mu.Lock()
		defer p.mu.Unlock()
		s.state = poolEmpty
		if p.ctx.Err() == nil {
			p.event(s, "retire", "drained")
			p.publish()
		}
	})
}

func (p *tcpMuxPool) event(s *tcpMuxSlot, action, reason string) {
	if m := p.monitor; m != nil {
		m.poolEvents.WithLabelValues(p.out.name, action, reason).Inc()
	}
	ready := 0
	for _, slot := range p.slots {
		if slot.state == poolReady {
			ready++
		}
	}
	fields := logrus.Fields{"tunnel": p.out.name, "action": action, "reason": reason,
		"min": p.out.poolNum, "max": p.out.extend.MuxMaxConn, "ready": ready,
		"opens_per_sec": p.load.opens, "pending": p.load.pending, "slow_opens": p.load.slow,
		"heavy": p.load.heavy, "congested": p.load.congested}
	if s != nil {
		fields["slot"] = s.slot
		fields["gen"] = s.gen.Load()
		if action == "grow" || action == "grow_failed" {
			fields["gen"] = s.nextGen()
		}
	}
	entry := logrus.WithFields(fields)
	switch action {
	case "suppress":
		entry.Debug("TCPMux 暂缓扩容")
	case "grow_failed":
		entry.Warn("TCPMux 扩容拨号失败")
	default:
		entry.Info("TCPMux 连接池调整")
	}
}
