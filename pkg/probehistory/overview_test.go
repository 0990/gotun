package probehistory

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/0990/gotun/pkg/linkprobe"
)

func TestRecentOverviewLinkTracks(t *testing.T) {
	ctx := t.Context()
	store, err := Open(filepath.Join(t.TempDir(), "link.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	end := time.Now().Truncate(10 * time.Second)
	start := end.Add(-5 * time.Minute)
	add := func(id, kind string, step int, at time.Time, stats linkprobe.Stats) {
		t.Helper()
		if err := store.RecordLink(id, kind, step, at, stats); err != nil {
			t.Fatal(err)
		}
	}
	normal := linkprobe.Stats{Count: 3}
	add("udp", "echo", 10, start, linkprobe.Stats{Count: 10, Failed: 1, Slow: 2, P95: 243})
	add("udp", "echo", 10, start.Add(time.Second), normal)
	add("udp", "echo", 10, start.Add(-time.Millisecond), normal)
	add("udp", "echo", 10, end, normal)
	add("udp", "echo", 60, start, normal)
	add("udp", "echo", 0, start, normal)
	add("udp", "hop", 10, end.Add(-time.Second), linkprobe.Stats{Count: 3, P95: 75})
	add("udp", "dns", 10, start.Add(10*time.Second), linkprobe.Stats{Count: 1, Failed: 1})
	add("udp", "dns", 10, start.Add(20*time.Second), linkprobe.Stats{Count: 1, P95: 146})
	add("tcp", "echo", 10, start.Add(20*time.Second), normal)
	add("tcp", "hop", 10, start, normal)
	add("tcp", "first", 10, start, normal)
	if err := store.Record(Record{TunnelUUID: "tcp", Kind: "frame", Status: "normal", Time: start}); err != nil {
		t.Fatal(err)
	}
	if err := store.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	o, err := store.RecentOverview(ctx, end)
	if err != nil {
		t.Fatal(err)
	}
	udp, tcp := o.Tunnels["udp"], o.Tunnels["tcp"]
	if udp == nil || !reflect.DeepEqual(udp.Echo, []TimelineBucket{{0, "failed", 1}, {0, "slow", 2}, {0, "normal", 10}}) ||
		!reflect.DeepEqual(udp.UDPHop, []TimelineBucket{{29, "normal", 3}}) ||
		!reflect.DeepEqual(udp.DNS, []TimelineBucket{{1, "failed", 1}, {2, "normal", 1}}) || len(udp.Frame)+len(udp.Route) != 0 {
		t.Fatalf("UDP 探测分组或边界错误 %+v", udp)
	}
	if tcp == nil || !reflect.DeepEqual(tcp.Echo, []TimelineBucket{{2, "normal", 3}}) || len(tcp.UDPHop) != 0 || len(tcp.Frame) != 1 {
		t.Fatalf("TCP 单跳与 Echo 应独立且无重复 %+v", tcp)
	}
	if !reflect.DeepEqual(udp.P95, map[string]map[int]int64{"echo": {0: 243}, "udp_hop": {29: 75}, "dns": {2: 146}}) ||
		!reflect.DeepEqual(tcp.P95, map[string]map[int]int64{"echo": {2: 0}, "frame": {0: 0}}) {
		t.Fatalf("分时段 P95 应保留零延迟、跳过全失败格并取同格最大值：UDP %+v，TCP %+v", udp.P95, tcp.P95)
	}
}

func TestFrameOverviewP95(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "frame.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	end := time.Now().Truncate(10 * time.Second)
	for i := range 21 {
		r := Record{TunnelUUID: "tcp", Time: end.Add(-time.Second), Kind: "frame", Status: "normal", DurationMS: int64(21 - i)}
		if i == 0 {
			r.Status = "failed"
		}
		if err := store.Record(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	o, err := store.RecentOverview(t.Context(), end)
	if err != nil {
		t.Fatal(err)
	}
	if got := o.Tunnels["tcp"].P95["frame"][29]; got != 19 {
		t.Fatalf("20 个成功帧样本的 P95 应为 19 ms，实际为 %d ms", got)
	}
}

func TestRecentOverviewSeparatesProbeKinds(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "probe-history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	end := time.Now().Truncate(time.Second)
	start := end.Add(-5 * time.Minute)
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
	if want := []TimelineBucket{{0, "failed", 1}, {0, "normal", 1}, {29, "normal", 1}}; !reflect.DeepEqual(one.Frame, want) {
		t.Fatalf("帧探测范围或计数错误：%+v", one.Frame)
	}
	if want := []TimelineBucket{{0, "slow", 2}, {1, "common_failure", 1}}; !reflect.DeepEqual(one.Route, want) {
		t.Fatalf("完整链路范围或计数错误：%+v", one.Route)
	}
	if len(one.Entrances) != 2 || len(two.Frame) != 0 || len(two.Route) != 1 || two.Route[0].Status != "failed" {
		t.Fatalf("入口或探测类型混入其他隧道：%+v %+v", one, two)
	}
}
