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
	muxMaxConnecting  = 4
	muxShrinkDelay    = 120 * time.Second
	muxHeavyRate      = 256 * 1024
	muxStreamsPerConn = 4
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
	ping             muxPingHealth
	heavy, congested bool
	busySince        time.Time
	minRTT           float64
	retrans          uint64
	sampled          bool
}

// mu 保护选槽、打开预占和状态切换。拨号、流打开和会话关闭都在锁外执行。
type tcpMuxPool struct {
	out                   *Output
	ctx                   context.Context
	cancel                context.CancelFunc
	wg                    sync.WaitGroup
	pingWG                sync.WaitGroup
	mu                    sync.Mutex
	slots                 []*tcpMuxSlot
	next                  int
	started               bool
	dialGate              chan struct{} // 扩容与故障重拨共享并发上限
	available             chan struct{} // 没有可用连接时等待下一次就绪通知
	lastSample, lowSince  time.Time
	retryAt, lastSuppress time.Time
	backoff               time.Duration
	monitor               *muxMonitor
}

func newTCPMuxPool(out *Output) *tcpMuxPool {
	ctx, cancel := context.WithCancel(context.Background())
	p := &tcpMuxPool{out: out, ctx: ctx, cancel: cancel, dialGate: make(chan struct{}, muxMaxConnecting)}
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
	// 先停维护任务，再关闭会话唤醒阻塞的 Ping，最后回收探测任务。
	p.pingWG.Wait()
	if m := p.monitor; m != nil {
		m.mu.Lock()
		delete(m.pools, p)
		m.mu.Unlock()
	}
}

func (p *tcpMuxPool) dynamic() bool {
	return p.out.poolNum < p.out.extend.MuxMaxConn
}

// 动态池按普通、大流量、拥塞、隔离分级，同级选择业务流最少的连接，平局轮询。
func (p *tcpMuxPool) reserve(kind int) (*tcpMuxSlot, *TCPYamuxSession, <-chan struct{}) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ctx.Err() != nil || !p.started {
		return nil, nil, nil
	}
	var chosen *tcpMuxSlot
	var session *TCPYamuxSession
	best := 4
	var least int64
	balance := kind == 0 && p.dynamic()
	for i := range len(p.slots) {
		s := p.slots[(p.next+i)%len(p.slots)]
		if s.state != poolReady {
			continue
		}
		score := 0
		if balance {
			if s.ping.isolated {
				score = 3
			} else if s.congested || s.ping.delayed() {
				score = 2
			} else if s.heavy {
				score = 1
			}
		}
		if score > best {
			continue
		}
		maker, ok := s.GetMaker()
		if !ok {
			p.dial(s, s.consumeTrigger())
			p.publish()
			continue
		}
		y := maker.(*TCPYamuxSession)
		var active int64
		if balance {
			active = y.business.Load()
		}
		if score == best && active >= least {
			continue
		}
		chosen, session, best, least = s, y, score, active
		if score == 0 && active == 0 {
			break
		}
	}
	// 全部就绪槽故障或隔离时优先撤销一次排空。无替代连接时仍允许隔离槽兜底。
	if kind == 0 && (chosen == nil || chosen.ping.isolated) {
		for _, s := range p.slots {
			if s.state != poolDraining || s.ping.isolated || s.congested {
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
		// 先预占再解锁，避免并发请求集中到同一条连接。
		session.business.Add(1)
		if balance && p.grow(time.Now()) {
			p.publish()
		}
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
		if err != nil {
			y.business.Add(-1)
		} else {
			st := stream.(*TCPYamuxStream)
			if p.dynamic() {
				st.businessBytes = &y.businessBytes
			}
			st.business = &y.business
		}
	}
	p.mu.Unlock()
	return stream, err
}

// 调用方持有 mu。故障重拨沿用原有退避和指标，扩容只尝试一次，避免形成重试风暴。
func (p *tcpMuxPool) dial(s *tcpMuxSlot, trigger string) {
	s.state = poolConnecting
	p.wg.Go(func() {
		select {
		case p.dialGate <- struct{}{}:
			defer func() { <-p.dialGate }()
		case <-p.ctx.Done():
			return
		}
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
			p.backoff = min(30*time.Second, max(time.Second, 2*p.backoff))
			p.retryAt = time.Now().Add(p.backoff)
			p.event(s, "grow_failed", classifyRedialError(err))
		} else {
			s.state = poolReady
			p.notifyReady()
			s.ping = muxPingHealth{}
			s.heavy, s.congested, s.sampled = false, false, false
			s.minRTT, s.busySince = 0, time.Time{}
			if trigger == "" {
				if !time.Now().Before(p.retryAt) {
					p.backoff = 0
				}
				p.event(s, "ready", "growth")
			}
			// 突发请求已经结束时重新核算，持续高并发时立即补下一批。
			if p.dynamic() {
				p.grow(time.Now())
			}
		}
		p.publish()
	})
}

type poolLoad struct {
	ready, connecting, heavy, congested, business int
	isolated, impaired                            int
	current, draining                             int // 实际存活的会话数及其中仍在排空的数量
}

