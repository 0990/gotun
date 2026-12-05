package tunnel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/0990/gotun/tun"
)

func TestLinkConfigRoundTripAndAPI(t *testing.T) {
	m := tun.NewManager(t.TempDir())
	if err := m.OpenProbeHistory(); err != nil {
		t.Fatal(err)
	}
	defer m.CloseProbeHistory()
	cfg := tun.Config{UUID: "x", Name: "链路", Disabled: true, Input: "udp@127.0.0.1:8101", Output: "udp@127.0.0.1:8102", OutCryptMode: "gcm", OutCryptKey: "hidden-test-key", Probe: tun.LinkConfig{Enabled: true, SocksMember: "tcp", Target: "127.0.0.1:8082", Group: "A", IntervalMS: 300, UDPHop: true}}
	model := Config2Model(cfg)
	restored, err := Model2Config(&model)
	if err != nil || restored.Probe != cfg.Probe {
		t.Fatal("探测配置往返不一致")
	}
	if err := m.AddService(cfg, true); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		handler http.HandlerFunc
		url     string
		want    int
	}{
		{Links(m), "/api/link/list", 200},
		{LinkHistory(m), "/api/link/history?uuid=x&window=10m", 200},
		{LinkHistory(m), "/api/link/history?uuid=x&window=0", 500},
		{LinkDecisions(m), "/api/link/decisions?uuid=x", 500},
	} {
		w := httptest.NewRecorder()
		tt.handler(w, httptest.NewRequest("GET", tt.url, nil))
		var result struct{ Code int }
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Code != tt.want || strings.Contains(w.Body.String(), cfg.OutCryptKey) {
			t.Fatal(w.Body.String())
		}
	}
	t.Setenv("GOTUN_HOP_TOKEN", strings.Repeat("k", 32))
	w := httptest.NewRecorder()
	LinkHop(m)(w, httptest.NewRequest("GET", "/api/link/hop?name=x", nil))
	if w.Code != 404 {
		t.Fatal("未授权访问不应返回样本")
	}
}
