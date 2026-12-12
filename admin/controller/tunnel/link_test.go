package tunnel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/0990/gotun/pkg/linkprobe"
	"github.com/0990/gotun/pkg/probehistory"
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

func TestRelayHopHistory(t *testing.T) {
	const token = "local-test-relay-token-123456"
	t.Setenv("GOTUN_HOP_TOKEN", token)
	at := time.Now().Add(-3 * time.Minute).Truncate(time.Second)
	// 使用两个独立的历史库，停用隧道也应能查看保留期内的历史。
	node := func(name, series string, probe tun.LinkConfig) *tun.Manager {
		t.Helper()
		dir := t.TempDir()
		db, err := probehistory.Open(filepath.Join(dir, "probe-history.db"))
		if err != nil {
			t.Fatal(err)
		}
		id := name + "-uuid"
		record := func(key string, step int, when time.Time, data any) {
			t.Helper()
			if err := db.RecordLink(id, key, step, when, data); err != nil {
				t.Fatal(err)
			}
		}
		for _, step := range []int{10, 60} {
			record(series, step, at, linkprobe.Stats{Count: 5, P95: 37})
			record("remote", step, at, linkprobe.Stats{Count: 1, P95: 777})
			record("dns", step, at, linkprobe.Stats{Count: 2, P95: 99})
		}
		record(series, 0, at, linkprobe.Event{Start: at.Add(-time.Second).UnixMilli(), End: at.UnixMilli(), Peak: 1200})
		if series == "hop" {
			for i := range 101 {
				record("dns", 0, at.Add(time.Duration(i)*time.Second), linkprobe.Event{})
			}
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		m := tun.NewManager(dir)
		if err := m.OpenProbeHistory(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { m.CloseProbeHistory() })
		if err := m.AddService(tun.Config{UUID: id, Name: name, Disabled: true, Input: "tcp@127.0.0.1:8101", Output: "tcp@127.0.0.1:8102", Probe: probe}, false); err != nil {
			t.Fatal(err)
		}
		return m
	}
	peer := node("中转", "hop", tun.LinkConfig{RemoteNode: "OTHER", RemoteTunnel: "下一跳"})
	handler := LinkHop(peer)
	srv := httptest.NewServer(handler)
	defer srv.Close()
	t.Setenv("GOTUN_HOP_TEST", srv.URL)
	entry := node("入口", "echo", tun.LinkConfig{RemoteNode: "TEST", RemoteTunnel: "中转"})
	for key, window := range linkWindows {
		h, err := entry.LinkHistory(t.Context(), "入口-uuid", window)
		if err != nil || h.RemoteError != "" || len(h.Trends) != 3 || len(h.Events) != 2 {
			t.Fatalf("%s 历史异常：%+v %v", key, h, err)
		}
		v := h.Trends[2]
		if v.Series != "remote" || v.At != at.UnixMilli()/h.Step*h.Step || v.P95 != 37 || v.Count != 5 ||
			h.Events[1].Series != "remote" || h.Events[1].At != at.UnixMilli() {
			t.Fatalf("%s 上游时间或统计错误：%+v", key, h)
		}
	}
	until := time.Now().UnixMilli()
	for _, tc := range []struct {
		since, until int64
		token        string
		want         int
	}{
		{until - 600000, until, "", http.StatusNotFound},
		{until - 123, until, token, http.StatusBadRequest},
		{until - 660000, until - 60000, token, http.StatusBadRequest},
	} {
		r := httptest.NewRequest("GET", fmt.Sprintf("/api/link/hop?name=中转&since=%d&until=%d", tc.since, tc.until), nil)
		r.Header.Set("Authorization", "Bearer "+tc.token)
		w := httptest.NewRecorder()
		handler(w, r)
		if w.Code != tc.want {
			t.Fatalf("错误区间或令牌的响应为 %d，期望 %d", w.Code, tc.want)
		}
	}
	t.Setenv("GOTUN_HOP_TEST", "")
	h, err := entry.LinkHistory(t.Context(), "入口-uuid", time.Hour)
	if err != nil || h.RemoteError == "" || len(h.Trends) != 2 || len(h.Events) != 1 {
		t.Fatalf("上游不可用时应保留本地历史：%+v %v", h, err)
	}
}
