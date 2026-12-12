package tun

import (
	"cmp"
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/0990/gotun/pkg/linkprobe"
	"github.com/0990/gotun/pkg/probehistory"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/sirupsen/logrus"
)

var linkMetrics = promauto.NewGaugeVec(prometheus.GaugeOpts{Name: "gotun_link_window", Help: "近五分钟链路质量，延迟和时长以毫秒计，比例为 0 至 1。"}, []string{"tunnel", "series", "stat"})

type linkMonitor struct {
	mgr           *Manager
	cfg           Config
	proto         protocol
	addr          string
	series        map[string]*linkprobe.Tracker
	ctx           context.Context
	cancel        context.CancelFunc
	life          sync.Mutex
	wg            sync.WaitGroup
	remoteMu      sync.Mutex
	remoteChecked time.Time
	remoteSample  int64
	remoteError   string
}

func newLinkMonitor(m *Manager, s *Server) *linkMonitor {
	cfg := s.Cfg()
	p := cfg.Probe
	if !p.Enabled && !p.UDPHop && p.RemoteNode == "" && !s.output.FrameHeaderEnabled() {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	l := &linkMonitor{mgr: m, cfg: cfg, ctx: ctx, cancel: cancel, series: make(map[string]*linkprobe.Tracker)}
	l.proto, _, _ = parseProtocol(cfg.Input)
	l.addr, _ = localListener(cfg.Input)
	add := func(name string) *linkprobe.Tracker {
		t := &linkprobe.Tracker{IndependentSamples: name == "remote"}
		if m.history != nil && name != "remote" {
			t.Save = func(step int, at time.Time, data any) {
				if err := m.history.RecordLink(cfg.UUID, name, step, at, data); err != nil {
					logrus.WithError(err).Warn("保存链路历史失败")
				}
			}
		}
		l.series[name] = t
		return t
	}
	if p.Enabled {
		add("echo")
		if l.proto != UDP {
			add("first")
		}
		if p.DNS != "" {
			add("dns")
		}
	}
	if p.RemoteNode != "" {
		add("remote")
	}
	if p.UDPHop {
		add("hop")
	} else if s.output.FrameHeaderEnabled() {
		t := add("hop")
		q := outputTracker(s.output)
		prev := q.recordProbe
		q.recordProbe = func(at time.Time, ok bool, ms int64, message string) {
			if prev != nil {
				prev(at, ok, ms, message)
			}
			if l.ctx.Err() != nil {
				return
			}
			a := linkprobe.Sample{At: at, RTT: time.Duration(max(0, ms)) * time.Millisecond}
			if !ok {
				a.Error = "单跳帧失败"
				a.Timeout = strings.Contains(message, "timeout")
			}
			t.Add(a)
		}
	}
	return l
}

func (l *linkMonitor) start() {
	l.life.Lock()
	defer l.life.Unlock()
	if l.ctx.Err() != nil {
		return
	}
	p := l.cfg.Probe
	o := p.options()
	ctx := l.ctx
	if p.Enabled {
		if l.proto == UDP {
			l.wg.Go(func() {
				linkprobe.UDP(ctx, l.series["echo"], o, func(c context.Context) (net.Conn, error) { return l.dialUDP(c, p.Target) })
			})
		} else {
			l.wg.Go(func() { linkprobe.TCP(ctx, l.series["echo"], o, l.dialTCP) })
			l.wg.Go(func() {
				cold := o
				cold.Interval = 10 * time.Second
				cold.Rotate = -1
				linkprobe.TCP(ctx, l.series["first"], cold, l.dialTCP)
			})
		}
		if p.DNS != "" {
			l.wg.Go(func() { linkprobe.Periodic(ctx, l.series["dns"], 30*time.Second, o.Timeout, l.dns) })
		}
	}
	if p.UDPHop {
		l.wg.Go(func() { linkprobe.Periodic(ctx, l.series["hop"], 2*time.Second, 1500*time.Millisecond, l.hop) })
	}
	l.wg.Go(func() {
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-tick.C:
				for name, t := range l.series {
					s := t.Snapshot(now)
					values := map[string]float64{
						"samples": float64(s.Count), "p50_ms": float64(s.P50), "p95_ms": float64(s.P95), "p99_ms": float64(s.P99),
						"jitter_ms": float64(s.Jitter), "failure_ratio": float64(s.Failed) / float64(max(1, s.Count)),
						"timeouts": float64(s.Timeout), "stalls": float64(s.Stalls), "stall_ms": float64(s.StallMS),
						"max_stall_ms": float64(s.MaxStallMS), "last_sample_seconds": float64(s.At) / 1000,
					}
					if l.proto == UDP && name == "echo" {
						values["sent"] = float64(s.Sent)
						values["loss_ratio"] = float64(s.Lost) / float64(max(1, s.Sent))
						values["reordered"] = float64(s.Reordered)
						values["late"] = float64(s.Late)
						values["duplicate"] = float64(s.Duplicate)
					}
					for k, v := range values {
						linkMetrics.WithLabelValues(l.cfg.Name, name, k).Set(v)
					}
				}
			}
		}
	})
}

