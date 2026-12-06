package tun

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"time"

	"github.com/0990/gotun/pkg/probehistory"
	"github.com/sirupsen/logrus"
)

// OpenProbeHistory 只能在启动隧道之前调用，后续重建实例共用同一个历史库。
func (m *Manager) OpenProbeHistory() error {
	m.lock.Lock()
	defer m.lock.Unlock()
	if m.history != nil {
		return nil
	}
	if len(m.services) > 0 || len(m.routes) > 0 {
		return errors.New("探测历史需要在启动隧道前初始化")
	}
	history, err := probehistory.Open(filepath.Join(m.tunDir, "probe-history.db"))
	if err != nil {
		return err
	}
	m.history = history
	return nil
}

func (m *Manager) CloseProbeHistory() error {
	if m.history == nil {
		return nil
	}
	return m.history.Close()
}

func (m *Manager) QueryProbeHistory(ctx context.Context, filter probehistory.Filter) (probehistory.Page, error) {
	if m.history == nil {
		return probehistory.Page{}, errors.New("探测历史尚未启用")
	}
	return m.history.Query(ctx, filter)
}

func (m *Manager) ProbeHistoryTimeline(ctx context.Context, filter probehistory.Filter) (probehistory.Timeline, error) {
	if m.history == nil {
		return probehistory.Timeline{}, errors.New("探测历史尚未启用")
	}
	return m.history.Timeline(ctx, filter)
}

func (m *Manager) RecentProbeOverview(ctx context.Context) (probehistory.Overview, error) {
	if m.history == nil {
		return probehistory.Overview{}, errors.New("探测历史尚未启用")
	}
	// 对齐高频探测的自然十秒桶，避免同一格中不同探测的时间边界错开。
	until := time.Now().Truncate(10 * time.Second)
	overview, err := m.history.RecentOverview(ctx, until)
	if err != nil {
		return overview, err
	}

	services := m.AllService()
	current := make(map[string]bool, len(services))
	for _, service := range services {
		uuid := service.Cfg().UUID
		current[uuid] = true
		if server, ok := service.(*Server); ok && server.links != nil {
			if echo := server.links.series["echo"]; echo != nil {
				if overview.Tunnels[uuid] == nil {
					overview.Tunnels[uuid] = &probehistory.TunnelOverview{}
				}
				stats := echo.WindowStats(time.UnixMilli(overview.SinceMS), until)
				overview.Tunnels[uuid].EchoStats = &stats
			}
		}
	}
	for uuid := range overview.Tunnels {
		if !current[uuid] {
			delete(overview.Tunnels, uuid)
		}
	}
	// 入口启停后依然显示配置来源，区分没有探测样本和未加入完整链路入口。
	for _, route := range m.AllRoute(RouteModeInput) {
		cfg := route.RouteCfg()
		if !cfg.usesFullPathProbe() {
			continue
		}
		for _, member := range cfg.Members {
			service := services[member]
			if service == nil {
				continue
			}
			uuid := service.Cfg().UUID
			entry := overview.Tunnels[uuid]
			if entry == nil {
				entry = &probehistory.TunnelOverview{}
				overview.Tunnels[uuid] = entry
			}
			if !slices.Contains(entry.Entrances, cfg.Name) {
				entry.Entrances = append(entry.Entrances, cfg.Name)
			}
		}
	}
	for _, entry := range overview.Tunnels {
		slices.Sort(entry.Entrances)
	}
	return overview, nil
}

func (m *Manager) recordProbeHistory(record probehistory.Record) {
	if m.history == nil {
		return
	}
	if err := m.history.Record(record); err != nil {
		logrus.WithError(err).WithField("tunnel_uuid", record.TunnelUUID).Error("记录探测历史失败")
	}
}

func (m *Manager) attachProbeHistory(s Service) {
	if m.history == nil {
		return
	}
	var out output
	switch svc := s.(type) {
	case *Server:
		out = svc.output
	case *Frpc:
		out = svc.output
	default:
		return
	}
	cfg := s.Cfg()
	outputTracker(out).recordProbe = func(at time.Time, success bool, ms int64, message string) {
		status := "normal"
		if !success {
			status = "failed"
		}
		m.recordProbeHistory(probehistory.Record{TunnelUUID: cfg.UUID, Time: at, Kind: "frame", Status: status, DurationMS: ms, Error: message})
	}
}
