package tunnel

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/0990/gotun/admin/response"
	"github.com/0990/gotun/tun"
)

func Links(m *tun.Manager) http.HandlerFunc {
	return response.JSON(func(r *http.Request) (response.Ret, error) {
		return response.Ret{Code: 200, Data: m.Links()}, nil
	})
}
func LinkHistory(m *tun.Manager) http.HandlerFunc {
	return response.JSON(func(r *http.Request) (response.Ret, error) {
		w := map[string]time.Duration{"10m": 10 * time.Minute, "1h": time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour}[r.FormValue("window")]
		if w == 0 {
			return response.Ret{}, errors.New("无效的历史区间")
		}
		h, err := m.LinkHistory(r.Context(), r.FormValue("uuid"), w)
		return response.Ret{Code: 200, Data: h}, err
	})
}
func LinkDecisions(m *tun.Manager) http.HandlerFunc {
	return response.JSON(func(r *http.Request) (response.Ret, error) {
		h, err := m.LinkDecisions(r.Context(), r.FormValue("uuid"))
		return response.Ret{Code: 200, Data: h}, err
	})
}

func RefreshUpstreamHop(m *tun.Manager) http.HandlerFunc {
	return response.JSON(func(r *http.Request) (response.Ret, error) {
		h, err := m.RefreshUpstreamHop(r.Context(), r.URL.Query().Get("uuid"))
		return response.Ret{Code: http.StatusOK, Data: h}, err
	})
}

// 仅供节点间验证令牌和查询单跳最新值，无管理权限。
func LinkHop(m *tun.Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		token := m.LocalRelayToken()
		if len(token) < 24 || subtle.ConstantTimeCompare([]byte("Bearer "+token), []byte(r.Header.Get("Authorization"))) != 1 {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("check") == "1" {
			w.Header().Set(tun.RelayCheckHeader, "1")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		h, ok := m.LocalHop(r.FormValue("name"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(h)
	}
}
