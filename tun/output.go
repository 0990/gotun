package tun

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	"github.com/0990/gotun/core"
	"github.com/0990/gotun/pkg/stats"
	"github.com/0990/gotun/pkg/util"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/sirupsen/logrus"
)

var (
	connStreamGauge = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Namespace:   "gotun",
		Subsystem:   "output",
		Name:        "pool_get_total",
		Help:        "The total number of processed events",
		ConstLabels: nil,
	}, []string{"idx"})

	openStreamHistogram = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Namespace:   "gotun",
		Subsystem:   "stream",
		Name:        "open_duration_seconds",
		Help:        "Time taken to open stream.",
		Buckets:     []float64{0.01, 0.05, 0.2, 0.5, 2, 4, 10},
		ConstLabels: nil,
	}, []string{"status"})
)

type output interface {
	Run() error
	Close() error
	GetStream() (core.IStream, error)
	GetProbeStream() (core.IStream, error)
	GetBandwidthStream() (core.IStream, error)
	QualitySnapshot() QualitySnapshot
	QualitySummary() QualitySummary
	FrameHeaderEnabled() bool
	ProbeConfig() Extend
}

type makeStreamFunc func(addr string, config string, readCounter, writeCounter stats.Counter) (core.IStream, error)
type makeStreamMakerFunc = func(ctx context.Context, addr string, config string, readCounter, writeCounter stats.Counter) (core.IStreamMaker, error)

func NewOutput(name string, output string, config string, extendStr string, readCounter, writeCounter stats.Counter) (output, error) {
	proto, addr, err := parseProtocol(output)
	if err != nil {
		return nil, err
	}

	var extend Extend
	if proto == TcpMux {
		extend, err = parseTCPMuxExtend(extendStr)
	} else {
		extend, err = parseExtend(extendStr)
	}
	if err != nil {
		return nil, err
	}

	var makeStream makeStreamFunc
	var makeStreamMaker makeStreamMakerFunc

	switch proto {
	case TCP:
		makeStream = dialTCP
	case TcpMux:
		makeStreamMaker = dialTCPYamuxBuilder
	case QUIC:
		makeStreamMaker = dialQUICBuilder
	case KCP:
		makeStream = dialKCP
	case KcpMux:
		makeStreamMaker = dialKCPBuilder
	case KCPX:
		makeStream = dialKCPX
	case KCPXMux:
		makeStreamMaker = dialKCPXBuilder
	case UDP:
		makeStream = dialUDP
	default:
		return nil, errors.New("unknown protocol")
	}

	o := &Output{
		makeStream: makeStream, makeStreamMaker: makeStreamMaker,
		name: name, addr: addr, config: config, extend: extend,
		poolNum: extend.MuxConn, autoExpire: extend.AutoExpire,
		readCounter: readCounter, writeCounter: writeCounter,
		quality: NewQualityTracker(name, addr, readCounter, writeCounter, extend.FrameHeaderEnable, extend.ProbeWindowSize),
	}
	if proto == TcpMux {
		o.poolNum = extend.MuxMinConn
	}
	if err := o.CheckCfg(); err != nil {
		return nil, err
	}
	for k := range o.poolNum {
		o.makerPools = append(o.makerPools, &streamMakerContainer{name: o.name, slot: k})
	}
	if proto == TcpMux {
		o.pool = newTCPMuxPool(o)
	}
	return o, nil
}

type Output struct {
	pool            *tcpMuxPool
	makeStreamMaker makeStreamMakerFunc
	makeStream      makeStreamFunc

	addr   string
	config string
	name   string
	extend Extend

	poolNum    int // 预建连接数，TCPMux 对应最小连接数
	makerPools []*streamMakerContainer
	poolIdx    atomic.Uint32

	autoExpire    int //此值>0，当makerPool中的连接时间（秒）达到此值时，会重建连接
	redialBackoff time.Duration

	close atomic.Bool

	readCounter  stats.Counter
	writeCounter stats.Counter
	quality      *QualityTracker
}

func (p *Output) CheckCfg() error {
	//下面的stream模式是指，单个连接可以创建多个子连接，而非stream模式下，单个连接仅有一个
	//非stream模式下，单个连接不可复用，所以poolNum无用，而stream模式下，单个连接可以使用mux技术创建新的子连接,所以poolNum有用
	if p.poolNum <= 0 && p.makeStreamMaker != nil {
		return errors.New("stream模式下，预连接数muxConn不可为0")
	}

	if p.poolNum > 0 && p.makeStream != nil {
		return errors.New("非stream模式下，预连接数muxConn值无用，不可大于0")
	}
	return nil
}

