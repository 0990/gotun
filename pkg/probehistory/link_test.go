package probehistory

import (
	"context"
	"github.com/0990/gotun/pkg/linkprobe"
	"path/filepath"
	"testing"
	"time"
)

func TestLinkHistoryIsolation(t *testing.T) {
	file := filepath.Join(t.TempDir(), "history.db")
	s, err := Open(file)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, step := range []int{10, 60, 0, -1} {
		if err := s.RecordLink("a", "echo", step, now.Add(-time.Minute), linkprobe.Stats{Count: 20, Failed: 1, P95: 100}); err != nil {
			t.Fatal(err)
		}
	}
	s.Record(Record{TunnelUUID: "a", Time: now, Kind: "route", RouteName: "test", Status: "slow", DurationMS: 999})
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, window := range []time.Duration{time.Hour, 30 * 24 * time.Hour} {
		v, err := s.LinkHistory(context.Background(), "a", now, window)
		if err != nil || len(v.Trends) != 2 || v.Trends[0].P95 != 100 || v.Trends[0].Count != 20 || v.Trends[1].Slow != 1 || len(v.Events) != 1 {
			t.Fatalf("历史 %+v %v", v, err)
		}
	}
	rows, err := s.LinkEvents(context.Background(), "a", -1, 0, now.UnixMilli())
	if err != nil || len(rows) != 1 {
		t.Fatalf("未持久化决策 %v %v", rows, err)
	}
	if err := s.prune(now.Add(8 * 24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow("select count(*) from link_history").Scan(&n); err != nil || n != 3 {
		t.Fatalf("应仅清除 10 秒聚合 %v %v", n, err)
	}
}
