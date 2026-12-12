package relay

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/0990/gotun/admin/controller/tunnel"
	"github.com/0990/gotun/admin/response"
	"github.com/0990/gotun/tun"
)

func TestUpstreamChecksDraftAndSavedCredentials(t *testing.T) {
	const token = "test-relay-credential-123456"
	const wrongToken = "wrong-relay-credential-123456"
	peer := tun.NewManager(t.TempDir())
	if err := peer.SaveRelay(tun.RelayUpdate{LocalToken: new(token), Upstreams: []tun.RelayUpstreamUpdate{}}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/link/hop", tunnel.LinkHop(peer))
	upstream := httptest.NewServer(mux)
	t.Cleanup(upstream.Close)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer "+token {
			t.Error("更改地址后不得使用原上游令牌")
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(other.Close)
	m := tun.NewManager(t.TempDir())
	test := TestUpstream(m)
	valid := tun.RelayUpstreamUpdate{RelayUpstreamView: tun.RelayUpstreamView{Alias: "PEER", Address: upstream.URL}, Token: token}
	check := func(input tun.RelayUpstreamUpdate, want int) {
		t.Helper()
		body, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		test(w, httptest.NewRequest(http.MethodPost, "/api/relay/test", strings.NewReader(string(body))))
		var result response.Ret
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Code != want {
			t.Fatalf("测试结果错误：%s", w.Body.String())
		}
	}
	check(valid, http.StatusOK)
	if got := m.RelaySettings().Upstreams; len(got) != 0 {
		t.Fatal("测试不得保存草稿")
	}
	if err := m.SaveRelay(tun.RelayUpdate{Upstreams: []tun.RelayUpstreamUpdate{valid}}); err != nil {
		t.Fatal(err)
	}
	wrong := valid
	wrong.Token = wrongToken
	check(wrong, http.StatusInternalServerError)
	check(tun.RelayUpstreamUpdate{RelayUpstreamView: valid.RelayUpstreamView}, http.StatusOK)
	check(tun.RelayUpstreamUpdate{RelayUpstreamView: tun.RelayUpstreamView{Alias: valid.Alias, Address: other.URL}}, http.StatusInternalServerError)
	check(tun.RelayUpstreamUpdate{RelayUpstreamView: tun.RelayUpstreamView{Address: other.URL}, Token: wrongToken}, http.StatusInternalServerError)
}
