package probehistory

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestRecentOverviewSeparatesProbeKinds(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "probe-history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	end := time.Now().Truncate(time.Second)
	start := end.Add(-10 * time.Minute)
	for _, r := range []Record{
		{TunnelUUID: "one", Time: start.Add(-time.Millisecond), Kind: "frame", Status: "failed"},
		{TunnelUUID: "one", Time: start, Kind: "frame", Status: "normal"},
		{TunnelUUID: "one", Time: start.Add(time.Second), Kind: "frame", Status: "failed"},
		{TunnelUUID: "one", Time: start.Add(9*time.Second + 999*time.Millisecond), Kind: "route", RouteName: "入口甲", Status: "slow"},
		{TunnelUUID: "one", Time: start.Add(9*time.Second + 999*time.Millisecond), Kind: "route", RouteName: "入口乙", Status: "slow"},
		{TunnelUUID: "one", Time: start.Add(10 * time.Second), Kind: "route", RouteName: "入口甲", Status: "common_failure"},
		{TunnelUUID: "one", Time: end.Add(-time.Millisecond), Kind: "frame", Status: "normal"},
		{TunnelUUID: "one", Time: end, Kind: "frame", Status: "failed"},
		{TunnelUUID: "two", Time: start, Kind: "route", RouteName: "入口乙", Status: "failed"},
		{TunnelUUID: "skipped", Time: start, Kind: "route", Status: "failed", Error: SkippedRouteError},
	} {
		if err := store.Record(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	overview, err := store.RecentOverview(ctx, end)
	if err != nil {
		t.Fatal(err)
	}
	if overview.SinceMS != start.UnixMilli() || overview.UntilMS != end.UnixMilli() || overview.StepMS != 10000 {
		t.Fatalf("时间范围错误：%+v", overview)
	}
	one, two := overview.Tunnels["one"], overview.Tunnels["two"]
	if one == nil || two == nil || overview.Tunnels["skipped"] != nil {
		t.Fatalf("隧道分组包含未执行的探测或缺少记录：%+v", overview.Tunnels)
	}
	if want := []TimelineBucket{{0, "failed", 1}, {0, "normal", 1}, {59, "normal", 1}}; !reflect.DeepEqual(one.Frame, want) {
		t.Fatalf("帧探测范围或计数错误：%+v", one.Frame)
	}
	if want := []TimelineBucket{{0, "slow", 2}, {1, "common_failure", 1}}; !reflect.DeepEqual(one.Route, want) {
		t.Fatalf("完整链路范围或计数错误：%+v", one.Route)
	}
	if len(one.Entrances) != 2 || len(two.Frame) != 0 || len(two.Route) != 1 || two.Route[0].Status != "failed" {
		t.Fatalf("入口或探测类型混入其他隧道：%+v %+v", one, two)
	}
}
