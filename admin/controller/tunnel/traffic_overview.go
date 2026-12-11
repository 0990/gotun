package tunnel

import (
	"net/http"
	"time"

	"github.com/0990/gotun/admin/response"
	"github.com/0990/gotun/tun"
)

func TrafficOverview(mgr *tun.Manager) http.HandlerFunc {
	snapshot := response.JSON(func(*http.Request) (response.Ret, error) {
		return response.Ret{Code: http.StatusOK, Data: mgr.RecentTrafficOverview(time.Now())}, nil
	})
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		snapshot(w, r)
	}
}
