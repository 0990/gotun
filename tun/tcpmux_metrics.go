package tun

import (
	"errors"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

var currentMuxMonitor atomic.Pointer[muxMonitor]
var errTCPUnsupported = errors.New("当前平台不支持 TCP_INFO")

const muxSampleInterval = 2 * time.Second

var muxPurposes = [...]string{"business", "probe", "bandwidth"}

type muxKey struct{ tunnel, side, slot string }
type muxTCPInfo struct {
	rtt                               float64
	cwnd, notsent                     uint32
	delivery, retrans                 uint64
	hasQueue, hasDelivery, hasRetrans bool
}

// 每个底层连接独立保存基线。重连时旧流只能操作旧对象。
type muxSocket struct {
	monitor         *muxMonitor
	conn            *StatsConn
	done            <-chan struct{}
	keys            []muxKey
	active, pending [3]atomic.Int64

	sampleMu      sync.Mutex
	mu            sync.Mutex
	removed       bool
	read, written uint64
	lastOK        time.Time
	info          muxTCPInfo
	valid         bool
	retrans       uint64
	baseline      bool
	peaks         [8]struct {
		at    time.Time
		bytes uint32
	}
	next int
}

type muxMonitor struct {
	pools                         map[*tcpMuxPool]poolSnapshot
	poolEvents                    *prometheus.CounterVec
	detail                        int
	readInfo                      func(net.Conn) (muxTCPInfo, error)
	mu                            sync.Mutex
	sockets                       map[*muxSocket]struct{}
	opens, probes, redialDuration *prometheus.HistogramVec
	rx, tx, retrans, failures     *prometheus.CounterVec
	closes, redials               *prometheus.CounterVec
}

var muxLabels = []string{"tunnel", "side", "slot"}

func muxDesc(name, help string, extra ...string) *prometheus.Desc {
	return prometheus.NewDesc("gotun_tcpmux_"+name, help, append(muxLabels, extra...), nil)
}

var (
	muxPoolSize    = prometheus.NewDesc("gotun_tcpmux_pool_connections", "拨出池各状态的连接数、目标及配置上下限", []string{"tunnel", "state"}, nil)
	muxConnections = muxDesc("connections", "当前底层连接数")
	muxActive      = muxDesc("active_streams", "当前活跃逻辑流数", "purpose")
	muxPending     = muxDesc("pending_opens", "已选中连接且正在打开的逻辑流数", "purpose")
	muxRTT         = muxDesc("tcp_srtt_seconds", "最近采样的平滑 RTT 最大值，单位秒")
	muxCWND        = muxDesc("tcp_cwnd_segments", "最小发送拥塞窗口，单位段")
	muxQueue       = muxDesc("tcp_notsent_bytes", "当前内核待发送字节总数")
	muxPeak        = muxDesc("tcp_notsent_peak_bytes", "过去 15 秒内单连接待发送字节峰值")
	muxDelivery    = muxDesc("tcp_delivery_bytes_per_second", "内核估计的交付速率之和")
	muxLastOK      = muxDesc("last_sample_seconds", "最近成功采样时间戳，汇总取最早值")
	muxValid       = muxDesc("sampled_connections", "最近采样成功的连接数")
)

// StartTCPMuxMetrics 在启动隧道前调用，整个进程共用一个采样循环。
func StartTCPMuxMetrics(reg prometheus.Registerer, detail int) func() {
	counter := func(name, help string, extra ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{Name: "gotun_tcpmux_" + name, Help: help}, append(muxLabels, extra...))
	}
	histogram := func(name, help string, labels ...string) *prometheus.HistogramVec {
		return prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "gotun_tcpmux_" + name, Help: help, Buckets: []float64{.001, .005, .01, .025, .05, .1, .2, .5, 1, 2, 5, 10}}, labels)
	}
	m := &muxMonitor{
		pools: make(map[*tcpMuxPool]poolSnapshot),
		poolEvents: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "gotun_tcpmux_pool_events_total", Help: "TCPMux 连接池调整事件次数",
		}, []string{"tunnel", "action", "reason"}),
		sockets: make(map[*muxSocket]struct{}), detail: min(64, max(0, detail)), readInfo: readMuxTCPInfo,
		rx:       counter("received_bytes_total", "底层连接读取的字节数"),
		tx:       counter("sent_bytes_total", "底层连接写入的字节数"),
		retrans:  counter("tcp_retransmitted_bytes_total", "同一连接相邻有效采样的重传字节增量累计"),
		failures: counter("sample_errors_total", "采样失败次数", "reason"),
		closes:   counter("session_closes_total", "底层 TCPMux 会话关闭次数", "reason"),
		redials: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "gotun_tcpmux_redial_total",
			Help: "拨出槽运行期重拨尝试次数",
		}, []string{"tunnel", "slot", "result", "reason"}),
		opens:          histogram("open_duration_seconds", "分配请求到打开逻辑流结束的耗时", "tunnel", "purpose", "result"),
		probes:         histogram("probe_duration_seconds", "帧探测耗时，含失败前等待时间", "tunnel", "slot", "result"),
		redialDuration: histogram("redial_duration_seconds", "拨出槽单次重拨耗时", "tunnel", "slot", "result"),
	}
	collectors := []prometheus.Collector{m, m.poolEvents, m.rx, m.tx, m.retrans, m.failures, m.closes, m.redials, m.opens, m.probes, m.redialDuration}
	reg.MustRegister(collectors...)
	currentMuxMonitor.Store(m)
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.Tick(muxSampleInterval)
		for {
			select {
			case <-stop:
				return
			case <-tick:
				for _, s := range m.snapshot() {
					s.sample()
				}
			}
		}
	}()
	return sync.OnceFunc(func() {
		currentMuxMonitor.CompareAndSwap(m, nil)
		close(stop)
		<-stopped
		for _, c := range collectors {
			reg.Unregister(c)
		}
	})
}

