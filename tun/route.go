package tun

import (
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/sirupsen/logrus"
)

// routeService 智能路由入口，透明转发到首选成员。
// 与 Server/Frpc/Frps 并列，是一个受 manager 管理的 Service。
type routeService struct {
	cfg      RouteConfig
	mgr      *Manager
	selector *routeSelector
	listener net.Listener

	bandwidth *BandwidthTracker
	closeOnce sync.Once

	// 首选 member 切换记录（watcher 轮询 selector，变化时写入环形缓冲）
	switchLog *routeSwitchLog
	watchStop chan struct{}

	StatusX
}

// newRouteService 构造智能路由入口（需要 manager 以解析 member）
func newRouteService(cfg RouteConfig, mgr *Manager) (*routeService, error) {
	if err := cfg.validateBasic(); err != nil {
		return nil, err
	}

	s := &routeService{
		cfg:       cfg,
		mgr:       mgr,
		selector:  newRouteSelector(mgr, cfg.Members),
		bandwidth: NewBandwidthTracker(false), // 智能路由自身不做带宽测试
		switchLog: &routeSwitchLog{},
		watchStop: make(chan struct{}),
	}
	s.SetStatus("init")
	if cfg.usesFullPathProbe() {
		s.selector.quality = newRouteQualityMonitor(cfg, mgr, s.switchLog)
	}

	return s, nil
}

func (s *routeService) Run() error {
	// 无论启用与否都跟踪首选 member 变化（选址随 member 健康实时变化，禁用期间也记录）
	if s.selector.quality == nil {
		go s.watchSwitch()
	}

	if s.cfg.Disabled {
		// 禁用入口不监听
		s.SetStatus("disabled")
		return nil
	}
	s.SetStatus("input run...")
	lis, err := net.Listen("tcp", s.cfg.Listen)
	if err != nil {
		s.SetStatus(fmt.Sprintf("input run:%s", err.Error()))
		return err
	}
	s.listener = lis
	s.SetStatus("running")
	go s.serveInput()
	if s.selector.quality != nil {
		go s.selector.quality.run()
	}
	return nil
}

// watchSwitch 轮询首选 member，发现变化时写入切换记录，直至 Close
func (s *routeService) watchSwitch() {
	last := s.selector.preferred()
	if last != "" {
		// 启动时的初始选中也记一条（From 为空表示此前无可用 member）
		s.switchLog.record("", last)
	}
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-s.watchStop:
			return
		case <-t.C:
			cur := s.selector.preferred()
			if cur != last {
				s.switchLog.record(last, cur)
				last = cur
				if s.mgr != nil {
					s.mgr.emitEvent(ManagerEvent{Kind: ManagerEventRouteChanged})
				}
			}
		}
	}
}

// serveInput 入口模式 accept 循环
func (s *routeService) serveInput() {
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			logrus.WithError(err).Error("route input accept")
			return
		}
		go s.handleInputConn(conn)
	}
}

// handleInputConn 入口模式数据面：按选址把字节透明转发到所选 member 的 input 监听地址
func (s *routeService) handleInputConn(src net.Conn) {
	defer src.Close()

	err := s.selector.tryForward(func(svc Service) (bool, error) {
		if q := s.selector.quality; q != nil && q.cfg.Quality.LinkMode == "auto" && q.cfg.Quality.IndependentUDP {
			if q.forwardWithUDP(src, svc) {
				return true, nil
			}
		}
		_, addr, err := parseProtocol(svc.Cfg().Input)
		if err != nil {
			return false, err
		}
		dst, err := net.Dial("tcp", addr)
		if err != nil {
			return false, err
		}
		// 命中：开始双向转发（阻塞直至连接结束）
		relayConn(src, dst)
		return true, nil
	})
	if err != nil {
		logrus.WithError(err).WithField("route", s.cfg.Name).Debug("route input no available member")
	}
}