func (p *Output) Run() error {
	for _, w := range p.makerPools {
		w.SetMaker(p.waitCreateStreamMakerForSlot(w, false, ""), p.autoExpire)
		if p.close.Load() {
			return errors.New("出口已关闭")
		}
	}
	if p.pool != nil {
		return p.pool.start()
	}
	connStreamGauge.Reset()
	return nil
}

// 默认通过makeStream临时创建，不存在makeStream时，则一定从streamMaker池中取streamMaker来创建stream(多路复用情况下)
func (p *Output) GetStream() (core.IStream, error) {
	return p.getStream(true, "")
}

func (p *Output) GetProbeStream() (core.IStream, error) {
	return p.getStream(false, "probe")
}

func (p *Output) GetBandwidthStream() (core.IStream, error) {
	return p.getStream(false, "bandwidth")
}

func (p *Output) getStream(trackQuality bool, purpose string) (stream core.IStream, err error) {
	now := time.Now()
	status := ""
	kind := 0
	switch purpose {
	case "probe":
		kind = 1
	case "bandwidth":
		kind = 2
	}
	defer func() {
		duration := time.Since(now).Seconds()
		openStreamHistogram.WithLabelValues(status).Observe(duration)
		if m := currentMuxMonitor.Load(); p.pool != nil && m != nil {
			result := "success"
			if err != nil {
				result = "error"
			}
			m.opens.WithLabelValues(p.name, muxPurposes[kind], result).Observe(duration)
		}
	}()

	if purpose != "" {
		purpose += "_"
	}
	if p.makeStream != nil {
		status = purpose + "makeStream"
		stream, err = p.makeStream(p.addr, p.config, p.readCounter, p.writeCounter)
	} else if p.pool != nil {
		status = purpose + "openStream"
		stream, err = p.pool.open(kind)
	} else {
		if p.poolNum <= 0 {
			return nil, errors.New("poolnum<=0")
		}
		status = purpose + "openStream"
		idx, maker, ok := p.getStreamMaker()
		if !ok {
			logrus.Warn("等待创建复用连接")
			idx, maker, err = p.waitStreamMakerCreated()
			status = purpose + "waitMaker"
		}
		if err != nil {
			status = purpose + "returnError"
			logrus.WithError(err).Warn("等待创建复用连接失败")
		} else {
			connStreamGauge.WithLabelValues(util.ToString(idx)).Inc()
			stream, err = maker.OpenStream()
			if err != nil {
				p.makerPools[idx].invalidate(maker)
			}
		}
	}
	if err != nil {
		if trackQuality {
			p.quality.RecordOpenFailure()
		}
		return nil, err
	}
	if trackQuality {
		p.quality.RecordOpenSuccess()
		stream = p.wrapQualityStream(stream)
	}
	return stream, nil
}

func (p *Output) getStreamMaker() (int, core.IStreamMaker, bool) {
	// 遍历 pool 找到已有 maker 的 slot
	for range p.poolNum {
		idx := int((p.poolIdx.Add(1) - 1) % uint32(p.poolNum))

		w := p.makerPools[idx]
		if m, ok := w.GetMaker(); ok {
			return idx, m, true
		}

		// 如果没有 maker，就尽量 **只启动一次** 创建任务（TryStartCreate 内部保证原子性）
		// 其它并发者不会重复启动创建 goroutine。
		started := w.TryStartCreate(func() {
			trigger := w.consumeTrigger()
			// 创建函数在单独的 goroutine 中执行
			m := p.waitCreateStreamMakerForSlot(w, true, trigger)
			// 无论成功或失败都调用 SetMaker（nil 表示创建失败/关闭等）
			// SetMaker 里应该处理 nil 的安全性
			w.SetMaker(m, p.autoExpire)
		})

		if started {
			connStreamGauge.WithLabelValues(util.ToString(idx)).Set(0)
		}
	}

	return 0, nil, false
}