func (l *linkMonitor) close() {
	l.life.Lock()
	defer l.life.Unlock()
	if l.ctx.Err() != nil {
		return
	}
	l.cancel()
	l.wg.Wait()
	l.remoteMu.Lock()
	defer l.remoteMu.Unlock()
	for _, t := range l.series {
		t.Close()
	}
	linkMetrics.DeletePartialMatch(prometheus.Labels{"tunnel": l.cfg.Name})
}

type LinkView struct {
	UUID        string                        `json:"uuid"`
	Name        string                        `json:"name"`
	Group       string                        `json:"group"`
	Network     string                        `json:"network"`
	Status      string                        `json:"status"`
	Remote      string                        `json:"remote,omitempty"`
	RemoteError string                        `json:"remote_error,omitempty"`
	Series      map[string]linkprobe.Stats    `json:"series"`
	Business    map[string]RouteMemberQuality `json:"business,omitempty"`
}

func (m *Manager) Links() []LinkView {
	now := time.Now()
	var views []LinkView
	routes := m.AllRoute()
	for _, svc := range m.AllService() {
		c := svc.Cfg()
		p, _, _ := parseProtocol(c.Input)
		v := LinkView{UUID: c.UUID, Name: c.Name, Network: "TCP", Group: c.Probe.Group, Status: svc.Status(), Series: map[string]linkprobe.Stats{}, Business: map[string]RouteMemberQuality{}}
		if p == UDP {
			v.Network = "UDP"
		}
		if s, ok := svc.(*Server); ok && s.links != nil {
			l := s.links
			if c.Probe.RemoteNode != "" {
				v.Remote = c.Probe.RemoteNode + " / " + c.Probe.RemoteTunnel
				l.remoteMu.Lock()
				v.RemoteError = l.remoteError
				l.remoteMu.Unlock()
			}
			for k, t := range l.series {
				v.Series[k] = t.Snapshot(now)
			}
		}
		for _, r := range routes {
			if rs, ok := r.(*routeService); ok {
				if q, ok := rs.MemberQuality()[c.Name]; ok {
					v.Business[r.Cfg().Name] = q
				}
			}
		}
		views = append(views, v)
	}
	slices.SortFunc(views, func(a, b LinkView) int { return strings.Compare(a.Group+"\x00"+a.Name, b.Group+"\x00"+b.Name) })
	return views
}

func (m *Manager) LinkHistory(ctx context.Context, uuid string, window time.Duration) (probehistory.LinkHistory, error) {
	if m.history == nil {
		return probehistory.LinkHistory{}, errors.New("历史库未启用")
	}
	svc, ok := m.GetServiceByUUID(uuid)
	if !ok {
		return probehistory.LinkHistory{}, errors.New("隧道不存在")
	}
	h, err := m.history.LinkHistory(ctx, uuid, time.Now(), window)
	if err != nil {
		return h, err
	}
	if p := svc.Cfg().Probe; p.RemoteNode != "" {
		if err := m.appendHopHistory(ctx, p, &h); err != nil {
			h.RemoteError = err.Error()
		}
	}
	return h, nil
}

func (m *Manager) LinkDecisions(ctx context.Context, uuid string) ([]probehistory.LinkPoint, error) {
	if m.history == nil {
		return nil, errors.New("历史库未启用")
	}
	if _, ok := m.GetRouteByUUID(uuid); !ok {
		return nil, errors.New("入口不存在")
	}
	now := time.Now()
	since := now.Add(-30 * 24 * time.Hour).UnixMilli()
	decisions, err := m.history.LinkEvents(ctx, uuid, -1, since, now.UnixMilli())
	if err != nil {
		return nil, err
	}
	changes, err := m.history.LinkEvents(ctx, uuid, -2, since, now.UnixMilli())
	if err != nil {
		return nil, err
	}
	points := append(decisions, changes...)
	slices.SortStableFunc(points, func(a, b probehistory.LinkPoint) int { return cmp.Compare(b.At, a.At) })
	return points, nil
}

// 正常退出时写完未满的统计桶。
func (m *Manager) StopLinkProbes() {
	for _, svc := range m.AllService() {
		if s, ok := svc.(*Server); ok && s.links != nil {
			s.links.close()
		}
	}
}