// relayConn 双向拷贝，任一方向结束即关闭两端
func relayConn(a, b net.Conn) {
	defer a.Close()
	defer b.Close()

	var wg sync.WaitGroup
	copyTo := func(dst, src net.Conn) {
		_, _ = io.Copy(dst, src)
		if tc, ok := dst.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
	}
	wg.Go(func() { copyTo(a, b) })
	wg.Go(func() { copyTo(b, a) })
	wg.Wait()
}

func (s *routeService) Close() error {
	s.closeOnce.Do(func() {
		if s.selector.quality != nil {
			s.selector.quality.close()
		}
		close(s.watchStop)
		if s.listener != nil {
			s.listener.Close()
		}
	})
	return nil
}

func (s *routeService) Cfg() Config {
	// Service 接口要求返回 tunnel Config；智能路由用 RouteConfig。
	// 仅填充共享字段（Name/UUID/Disabled/CreatedAt），供 manager 以名称为键管理。
	return Config{
		UUID:      s.cfg.UUID,
		Name:      s.cfg.Name,
		Disabled:  s.cfg.Disabled,
		CreatedAt: s.cfg.CreatedAt,
	}
}

// RouteCfg 返回智能路由自身的配置（供管理 API 使用）
func (s *routeService) RouteCfg() RouteConfig {
	return s.cfg
}

// PreferredMember 返回当前首选 member 名称（供管理列表显示实时状态）
func (s *routeService) PreferredMember() string {
	if s.selector == nil {
		return ""
	}
	return s.selector.preferred()
}

// SwitchEvents 返回最近的首选 member 切换记录（最新在前，最多 routeSwitchLogMax 条）
func (s *routeService) SwitchEvents() []RouteSwitchEvent {
	return s.switchLog.list()
}

// MemberHealth 返回各 member 的健康状态（member 名称 -> up/degraded/down/disabled）
func (s *routeService) MemberHealth() map[string]string {
	out := map[string]string{}
	if s.mgr == nil {
		return out
	}
	for _, name := range s.cfg.Members {
		if svc, ok := s.mgr.GetService(name); ok {
			out[name] = svc.QualitySummary().Status
			continue
		}
		out[name] = QualityStatusDisabled
	}
	return out
}

// MemberQuality 返回完整业务路径快照；旧版单跳入口没有此数据。
func (s *routeService) MemberQuality() map[string]RouteMemberQuality {
	if s.selector.quality == nil {
		return nil
	}
	return s.selector.quality.snapshot()
}

// QualitySummary 保留单跳健康兼容字段，完整路径评估由 MemberQuality 提供。
func (s *routeService) QualitySummary() QualitySummary {
	for _, svc := range s.selector.candidates() {
		return svc.QualitySummary()
	}
	return QualitySummary{Status: QualityStatusDown, LastError: "no available member"}
}

// QualityDetails 报告各 member 的健康快照，key 为 member 名称
func (s *routeService) QualityDetails() map[string]QualitySnapshot {
	out := map[string]QualitySnapshot{}
	for _, name := range s.cfg.Members {
		if svc, ok := s.mgr.GetService(name); ok {
			if srv, isServer := svc.(*Server); isServer {
				out[name] = srv.output.QualitySnapshot()
				continue
			}
		}
		out[name] = QualitySnapshot{Status: QualityStatusDisabled}
	}
	return out
}

func (s *routeService) BandwidthSummary() BandwidthSummary {
	return s.bandwidth.Summary()
}

// BandwidthTest 智能路由自身不提供带宽测试
func (s *routeService) BandwidthTest() (BandwidthSummary, error) {
	return s.bandwidth.DisabledSummary("smart route: use member bandwidth test"), nil
}

// Probe 触发各 member 的探测
func (s *routeService) Probe() bool {
	triggered := false
	for _, name := range s.cfg.Members {
		if svc, ok := s.mgr.GetService(name); ok {
			if svc.Probe() {
				triggered = true
			}
		}
	}
	return triggered
}
