package tunnel

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/0990/gotun/admin/response"
	"github.com/0990/gotun/pkg/probehistory"
	"github.com/0990/gotun/pkg/util"
	"github.com/0990/gotun/tun"
)

// ProbeHistory 查询逐次明细或状态时间图，可限定到入口中的指定线路。
func ProbeHistory(mgr *tun.Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		reply := func(code int, message string, data any) {
			_ = json.NewEncoder(w).Encode(response.Ret{Code: code, Msg: message, Data: data})
		}
		params := r.URL.Query()
		f := probehistory.Filter{TunnelUUID: params.Get("uuid"), Kind: params.Get("kind"), Status: params.Get("status"), Limit: 50}
		if routeUUID := params.Get("route_uuid"); routeUUID != "" {
			entry, ok := mgr.GetRouteByUUID(routeUUID)
			if !ok || entry.RouteCfg().Mode != tun.RouteModeInput {
				reply(404, "智能路由入口不存在", nil)
				return
			}
			cfg := entry.RouteCfg()
			member := params.Get("member")
			if !slices.Contains(cfg.Members, member) {
				reply(404, "该线路不属于此入口", nil)
				return
			}
			svc, ok := mgr.GetService(member)
			if !ok {
				reply(404, "入口线路已不存在", nil)
				return
			}
			f.TunnelUUID, f.Kind = svc.Cfg().UUID, "frame"
			if cfg.ProbeMode == tun.RouteProbeFullPath {
				f.Kind, f.RouteUUID = "route", routeUUID
			}
		} else if f.TunnelUUID == "" {
			reply(400, "缺少隧道 UUID", nil)
			return
		} else if _, ok := mgr.GetServiceByUUID(f.TunnelUUID); !ok {
			reply(404, "隧道不存在", nil)
			return
		}
		if f.Kind != "" && f.Kind != "frame" && f.Kind != "route" {
			reply(400, "未知探测类型", nil)
			return
		}
		switch f.Status {
		case "", "normal", "slow", "failed", "common_failure":
		default:
			reply(400, "未知探测结果", nil)
			return
		}
		for _, param := range []string{"since", "until", "before"} {
			value := params.Get(param)
			if value == "" {
				continue
			}
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil || n <= 0 {
				reply(400, "无效的查询参数："+param, nil)
				return
			}
			switch param {
			case "since":
				f.Since = time.UnixMilli(n)
			case "until":
				f.Until = time.UnixMilli(n)
			case "before":
				f.BeforeID = n
			}
		}
		if f.Until.IsZero() {
			f.Until = time.Now()
		}
		if f.Since.After(f.Until) {
			reply(400, "开始时间不能晚于结束时间", nil)
			return
		}
		if params.Get("view") == "timeline" {
			timeline, err := mgr.ProbeHistoryTimeline(r.Context(), f)
			if err != nil {
				reply(500, "查询探测时间图失败："+err.Error(), nil)
				return
			}
			reply(200, "", timeline)
			return
		}
		page, err := mgr.QueryProbeHistory(r.Context(), f)
		if err != nil {
			reply(500, "查询探测历史失败："+err.Error(), nil)
			return
		}
		for i := range page.Records {
			page.Records[i].Time = page.Records[i].Time.In(util.BeijingLocation)
		}
		reply(200, "", page)
	}
}