// 计数与会话同寿命。旧流延迟关闭不会扣减重拨后新会话的计数。
func (p *tcpMuxPool) load() poolLoad {
	var l poolLoad
	for _, s := range p.slots {
		switch s.state {
		case poolConnecting:
			l.connecting++
		case poolReady:
			l.ready++
			if s.heavy {
				l.heavy++
			}
			if s.congested {
				l.congested++
			}
			if s.ping.isolated {
				l.isolated++
			}
			if s.congested || s.ping.isolated {
				l.impaired++
			}
		case poolDraining:
			// 排空中的存量业务仍占用容量。
		default:
			continue
		}
		s.mu.RLock()
		if y, ok := s.maker.(*TCPYamuxSession); ok && !y.IsClosed() {
			l.current++
			if s.state == poolDraining {
				l.draining++
			}
			l.business += int(y.business.Load())
		}
		s.mu.RUnlock()
	}
	return l
}

func (l poolLoad) demand(minimum int) (int, string) {
	target := max(minimum, (l.business+muxStreamsPerConn-1)/muxStreamsPerConn)
	if l.heavy+1 > target {
		return l.heavy + 1, "heavy"
	}
	return target, "concurrency"
}

// 调用方持有 mu。业务预占、建连完成和定时采样共用同一个决策入口。
func (p *tcpMuxPool) grow(now time.Time) bool {
	l := p.load()
	target, reason := l.demand(p.out.poolNum)
	if target >= l.ready || l.connecting > 0 {
		p.lowSince = time.Time{}
	}
	need := target - l.ready - l.connecting
	if need <= 0 {
		return false
	}
	suppress := func(why string) {
		// 持续满池时每秒至多记录一次，避免请求路径刷屏。
		if now.Sub(p.lastSuppress) >= time.Second {
			p.lastSuppress = now
			p.event(nil, "suppress", why)
		}
	}
	if l.ready > 0 && l.impaired == l.ready {
		suppress("congestion")
		return false
	}
	changed := false
	for _, s := range p.slots {
		if s.state != poolDraining || s.ping.isolated || s.heavy || s.congested {
			continue
		}
		if _, ok := s.GetMaker(); !ok {
			continue
		}
		s.state = poolReady
		p.notifyReady()
		p.event(s, "resume", reason)
		changed = true
		need--
		if need == 0 {
			return true
		}
	}
	if now.Before(p.retryAt) {
		return changed
	}
	for range min(need, muxMaxConnecting-l.connecting) {
		var empty *tcpMuxSlot
		for _, s := range p.slots {
			if s.state == poolEmpty {
				empty = s
				break
			}
		}
		if empty == nil {
			if len(p.slots) >= p.out.extend.MuxMaxConn {
				suppress("limit")
				break
			}
			empty = &tcpMuxSlot{streamMakerContainer: &streamMakerContainer{name: p.out.name, slot: len(p.slots)}}
			p.slots = append(p.slots, empty)
		}
		p.event(empty, "grow", reason)
		p.dial(empty, "")
		changed = true
	}
	return changed
}

func (p *tcpMuxPool) maintain(now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ctx.Err() != nil || !now.After(p.lastSample) {
		return
	}
	elapsed := now.Sub(p.lastSample)
	p.lastSample = now
	var drain *tcpMuxSlot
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
		case poolDraining:
			s.mu.RLock()
			y := s.maker.(*TCPYamuxSession)
			s.mu.RUnlock()
			if s.opening == 0 && (y.IsClosed() || y.session.NumStreams() == 0) {
				drained = append(drained, s)
			}
			if !y.IsClosed() {
				s.observe(y, now, elapsed)
				p.checkPing(s, y)
			}
		case poolReady:
			maker, ok := s.GetMaker()
			if !ok {
				p.dial(s, s.consumeTrigger())
				continue
			}
			if !p.dynamic() {
				continue
			}
			y := maker.(*TCPYamuxSession)
			s.observe(y, now, elapsed)
			p.checkPing(s, y)
			// 优先排空隔离槽，同类中选择存活流最少的槽。
			if s.heavy || s.opening > 0 {
				continue
			}
			active := y.session.NumStreams()
			if drain == nil || (s.ping.isolated && !drain.ping.isolated) ||
				(s.ping.isolated == drain.ping.isolated && active <= fewest) {
				drain, fewest = s, active
			}
		}
	}
	if !p.dynamic() {
		return
	}
	l := p.load()
	target, _ := l.demand(p.out.poolNum)
	if l.connecting > 0 || l.ready <= target {
		p.grow(now)
		return
	}
	if p.lowSince.IsZero() {
		p.lowSince = now
	}
	// 隔离期间保留足够的健康连接，避免把新流挤回隔离槽。
	if drain == nil || (!drain.ping.isolated && l.ready-l.isolated <= target) {
		return
	}
	if now.Sub(p.lowSince) >= muxShrinkDelay {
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
	l := p.load()
	target, _ := l.demand(p.out.poolNum)
	fields := logrus.Fields{"tunnel": p.out.name, "action": action, "reason": reason,
		"min": p.out.poolNum, "max": p.out.extend.MuxMaxConn, "ready": l.ready,
		"target": min(target, p.out.extend.MuxMaxConn), "business": l.business, "connecting": l.connecting,
		"heavy": l.heavy, "congested": l.congested, "isolated": l.isolated}
	if action == "grow_failed" {
		fields["retry_ms"] = p.backoff.Milliseconds()
	}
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
