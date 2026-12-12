package relay

import (
	"errors"
	"net/http"

	"github.com/0990/gotun/admin/response"
	"github.com/0990/gotun/tun"
)

func Get(m *tun.Manager) http.HandlerFunc {
	get := response.JSON(func(*http.Request) (response.Ret, error) {
		return response.Ret{Code: http.StatusOK, Data: m.RelaySettings()}, nil
	})
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		get(w, r)
	}
}

func LocalToken(m *tun.Manager) http.HandlerFunc {
	get := response.JSON(func(*http.Request) (response.Ret, error) {
		token := m.LocalRelayToken()
		if token == "" {
			return response.Ret{}, errors.New("本机 RELAY 令牌未配置")
		}
		return response.Ret{Code: http.StatusOK, Data: token}, nil
	})
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		get(w, r)
	}
}

func TestUpstream(m *tun.Manager) http.HandlerFunc {
	test := response.JSON(func(r *http.Request) (response.Ret, error) {
		up, err := response.Body[tun.RelayUpstreamUpdate](r)
		if err != nil {
			return response.Ret{}, err
		}
		return response.Ret{Code: http.StatusOK}, m.TestRelayUpstream(r.Context(), up)
	})
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		test(w, r)
	}
}

func Save(m *tun.Manager) http.HandlerFunc {
	save := response.Change(m.SaveRelay)
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		save(w, r)
	}
}
