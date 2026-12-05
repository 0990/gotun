// Package route 提供智能路由入口的管理 API handler。
// 两种模式（output 出口 / input 入口）共用一套 handler，通过 mode 区分持久化与列表过滤。
package route

import (
	"errors"
	"net/http"
	"sort"
	"strconv"

	"github.com/0990/gotun/admin/model"
	"github.com/0990/gotun/admin/response"
	"github.com/0990/gotun/pkg/util"
	"github.com/0990/gotun/tun"
)

func routeToModel(rs tun.RouteService) model.Route {
	cfg := rs.RouteCfg()

	status := rs.Status()
	if cfg.Disabled {
		status = "disabled"
	}

	health := rs.MemberHealth()
	quality := memberQuality(rs)
	noHealth := []string{}
	for name, h := range health {
		// 无健康数据（未开帧头探测 → disabled，或非 Server 类型）供 UI 提示
		if h == tun.QualityStatusDisabled && quality == nil {
			noHealth = append(noHealth, name)
		}
	}

	return model.Route{
		UUID:            cfg.UUID,
		Name:            cfg.Name,
		Disabled:        cfg.Disabled,
		Mode:            cfg.Mode,
		Listen:          cfg.Listen,
		InProtoCfg:      cfg.InProtoCfg,
		Members:         cfg.Members,
		Policy:          cfg.Policy,
		Quality:         cfg.Quality,
		MemberQuality:   quality,
		ProbeMode:       cfg.ProbeMode,
		ProbeWarnings:   cfg.ProbeWarnings,
		Status:          status,
		PreferredMember: rs.PreferredMember(),
		MemberHealth:    health,
		QualitySummary:  model.QualitySummary(rs.QualitySummary()),
		CreatedAt:       util.FormatBeijingTime(cfg.CreatedAt, "2006-01-02 15:04:05"),
		MemberNoHealth:  noHealth,
	}
}

func memberQuality(rs tun.RouteService) map[string]tun.RouteMemberQuality {
	if s, ok := rs.(interface {
		MemberQuality() map[string]tun.RouteMemberQuality
	}); ok {
		out := s.MemberQuality()
		for name, v := range out {
			v.LastProbeAt = v.LastProbeAt.In(util.BeijingLocation)
			out[name] = v
		}
		return out
	}
	return nil
}

func modelToRoute(m *model.Route) tun.RouteConfig {
	return tun.RouteConfig{
		UUID:       m.UUID,
		Name:       m.Name,
		Disabled:   m.Disabled,
		Mode:       m.Mode,
		Listen:     m.Listen,
		InProtoCfg: m.InProtoCfg,
		Members:    m.Members,
		Policy:     m.Policy,
		Quality:    m.Quality,
	}
}

func List(mgr *tun.Manager, mode, version string) func(http.ResponseWriter, *http.Request) {
	return response.ListHandler(version, func() []model.Route {
		routes := mgr.AllRoute(mode)
		records := make([]model.Route, 0, len(routes))
		for _, rs := range routes {
			records = append(records, routeToModel(rs))
		}
		sort.Slice(records, func(i, j int) bool { return records[i].CreatedAt > records[j].CreatedAt })
		return records
	})
}

// SwitchLog 返回指定入口的最近 member 切换记录（最新在前）
func SwitchLog(mgr *tun.Manager, mode string) func(http.ResponseWriter, *http.Request) {
	return response.JSON(func(r *http.Request) (response.Ret, error) {
		if err := r.ParseForm(); err != nil {
			return response.Ret{}, err
		}
		name := r.FormValue("name")
		if name == "" {
			return response.Ret{}, errors.New("lose name")
		}
		svc, ok := mgr.GetRoute(name)
		if !ok || svc.RouteCfg().Mode != mode {
			return response.Ret{}, errors.New("route not exist")
		}
		records := []model.RouteSwitchEvent{}
		for _, e := range svc.SwitchEvents() {
			records = append(records, model.RouteSwitchEvent{
				Time:   util.FormatBeijingTime(e.Time, "2006-01-02 15:04:05"),
				From:   e.From,
				To:     e.To,
				Reason: e.Reason,
			})
		}

		return response.Ret{Code: http.StatusOK, Data: records}, nil
	})
}

func Create(mgr *tun.Manager, mode string) func(http.ResponseWriter, *http.Request) {
	return response.Change(func(data model.Route) error {
		data.Mode = mode // 模式由端点决定，不信任客户端。
		return mgr.AddRoute(modelToRoute(&data), true)
	})
}

func Edit(mgr *tun.Manager, mode string) func(http.ResponseWriter, *http.Request) {
	return response.Change(func(data model.Route) error {
		data.Mode = mode
		return mgr.ReplaceRouteByUUID(modelToRoute(&data))
	})
}

func Delete(mgr *tun.Manager, mode string) func(http.ResponseWriter, *http.Request) {
	return response.Change(func(data model.Route) error { return mgr.RemoveRouteByUUID(data.UUID) })
}

func SetDisabled(mgr *tun.Manager, mode string) func(http.ResponseWriter, *http.Request) {
	return response.JSON(func(r *http.Request) (response.Ret, error) {
		if err := r.ParseForm(); err != nil {
			return response.Ret{}, err
		}
		name := r.FormValue("name")
		if name == "" {
			return response.Ret{}, errors.New("lose name")
		}
		disabled, err := strconv.ParseBool(r.FormValue("disabled"))
		if err != nil {
			return response.Ret{}, err
		}
		return response.Ret{Code: http.StatusOK, Msg: "success"}, mgr.SetRouteDisabled(name, disabled)
	})
}