func (m *muxMonitor) snapshot() []*muxSocket {
	m.mu.Lock()
	defer m.mu.Unlock()
	list := make([]*muxSocket, 0, len(m.sockets))
	for s := range m.sockets {
		list = append(list, s)
	}
	return list
}

func (m *muxMonitor) attach(name, side string, slot int, conn *StatsConn, done <-chan struct{}) *muxSocket {
	if m == nil {
		return nil
	}
	s := &muxSocket{monitor: m, conn: conn, done: done, keys: []muxKey{{name, side, "all"}}}
	if side == "dial" && slot >= 0 && slot < m.detail {
		s.keys = append(s.keys, muxKey{name, side, strconv.Itoa(slot)})
	}
	m.mu.Lock()
	m.sockets[s] = struct{}{}
	m.mu.Unlock()
	return s
}

func (s *muxSocket) flushBytes() {
	rx, tx := s.conn.BytesRead(), s.conn.BytesWritten()
	for _, k := range s.keys {
		s.monitor.rx.WithLabelValues(k.tunnel, k.side, k.slot).Add(float64(rx - s.read))
		s.monitor.tx.WithLabelValues(k.tunnel, k.side, k.slot).Add(float64(tx - s.written))
	}
	s.read, s.written = rx, tx
}

func (s *muxSocket) detach() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.removed {
		return
	}
	s.removed = true
	s.flushBytes()
	s.monitor.mu.Lock()
	delete(s.monitor.sockets, s)
	s.monitor.mu.Unlock()
}

type muxCloseSnapshot struct {
	info            muxTCPInfo
	hasInfo         bool
	lastOK          time.Time
	peak15s         uint32
	hasPeak         bool
	active, pending [3]int64
}

func (s *muxSocket) snapshotForClose(now time.Time) muxCloseSnapshot {
	var snap muxCloseSnapshot
	if s == nil {
		return snap
	}
	for i := range muxPurposes {
		snap.active[i] = s.active[i].Load()
		snap.pending[i] = s.pending[i].Load()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.lastOK.IsZero() {
		snap.info = s.info
		snap.hasInfo = true
		snap.lastOK = s.lastOK
	}
	for _, p := range s.peaks {
		if !p.at.IsZero() && now.Sub(p.at) <= 15*time.Second {
			if !snap.hasPeak || p.bytes > snap.peak15s {
				snap.peak15s = p.bytes
				snap.hasPeak = true
			}
		}
	}
	return snap
}

func (m *muxMonitor) recordSessionClose(tunnel, side string, slot int, reason string) {
	if m == nil || tunnel == "" {
		return
	}
	m.closes.WithLabelValues(tunnel, side, "all", reason).Inc()
	if side == "dial" && slot >= 0 && slot < m.detail {
		m.closes.WithLabelValues(tunnel, side, strconv.Itoa(slot), reason).Inc()
	}
}

func (m *muxMonitor) recordRedial(tunnel string, slot int, result, reason string, duration time.Duration) {
	if m == nil || tunnel == "" {
		return
	}
	sec := duration.Seconds()
	m.redials.WithLabelValues(tunnel, "all", result, reason).Inc()
	m.redialDuration.WithLabelValues(tunnel, "all", result).Observe(sec)
	if slot >= 0 && slot < m.detail {
		slotLabel := strconv.Itoa(slot)
		m.redials.WithLabelValues(tunnel, slotLabel, result, reason).Inc()
		m.redialDuration.WithLabelValues(tunnel, slotLabel, result).Observe(sec)
	}
}

func (s *muxSocket) closed() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

func (s *muxSocket) sample() {
	s.sampleMu.Lock()
	defer s.sampleMu.Unlock()
	if s.closed() {
		s.detach()
		return
	}
	// 不持有连接池或指标锁访问内核，抓取只访问缓存。
	info, err := s.monitor.readInfo(s.conn.Conn)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.removed {
		return
	}
	s.flushBytes()
	s.valid = err == nil
	if err != nil {
		reason := "read"
		if errors.Is(err, errTCPUnsupported) {
			reason = "unsupported"
		}
		for _, k := range s.keys {
			s.monitor.failures.WithLabelValues(k.tunnel, k.side, k.slot, reason).Inc()
		}
		return
	}
	s.lastOK = time.Now()
	s.info = info
	if info.hasQueue {
		s.peaks[s.next].at = s.lastOK
		s.peaks[s.next].bytes = info.notsent
		s.next = (s.next + 1) % len(s.peaks)
	}
	if info.hasRetrans {
		if s.baseline && info.retrans >= s.retrans {
			for _, k := range s.keys {
				s.monitor.retrans.WithLabelValues(k.tunnel, k.side, k.slot).Add(float64(info.retrans - s.retrans))
			}
		}
		s.retrans, s.baseline = info.retrans, true
	}
}

type muxAggregate struct {
	count, valid    int
	active, pending [3]int64
	lastOK          time.Time
	rtt             float64
	cwnd, peak      uint32
	queue, delivery uint64
	queues, rates   int
}

func (a *muxAggregate) add(s *muxSocket, now time.Time) {
	a.count++
	for i := range muxPurposes {
		a.active[i] += s.active[i].Load()
		a.pending[i] += s.pending[i].Load()
	}
	if !s.lastOK.IsZero() && (a.lastOK.IsZero() || s.lastOK.Before(a.lastOK)) {
		a.lastOK = s.lastOK
	}
	if !s.valid || now.Sub(s.lastOK) > 3*muxSampleInterval {
		return
	}
	v := s.info
	if a.valid == 0 || v.cwnd < a.cwnd {
		a.cwnd = v.cwnd
	}
	a.valid++
	a.rtt = max(a.rtt, v.rtt)
	if v.hasDelivery {
		a.delivery += v.delivery
		a.rates++
	}
	if v.hasQueue {
		a.queues++
		a.queue += uint64(v.notsent)
		for _, p := range s.peaks {
			if now.Sub(p.at) <= 15*time.Second {
				a.peak = max(a.peak, p.bytes)
			}
		}
	}
}

func (m *muxMonitor) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{muxPoolSize, muxConnections, muxActive, muxPending, muxRTT, muxCWND, muxQueue, muxPeak, muxDelivery, muxLastOK, muxValid} {
		ch <- d
	}
}

