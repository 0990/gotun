package probehistory

import (
	"context"
	"slices"
	"time"
)

const (
	overviewWindow    = 10 * time.Minute
	overviewStep      = 10 * time.Second
	SkippedRouteError = "member 未运行或已禁用"
)

// OverviewWindow 保存列表探测图共用的时间范围，UntilMS 是区间的排他上界。
type OverviewWindow struct {
	SinceMS int64 `json:"since_ms"`
	UntilMS int64 `json:"until_ms"`
	StepMS  int64 `json:"step_ms"`
}

func RecentOverviewWindow(until time.Time) OverviewWindow {
	return OverviewWindow{
		SinceMS: until.Add(-overviewWindow).UnixMilli(),
		UntilMS: until.UnixMilli(),
		StepMS:  overviewStep.Milliseconds(),
	}
}

type Overview struct {
	OverviewWindow
	Tunnels map[string]*TunnelOverview `json:"tunnels"`
}

type TunnelOverview struct {
	Frame     []TimelineBucket `json:"frame,omitempty"`
	Route     []TimelineBucket `json:"route,omitempty"`
	Entrances []string         `json:"entrances,omitempty"`
}

// 旧历史会把停用成员记为合成失败，列表图只统计实际执行的探测。
const overviewFilter = `FROM probe_history WHERE probed_at >= ? AND probed_at < ? AND kind IN ('frame', 'route')
	AND NOT (kind = 'route' AND duration_ms = 0 AND error = ?)`

// RecentOverview 一次读取最近十分钟，分别汇总每条隧道的帧探测与完整链路探测。
func (s *Store) RecentOverview(ctx context.Context, until time.Time) (Overview, error) {
	result := Overview{
		OverviewWindow: RecentOverviewWindow(until),
		Tunnels:        make(map[string]*TunnelOverview),
	}
	query := `SELECT tunnel_uuid, kind, (probed_at - ?) / ? AS bucket, status, route_name, count(*) ` + overviewFilter + `
		GROUP BY tunnel_uuid, kind, bucket, status, route_name
		ORDER BY tunnel_uuid, kind, bucket, status`
	rows, err := s.db.QueryContext(ctx, query, result.SinceMS, result.StepMS, result.SinceMS, result.UntilMS, SkippedRouteError)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var uuid, kind, entrance string
		var bucket TimelineBucket
		if err := rows.Scan(&uuid, &kind, &bucket.Index, &bucket.Status, &entrance, &bucket.Count); err != nil {
			return result, err
		}
		entry := result.Tunnels[uuid]
		if entry == nil {
			entry = &TunnelOverview{}
			result.Tunnels[uuid] = entry
		}
		buckets := &entry.Frame
		if kind == "route" {
			buckets = &entry.Route
			if entrance != "" && !slices.Contains(entry.Entrances, entrance) {
				entry.Entrances = append(entry.Entrances, entrance)
			}
		}
		if n := len(*buckets); n > 0 {
			last := &(*buckets)[n-1]
			if last.Index == bucket.Index && last.Status == bucket.Status {
				last.Count += bucket.Count
				continue
			}
		}
		*buckets = append(*buckets, bucket)
	}
	return result, rows.Err()
}

// OverviewSample 保留探测时刻，用于将切换前后的同格样本分给当时的首选隧道。
type OverviewSample struct {
	TunnelUUID string
	RouteUUID  string
	Kind       string
	AtMS       int64
	Status     string
}

// VisitOverviewSamples 批量读取窗口内的实际探测，只传递入口聚合需要的字段。
func (s *Store) VisitOverviewSamples(ctx context.Context, window OverviewWindow, visit func(OverviewSample)) error {
	query := `SELECT tunnel_uuid, route_uuid, kind, probed_at, status ` + overviewFilter
	rows, err := s.db.QueryContext(ctx, query, window.SinceMS, window.UntilMS, SkippedRouteError)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var sample OverviewSample
		if err := rows.Scan(&sample.TunnelUUID, &sample.RouteUUID, &sample.Kind, &sample.AtMS, &sample.Status); err != nil {
			return err
		}
		visit(sample)
	}
	return rows.Err()
}
