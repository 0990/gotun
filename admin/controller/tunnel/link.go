package tunnel

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/0990/gotun/admin/response"
	"github.com/0990/gotun/tun"
)

func Links(m *tun.Manager) http.HandlerFunc {
	return response.JSON(func(r *http.Request) (response.Ret, error) {
		return response.Ret{Code: 200, Data: m.Links()}, nil
	})
}

var linkWindows = map[string]time.Duration{"10m": 10 * time.Minute, "1h": time.Hour, "24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour}

func LinkHistory(m *tun.Manager) http.HandlerFunc {
	return response.JSON(func(r *http.Request) (response.Ret, error) {
		w := linkWindows[r.FormValue("window")]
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

// 仅供节点间验证令牌和查询本地单跳，无管理权限。
func LinkHop(m *tun.Manager) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		token := m.LocalRelayToken()
		if len(token) < 24 || subtle.ConstantTimeCompare([]byte("Bearer "+token), []byte(r.Header.Get("Authorization"))) != 1 {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		if q.Get("check") == "1" {
			w.Header().Set(tun.RelayCheckHeader, "1")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if q.Has("since") || q.Has("until") {
			until, window := hopHistoryWindow(q.Get("since"), q.Get("until"))
			if window == 0 {
				http.Error(w, "无效的历史区间或节点时钟偏差过大", http.StatusBadRequest)
				return
			}
			h, err := m.LocalHopHistory(r.Context(), q.Get("name"), until, window)
			if err != nil {
				http.Error(w, "本地单跳历史不可用", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(h)
			return
		}
		h, ok := m.LocalHop(q.Get("name"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(h)
	}
}

// 与最新样本使用相同的时钟容差，仅接受看板支持的时间范围。
func hopHistoryWindow(from, to string) (time.Time, time.Duration) {
	since, err := strconv.ParseInt(from, 10, 64)
	if err != nil {
		return time.Time{}, 0
	}
	until, err := strconv.ParseInt(to, 10, 64)
	end := time.UnixMilli(until)
	if err != nil || time.Since(end).Abs() > 30*time.Second {
		return time.Time{}, 0
	}
	for _, d := range linkWindows {
		if since == until-d.Milliseconds() {
			return end, d
		}
	}
	return time.Time{}, 0
}