func (m *muxMonitor) Collect(ch chan<- prometheus.Metric) {
	// frpc 的两个拨出池可能同名，按隧道汇总。抓取只读缓存，不进入选槽路径。
	pools := map[string]poolSnapshot{}
	m.mu.Lock()
	for p, stats := range m.pools {
		total := pools[p.out.name]
		for i, n := range stats {
			total[i] += n
		}
		pools[p.out.name] = total
	}
	m.mu.Unlock()
	for name, stats := range pools {
		for i, n := range stats {
			ch <- prometheus.MustNewConstMetric(muxPoolSize, prometheus.GaugeValue, float64(n), name, poolStateLabels[i])
		}
	}
	now := time.Now()
	groups := map[muxKey]*muxAggregate{}
	for _, s := range m.snapshot() {
		s.mu.Lock()
		if !s.removed && !s.closed() {
			for _, k := range s.keys {
				if groups[k] == nil {
					groups[k] = new(muxAggregate)
				}
				groups[k].add(s, now)
			}
		}
		s.mu.Unlock()
	}
	for k, a := range groups {
		emit := func(d *prometheus.Desc, n float64, extra ...string) {
			ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, n, append([]string{k.tunnel, k.side, k.slot}, extra...)...)
		}
		emit(muxConnections, float64(a.count))
		emit(muxValid, float64(a.valid))
		if k.side == "dial" {
			for i, p := range muxPurposes {
				emit(muxActive, float64(a.active[i]), p)
				emit(muxPending, float64(a.pending[i]), p)
			}
		}
		if !a.lastOK.IsZero() {
			emit(muxLastOK, float64(a.lastOK.Unix()))
		}
		if a.valid == 0 {
			continue
		}
		emit(muxRTT, a.rtt)
		emit(muxCWND, float64(a.cwnd))
		if a.queues == a.count {
			emit(muxQueue, float64(a.queue))
			emit(muxPeak, float64(a.peak))
		}
		if a.rates == a.count {
			emit(muxDelivery, float64(a.delivery))
		}
	}
}

var poolStateLabels = [...]string{"min", "max", "ready", "connecting", "draining", "closing", "heavy", "congested", "target", "isolated"}

type poolSnapshot [len(poolStateLabels)]int

func (p *tcpMuxPool) publish() {
	m := p.monitor
	if m == nil {
		return
	}
	l := p.load()
	target, _ := l.demand(p.out.poolNum)
	stats := poolSnapshot{p.out.poolNum, p.out.extend.MuxMaxConn, l.ready, l.connecting, 0, 0, l.heavy, l.congested, min(target, p.out.extend.MuxMaxConn), l.isolated}
	for _, s := range p.slots {
		switch s.state {
		case poolDraining:
			stats[4]++
		case poolClosing:
			stats[5]++
		}
	}
	m.mu.Lock()
	m.pools[p] = stats
	m.mu.Unlock()
}
