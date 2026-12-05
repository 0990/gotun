package route

import (
	"encoding/json"
	"net/http"

	"github.com/0990/gotun/admin/response"
	"github.com/0990/gotun/tun"
)

func ProbeOverview(mgr *tun.Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		overview, err := mgr.RecentRouteProbeOverview(r.Context())
		if err != nil {
			_ = json.NewEncoder(w).Encode(response.Ret{Code: 500, Msg: "查询入口探测失败：" + err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(response.Ret{Code: 200, Data: overview})
	}
}
