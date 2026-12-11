package tun

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRelaySettingsPersistenceAndPolling(t *testing.T) {
	legacyToken := strings.Repeat("l", 24)
	peerToken := strings.Repeat("p", 24)
	localToken := strings.Repeat("k", 24)
	t.Setenv("GOTUN_HOP_TOKEN", legacyToken)
	t.Setenv("GOTUN_HOP_LEGACY", "https://legacy.example.com")

	peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/link/hop" || r.URL.Query().Get("name") != "中转" || r.Header.Get("Authorization") != "Bearer "+peerToken {
			t.Error("上游查询参数或令牌错误")
		}
		_ = json.NewEncoder(w).Encode(HopSample{At: time.Now().UnixMilli(), RTT: 30})
	}))
	t.Cleanup(peer.Close)

	dir := t.TempDir()
	m := NewManager(dir)
	if got := m.relayUpstream("LEGACY"); got.Token != legacyToken || got.Address == "" {
		t.Fatal("未读取旧版配置")
	}
	upstream := RelayUpstreamView{Alias: "RELAY", Address: peer.URL}
	if err := m.SaveRelay(RelayUpdate{LocalToken: &localToken, Upstreams: []RelayUpstreamUpdate{{RelayUpstreamView: upstream, Token: peerToken}}}); err != nil {
		t.Fatal(err)
	}
	l := linkMonitor{mgr: m, cfg: Config{Probe: LinkConfig{RemoteNode: "RELAY", RemoteTunnel: "中转"}}}
	if h, err := l.fetchHop(t.Context()); err != nil || h.RTT != 30 {
		t.Fatalf("保存后取样失败：%+v %v", h, err)
	}
	if err := m.SaveRelay(RelayUpdate{Upstreams: []RelayUpstreamUpdate{{RelayUpstreamView: RelayUpstreamView{Alias: "RELAY", Address: "https://new.example.com"}}}}); err == nil {
		t.Fatal("修改地址时应当重填令牌")
	}
	if err := m.SaveRelay(RelayUpdate{Upstreams: []RelayUpstreamUpdate{{RelayUpstreamView: upstream}}}); err != nil {
		t.Fatal(err)
	}
	restarted := NewManager(dir)
	if err := restarted.Run(); err != nil {
		t.Fatal(err)
	}
	if restarted.LocalRelayToken() != localToken || restarted.relayUpstream("RELAY").Token != peerToken || restarted.relayUpstream("LEGACY").Address != "" {
		t.Fatal("文件重载、凭据保留或旧配置接管失败")
	}
	if settings := restarted.RelaySettings(); !settings.LocalTokenSet || len(settings.Upstreams) != 1 || settings.Upstreams[0] != upstream {
		t.Fatalf("配置列表错误：%+v", settings)
	}
	if err := restarted.SaveRelay(RelayUpdate{LocalToken: new(""), Upstreams: []RelayUpstreamUpdate{}}); err != nil {
		t.Fatal(err)
	}
	if restarted.LocalRelayToken() != "" || restarted.relayUpstream("RELAY").Address != "" {
		t.Fatal("清除配置后不应再使用旧令牌或上游节点")
	}
}