func (p *Output) waitStreamMakerCreated() (int, core.IStreamMaker, error) {
	now := time.Now()
	for {
		if time.Since(now) > time.Second {
			return -1, nil, errors.New("waitStreamMakerCreated timeout")
		}

		if p.close.Load() {
			return -1, nil, errors.New("output closed")
		}

		for i := range p.poolNum {

			w := p.makerPools[i]

			if m, ok := w.GetMaker(); ok {
				return i, m, nil
			}
		}
		time.Sleep(time.Millisecond * 50)
	}
}

func (p *Output) waitCreateStreamMaker() core.IStreamMaker {
	return p.waitCreateStreamMakerForSlot(nil, false, "")
}

func (p *Output) waitCreateStreamMakerForSlot(w *streamMakerContainer, isRedial bool, trigger string) core.IStreamMaker {
	backoff := p.redialBackoff
	if backoff <= 0 {
		backoff = time.Second
	}
	if trigger == "" {
		trigger = muxTriggerOther
	}
	redialStart := time.Now()
	attempt := 0
	slot := -1
	var targetGen uint64
	if w != nil {
		slot = w.slot
		targetGen = w.nextGen()
	}

	for {
		if p.close.Load() {
			return nil
		}
		attempt++
		attemptStart := time.Now()
		ctx := context.Background()
		if p.pool != nil && w != nil {
			ctx = withMuxDialMeta(p.pool.ctx, p.name, slot, targetGen)
		}
		logrus.Debug("creating StreamMaker....")
		if conn, err := p.makeStreamMaker(ctx, p.addr, p.config, p.readCounter, p.writeCounter); err == nil {
			logrus.Debug("creating StreamMaker ok")
			if p.pool != nil && isRedial {
				dur := time.Since(attemptStart)
				currentMuxMonitor.Load().recordRedial(p.name, slot, "success", trigger, dur)
				logrus.WithFields(logrus.Fields{
					"tunnel":     p.name,
					"slot":       slot,
					"gen":        targetGen,
					"trigger":    trigger,
					"attempts":   attempt,
					"attempt_ms": dur.Milliseconds(),
					"total_ms":   time.Since(redialStart).Milliseconds(),
				}).Info("TCPMux 拨出槽重拨成功")
			}
			return conn
		} else {
			//如果关闭了，就不再重连
			if p.close.Load() {
				return nil
			}
			if p.pool != nil && isRedial {
				dur := time.Since(attemptStart)
				reason := classifyRedialError(err)
				currentMuxMonitor.Load().recordRedial(p.name, slot, "error", reason, dur)
				logrus.WithFields(logrus.Fields{
					"tunnel":     p.name,
					"slot":       slot,
					"gen":        targetGen,
					"trigger":    trigger,
					"attempt":    attempt,
					"attempt_ms": dur.Milliseconds(),
					"total_ms":   time.Since(redialStart).Milliseconds(),
					"reason":     reason,
				}).WithError(err).Warn("TCPMux 拨出槽重拨失败")
			} else {
				logrus.Warn("re-connecting:", err)
			}
			if p.pool == nil {
				time.Sleep(backoff)
			} else {
				select {
				case <-p.pool.ctx.Done():
					return nil
				case <-time.After(backoff):
				}
			}
		}
	}
}

func (p *Output) Close() error {
	p.close.Store(true)
	if p.pool != nil {
		p.pool.stop()
		return nil
	}
	for _, v := range p.makerPools {
		err := v.Close()
		if err != nil {
			logrus.WithError(err).Error("Close")
		}
	}
	return nil
}

func (p *Output) wrapQualityStream(stream core.IStream) core.IStream {
	p.quality.RecordStreamOpen()
	return &qualityStream{IStream: stream, tracker: p.quality}
}

func (p *Output) QualitySnapshot() QualitySnapshot {
	return p.quality.Snapshot()
}

func (p *Output) QualitySummary() QualitySummary {
	return p.quality.Summary()
}

func (p *Output) FrameHeaderEnabled() bool {
	return p.extend.FrameHeaderEnable
}

func (p *Output) ProbeConfig() Extend {
	return p.extend
}

type qualityStream struct {
	core.IStream
	tracker *QualityTracker
	closed  atomic.Bool
}

func (s *qualityStream) Close() error {
	if s.closed.CompareAndSwap(false, true) {
		s.tracker.RecordStreamClose()
	}
	return s.IStream.Close()
}

func outputTracker(out output) *QualityTracker {
	if concrete, ok := out.(*Output); ok {
		return concrete.quality
	}
	return NewQualityTracker("", "", nil, nil, false, 0)
}
