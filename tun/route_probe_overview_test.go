package tun

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/0990/gotun/pkg/linkprobe"
	"github.com/0990/gotun/pkg/probehistory"
)

func TestRouteProbeOverviewProjectsSamplesBySwitchTime(t *testing.T) {
	ctx := context.Background()
	store, err := probehistory.Open(filepath.Join(t.TempDir(), "probe-history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	window := probehistory.RecentOverviewWindow(time.Now().Truncate(time.Second))
	start := time.UnixMilli(window.SinceMS)
	add := func(at int, uuid, route, status, failure string) {
		t.Helper()
		kind := "frame"
		if route != "" {
			kind = "route"
		}
		if err := store.Record(probehistory.Record{
			TunnelUUID: uuid, RouteUUID: route, Kind: kind, Status: status, Error: failure,
			Time: start.Add(time.Duration(at) * time.Millisecond),
		}); err != nil {
			t.Fatal(err)
		}
	}
	add(-1, "b-id", "", "failed", "")
	add(1000, "a-id", "", "failed", "")
	add(21000, "a-id", "", "normal", "")
	add(31049, "a-id", "", "failed", "")
	add(31049, "b-id", "", "failed", "")
	add(31050, "a-id", "", "normal", "")
	add(31050, "b-id", "", "normal", "")
	add(35000, "b-id", "", "failed", "")
	add(600000, "b-id", "", "failed", "")
	add(31049, "a-id", "entry-a", "slow", "")
	add(31049, "b-id", "entry-a", "failed", "")
	add(31050, "b-id", "entry-a", "normal", "")
	add(31051, "b-id", "entry-a", "failed", probehistory.SkippedRouteError)
	add(32000, "b-id", "entry-b", "failed", "")
	add(32000, "b-id", "legacy", "failed", "")
	link := func(ms int, uuid, series string, step int, stats linkprobe.Stats) {
		t.Helper()
		if err := store.RecordLink(uuid, series, step, start.Add(time.Duration(ms)*time.Millisecond), stats); err != nil {
			t.Fatal(err)
		}
	}
	normal := linkprobe.Stats{Count: 3}
	link(1000, "a-id", "echo", 10, normal)
	link(21000, "a-id", "echo", 10, linkprobe.Stats{Count: 20, Failed: 1, Slow: 2})
	link(21000, "a-id", "hop", 10, normal)
	link(21000, "a-id", "echo", 60, normal)
	link(31049, "a-id", "echo", 10, normal)
	link(31050, "a-id", "echo", 10, normal)
	link(31050, "b-id", "echo", 10, linkprobe.Stats{Count: 2, Slow: 1})
	link(35000, "b-id", "echo", 10, normal)
	link(600000, "b-id", "echo", 10, normal)
	if err := store.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	stable := []RouteSwitchEvent{{Time: start.Add(-time.Minute), To: "b"}}
	result, err := buildRouteProbeOverview(ctx, store, window, []routeProbeSnapshot{
		{
			cfg: RouteConfig{UUID: "entry-a", Mode: RouteModeInput, ProbeMode: RouteProbeFullPath},
			switches: []RouteSwitchEvent{
				{Time: start.Add(35 * time.Second), From: "b", Reason: "没有运行线路"},
				{Time: start.Add(31050 * time.Millisecond), From: "a", To: "b", Reason: "故障转移"},
				{Time: start.Add(20 * time.Second), To: "a"},
			},
		},
		{cfg: RouteConfig{UUID: "entry-b", Mode: RouteModeInput, ProbeMode: RouteProbeFullPath}, current: "b", switches: stable},
		{cfg: RouteConfig{UUID: "legacy", Mode: RouteModeInput, ProbeMode: RouteProbeLegacyFrame}, current: "b", switches: stable},
		{cfg: RouteConfig{UUID: "unknown", Mode: RouteModeInput, ProbeMode: RouteProbeFullPath}, current: "a"},
	}, map[string]string{"a": "a-id", "b": "b-id"})
	if err != nil {
		t.Fatal(err)
	}
	first, second, legacy, unknown := result.Entries["entry-a"], result.Entries["entry-b"], result.Entries["legacy"], result.Entries["unknown"]
	wantSegments := []RouteProbeSegment{
		{window.SinceMS + 20000, window.SinceMS + 31050, "a"},
		{window.SinceMS + 31050, window.SinceMS + 35000, "b"},
		{window.SinceMS + 35000, window.UntilMS, ""},
	}
	if !reflect.DeepEqual(first.Segments, wantSegments) || len(first.Switches) != 3 || first.Switches[1].AtMS != window.SinceMS+31050 || first.Switches[1].Reason != "故障转移" {
		t.Fatalf("首选时间段或切换事件错误：%+v", first)
	}
	wantEcho := []probehistory.TimelineBucket{
		{Index: 2, Status: "failed", Count: 1},
		{Index: 2, Status: "normal", Count: 17},
		{Index: 2, Status: "slow", Count: 2},
		{Index: 3, Status: "normal", Count: 4},
		{Index: 3, Status: "slow", Count: 1},
	}
	if !reflect.DeepEqual(first.Echo, wantEcho) || !reflect.DeepEqual(second.Echo, legacy.Echo) || len(legacy.Echo) != 2 {
		t.Fatalf("Echo 应按首选时间段汇总，兼容旧版入口：%+v %+v %+v", first.Echo, second.Echo, legacy.Echo)
	}
	wantFrame := []probehistory.TimelineBucket{
		{Index: 2, Status: "normal", Count: 1},
		{Index: 3, Status: "failed", Count: 1},
		{Index: 3, Status: "normal", Count: 1},
	}
	wantRoute := []probehistory.TimelineBucket{
		{Index: 3, Status: "normal", Count: 1},
		{Index: 3, Status: "slow", Count: 1},
	}
	if !reflect.DeepEqual(first.Frame, wantFrame) || !reflect.DeepEqual(first.Route, wantRoute) {
		t.Fatalf("跨切换时刻的探测归属错误：%+v", first)
	}
	if !reflect.DeepEqual(second.Segments, []RouteProbeSegment{{window.SinceMS, window.UntilMS, "b"}}) || len(second.Switches) != 0 {
		t.Fatalf("窗口开始前的首选应覆盖窗口且不显示旧事件：%+v", second)
	}
	if !reflect.DeepEqual(second.Route, []probehistory.TimelineBucket{{Index: 3, Status: "failed", Count: 1}}) || len(legacy.Route) != 0 || !reflect.DeepEqual(legacy.Frame, second.Frame) {
		t.Fatalf("完整链路应按入口隔离，旧版入口不展示完整链路探测：%+v %+v", second, legacy)
	}
	if len(unknown.Segments) != 0 || len(unknown.Echo) != 0 || len(unknown.Frame) != 0 || len(unknown.Route) != 0 {
		t.Fatalf("历史未知时不能用当前首选补整段：%+v", unknown)
	}
}

func TestRecentRouteProbeOverviewOmitsDisabledPreference(t *testing.T) {
	m := NewManager(t.TempDir())
	if err := m.OpenProbeHistory(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.CloseProbeHistory() })
	member := aliveSvc("member")
	member.cfg.UUID = "member-id"
	m.services["member"] = member
	m.routes["disabled"] = &routeService{
		cfg:       RouteConfig{UUID: "disabled-id", Mode: RouteModeInput, Disabled: true},
		selector:  newRouteSelector(m, []string{"member"}),
		switchLog: &routeSwitchLog{events: []RouteSwitchEvent{{Time: time.Now().Add(-time.Minute), To: "member"}}},
	}

	overview, err := m.RecentRouteProbeOverview(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entry := overview.Entries["disabled-id"]
	if len(overview.Entries) != 1 || entry == nil || entry.Current != "" || len(entry.Segments) != 0 || len(entry.Switches) != 0 {
		t.Fatalf("停用入口不应展示首选：%+v %+v", overview, entry)
	}
}

func TestRouteProbeSegmentsDoNotBackfillTruncatedHistory(t *testing.T) {
	window := probehistory.RecentOverviewWindow(time.Now())
	at := window.SinceMS + 12345
	segments, switches := routeProbeSegments(window, []RouteSwitchEvent{
		{Time: time.UnixMilli(window.UntilMS), From: "b", To: "c"},
		{Time: time.UnixMilli(at), From: "a", To: "b"},
	})
	if !reflect.DeepEqual(segments, []RouteProbeSegment{{at, window.UntilMS, "b"}}) || len(switches) != 1 || switches[0].From != "a" || switches[0].To != "b" {
		t.Fatalf("首次保留事件之前应留空，结束边界的事件排除：%+v %+v", segments, switches)
	}
}
