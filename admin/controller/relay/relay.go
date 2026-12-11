package relay

import (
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

func Save(m *tun.Manager) http.HandlerFunc {
	save := response.Change(m.SaveRelay)
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		save(w, r)
	}
}
