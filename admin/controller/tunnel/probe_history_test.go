package tunnel

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/0990/gotun/pkg/probehistory"
	"github.com/0990/gotun/tun"
)

func TestProbeHistoryHandler(t *testing.T) {
	dir := t.TempDir()
	mgr := tun.NewManager(dir)
	if err := mgr.OpenProbeHistory(); err != nil {
		t.Fatal(err)
	}
	defer mgr.CloseProbeHistory()
	if err := mgr.AddService(tun.Config{UUID: "a", Name: "已停用隧道", Disabled: true}, false); err != nil {
		t.Fatal(err)
	}
	// 用第二个连接写入，模拟服务重启前已存在于磁盘的历史。
	w, err := probehistory.Open(filepath.Join(dir, "probe-history.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	for _, uuid := range []string{"a", "b"} {
		if err := w.Record(probehistory.Record{TunnelUUID: uuid, Time: time.Now().Add(-time.Minute), Kind: "route", Status: "failed", RouteName: "入口", Error: "超时"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		query string
		code  int
		count int
	}{
		{"uuid=a&kind=route&status=failed", 200, 1},
		{"uuid=a&kind=frame", 200, 0},
		{"uuid=a&status=normal", 200, 0},
		{"uuid=a&since=2000&until=1000", 400, 0},
		{"uuid=a&before=-1", 400, 0},
		{"uuid=a&since=abc", 400, 0},
		{"uuid=a&kind=unknown", 400, 0},
		{"uuid=a&status=unknown", 400, 0},
		{"uuid=unknown", 404, 0},
		{"", 400, 0},
	} {
		t.Run(tc.query, func(t *testing.T) {
			response := httptest.NewRecorder()
			ProbeHistory(mgr)(response, httptest.NewRequest("GET", "/api/tunnel/probe_history?"+tc.query, nil))
			var ret struct {
				Code int               `json:"code"`
				Data probehistory.Page `json:"data"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &ret); err != nil {
				t.Fatal(err)
			}
			if ret.Code != tc.code || len(ret.Data.Records) != tc.count {
				t.Fatalf("错误响应：%s", response.Body.String())
			}
			if tc.count > 0 && (!strings.Contains(response.Body.String(), "+08:00") || ret.Data.Records[0].TunnelUUID != "a") {
				t.Fatal("应返回北京时间且不能串隧道")
			}
		})
	}
}

func TestProbeHistoryTimelineForRouteMember(t *testing.T) {
	dir := t.TempDir()
	mgr := tun.NewManager(dir)
	if err := mgr.OpenProbeHistory(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.CloseProbeHistory() })
	for _, cfg := range []tun.Config{
		{UUID: "member-id", Name: "member", Input: "socks5x@127.0.0.1:1080", Disabled: true},
		{UUID: "legacy-id", Name: "legacy", Input: "tcp@127.0.0.1:1081", Disabled: true},
	} {
		if err := mgr.AddService(cfg, false); err != nil {
			t.Fatal(err)
		}
	}
	for _, cfg := range []tun.RouteConfig{
		{UUID: "route-a", Name: "入口甲", Listen: "127.0.0.1:1082", Members: []string{"member"}, Mode: tun.RouteModeInput, Disabled: true},
		{UUID: "route-b", Name: "入口乙", Listen: "127.0.0.1:1083", Members: []string{"member"}, Mode: tun.RouteModeInput, Disabled: true},
		{UUID: "route-old", Name: "旧入口", Listen: "127.0.0.1:1084", Members: []string{"legacy"}, Mode: tun.RouteModeInput, Disabled: true},
	} {
		if err := mgr.AddRoute(cfg, false); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			entry, _ := mgr.GetRoute(cfg.Name)
			_ = entry.Close()
		})
	}
	w, err := probehistory.Open(filepath.Join(dir, "probe-history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	start := time.Now().Add(-time.Hour).Truncate(time.Second)
	end := start.Add(10*time.Minute - time.Millisecond)
	record := func(uuid, route, kind, status string, at time.Time) {
		t.Helper()
		if err := w.Record(probehistory.Record{TunnelUUID: uuid, RouteUUID: route, Kind: kind, Status: status, Time: at}); err != nil {
			t.Fatal(err)
		}
	}
	record("member-id", "route-a", "route", "failed", start)
	record("member-id", "route-a", "route", "slow", start.Add(800*time.Millisecond))
	record("member-id", "route-a", "route", "failed", start.Add(-time.Millisecond))
	record("member-id", "route-a", "route", "failed", end.Add(time.Millisecond))
	record("member-id", "route-b", "route", "common_failure", start)
	record("member-id", "", "frame", "failed", start)
	record("legacy-id", "", "frame", "failed", start)
	for i := 0; i < 70; i++ {
		record("member-id", "route-a", "route", "normal", end)
	}
	if err := w.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	handler := ProbeHistory(mgr)
	request := func(query string, wantCode int, data any) {
		t.Helper()
		resp := httptest.NewRecorder()
		url := fmt.Sprintf("/api/tunnel/probe_history?since=%d&until=%d&%s", start.UnixMilli(), end.UnixMilli(), query)
		handler(resp, httptest.NewRequest("GET", url, nil))
		ret := struct {
			Code int `json:"code"`
			Data any `json:"data"`
		}{Data: data}
		if err := json.Unmarshal(resp.Body.Bytes(), &ret); err != nil || ret.Code != wantCode {
			t.Fatalf("意外响应：%s，错误：%v", resp.Body.String(), err)
		}
	}
	var timeline probehistory.Timeline
	request("view=timeline&route_uuid=route-a&member=member", 200, &timeline)
	if timeline.SinceMS != start.UnixMilli() || timeline.UntilMS != end.UnixMilli() || len(timeline.Buckets) != 3 {
		t.Fatalf("时间图应限制到指定时间和入口：%+v", timeline)
	}
	if early, slow, latest := timeline.Buckets[0], timeline.Buckets[1], timeline.Buckets[2]; early.Index != 0 || early.Status != "failed" || early.Count != 1 || slow.Index != 0 || slow.Status != "slow" || slow.Count != 1 || latest.Index >= 360 || latest.Status != "normal" || latest.Count != 70 {
		t.Fatalf("时间图应保留同桶内多种结果、早期失败及尾端: %+v", timeline.Buckets)
	}
	request("view=timeline&route_uuid=route-a&member=member&status=failed", 200, &timeline)
	if len(timeline.Buckets) != 1 || timeline.Buckets[0].Count != 1 {
		t.Fatalf("结果筛选无效：%+v", timeline)
	}
	request("view=timeline&route_uuid=route-old&member=legacy", 200, &timeline)
	if len(timeline.Buckets) != 1 || timeline.Buckets[0].Status != "failed" || timeline.Buckets[0].Count != 1 {
		t.Fatalf("旧入口应显示成员的帧探测：%+v", timeline)
	}
	var page probehistory.Page
	request("route_uuid=route-b&member=member", 200, &page)
	if len(page.Records) != 1 || page.Records[0].RouteUUID != "route-b" {
		t.Fatalf("明细应使用相同的入口范围：%+v", page)
	}
	request("view=timeline&route_uuid=route-a&member=legacy", 404, nil)

	// 列表只聚合最近五分钟，并补充仍在配置中的入口。
	record("member-id", "", "frame", "failed", time.Now().Add(-6*time.Minute))
	record("member-id", "route-a", "route", "failed", time.Now().Add(-time.Minute))
	record("deleted-id", "", "frame", "normal", time.Now().Add(-time.Minute))
	if err := w.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	resp := httptest.NewRecorder()
	ProbeOverview(mgr)(resp, httptest.NewRequest("GET", "/api/tunnel/probe_overview", nil))
	var overview struct {
		Code int                   `json:"code"`
		Data probehistory.Overview `json:"data"`
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &overview); err != nil || overview.Code != 200 {
		t.Fatalf("列表探测图查询失败：%s %v", resp.Body.String(), err)
	}
	if overview.Data.UntilMS-overview.Data.SinceMS != 300000 || overview.Data.StepMS != 10000 || overview.Data.UntilMS%10000 != 0 {
		t.Fatalf("隧道列表应显示最近 30 个完整的十秒时段：%+v", overview.Data.OverviewWindow)
	}
	entry := overview.Data.Tunnels["member-id"]
	if entry == nil || len(entry.Route) != 1 || entry.Route[0].Status != "failed" || len(entry.Frame) != 0 || len(entry.Entrances) != 2 {
		t.Fatalf("列表应显示近期探测和两个已配置入口：%+v", entry)
	}
	if len(overview.Data.Tunnels) != 1 {
		t.Fatalf("旧版单跳入口及已删除隧道不应出现在列表探测数据中：%+v", overview.Data.Tunnels)
	}
}
