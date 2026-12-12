package probehistory

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/0990/gotun/pkg/linkprobe"
)

const (
	overviewStep      = 10 * time.Second
	SkippedRouteError = "member 未运行或已禁用"
)

// OverviewWindow 保存列表探测图共用的时间范围，UntilMS 是区间的排他上界。
type OverviewWindow struct {
	SinceMS int64 `json:"since_ms"`
	UntilMS int64 `json:"until_ms"`
	StepMS  int64 `json:"step_ms"`
}

// RecentOverviewWindow 保留路由入口的十分钟首选与切换记录。
func RecentOverviewWindow(until time.Time) OverviewWindow {
	return overviewWindow(until.Truncate(overviewStep), 10*time.Minute)
}

func overviewWindow(until time.Time, duration time.Duration) OverviewWindow {
	return OverviewWindow{
		SinceMS: until.Add(-duration).UnixMilli(),
		UntilMS: until.UnixMilli(),
		StepMS:  overviewStep.Milliseconds(),
	}
}

type Overview struct {
	OverviewWindow
	Tunnels map[string]*TunnelOverview `json:"tunnels"`
}

type TunnelOverview struct {
	Echo      []TimelineBucket `json:"echo,omitempty"`
	UDPHop    []TimelineBucket `json:"udp_hop,omitempty"`
	DNS       []TimelineBucket `json:"dns,omitempty"`
	EchoStats *linkprobe.Stats `json:"echo_stats,omitempty"`
	Frame     []TimelineBucket `json:"frame,omitempty"`
	Route     []TimelineBucket `json:"route,omitempty"`
	Entrances []string         `json:"entrances,omitempty"`
	// 按探测类型和时间格记录成功样本的 P95，区分不足 1 ms 和没有成功样本。
	P95 map[string]map[int]int64 `json:"p95,omitempty"`
}

func (t *TunnelOverview) setP95(kind string, index int, ms int64) {
	if t.P95 == nil {
		t.P95 = make(map[string]map[int]int64)
	}
	if t.P95[kind] == nil {
		t.P95[kind] = make(map[int]int64)
	}
	t.P95[kind][index] = ms
}

// 旧历史会把停用成员记为合成失败，列表图只统计实际执行的探测。
const overviewFilter = `FROM probe_history WHERE probed_at >= ? AND probed_at < ? AND kind IN ('frame', 'route')
	AND NOT (kind = 'route' AND duration_ms = 0 AND error = ?)`

// RecentOverview 分别汇总逐次探测和十秒聚合，查询次数不随隧道数增加。
func (s *Store) RecentOverview(ctx context.Context, until time.Time) (Overview, error) {
	result := Overview{
		OverviewWindow: overviewWindow(until, linkprobe.StatsWindow),
		Tunnels:        make(map[string]*TunnelOverview),
	}
	query := `SELECT tunnel_uuid, kind, (probed_at - ?) / ? AS bucket, status, route_name, count(*),
		json_group_array(duration_ms) FILTER (WHERE kind='frame' AND status='normal') ` + overviewFilter + `
		GROUP BY tunnel_uuid, kind, bucket, status, route_name
		ORDER BY tunnel_uuid, kind, bucket, status`
	rows, err := s.db.QueryContext(ctx, query, result.SinceMS, result.StepMS, result.SinceMS, result.UntilMS, SkippedRouteError)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	var durations []int64
	for rows.Next() {
		var uuid, kind, entrance string
		var bucket TimelineBucket
		var samples []byte
		if err := rows.Scan(&uuid, &kind, &bucket.Index, &bucket.Status, &entrance, &bucket.Count, &samples); err != nil {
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
		} else if bucket.Status == "normal" {
			// 帧探测只有成功和失败，分位数与 linkprobe 一样按向上取整的位次计算。
			if err := json.Unmarshal(samples, &durations); err != nil {
				return result, err
			}
			slices.Sort(durations)
			entry.setP95(kind, bucket.Index, durations[(len(durations)*95+99)/100-1])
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
	if err := rows.Err(); err != nil {
		return result, err
	}
	return result, s.addLinkOverview(ctx, result)
}

// 同一时段可能因启停存在多个部分桶。帧探测已有逐次记录，不再叠加 hop 计数。
func (s *Store) addLinkOverview(ctx context.Context, result Overview) error {
	rows, err := s.db.QueryContext(ctx, `SELECT owner, series, (at - ?) / ? AS bucket,
		sum(json_extract(payload,'$.count')), sum(json_extract(payload,'$.failed')),
		sum(json_extract(payload,'$.slow')), max(json_extract(payload,'$.p95'))
		FROM link_history WHERE step=10 AND at>=? AND at<? AND series IN ('echo','hop','dns')
		GROUP BY owner,series,bucket ORDER BY owner,series,bucket`,
		result.SinceMS, result.StepMS, result.SinceMS, result.UntilMS)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var uuid, series string
		var index, total, failed, slow int
		var p95 *int64
		if err := rows.Scan(&uuid, &series, &index, &total, &failed, &slow, &p95); err != nil {
			return err
		}
		entry := result.Tunnels[uuid]
		if entry == nil {
			entry = &TunnelOverview{}
			result.Tunnels[uuid] = entry
		}
		dst := &entry.Echo
		switch series {
		case "hop":
			if len(entry.Frame) != 0 {
				continue
			}
			dst = &entry.UDPHop
			series = "udp_hop"
		case "dns":
			dst = &entry.DNS
		}
		if total > failed && p95 != nil {
			entry.setP95(series, index, *p95)
		}
		for _, item := range linkBuckets(index, total, failed, slow) {
			if item.Count > 0 {
				*dst = append(*dst, item)
			}
		}
	}
	return rows.Err()
}

func linkBuckets(index, total, failed, slow int) [3]TimelineBucket {
	return [3]TimelineBucket{
		{index, "failed", failed}, {index, "slow", slow}, {index, "normal", total - failed - slow},
	}
}

// OverviewSample 保留探测时刻，用于将切换前后的同格样本分给当时的首选隧道。
type OverviewSample struct {
	TunnelUUID string
	RouteUUID  string
	Kind       string
	AtMS       int64
	Status     string
	Count      int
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
		sample := OverviewSample{Count: 1}
		if err := rows.Scan(&sample.TunnelUUID, &sample.RouteUUID, &sample.Kind, &sample.AtMS, &sample.Status); err != nil {
			return err
		}
		visit(sample)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	// Echo 只保存十秒汇总。按每条记录的首个样本时间归属首选，保留启停产生的部分时段。
	echo, err := s.db.QueryContext(ctx, `SELECT owner, at, json_extract(payload,'$.count'),
		json_extract(payload,'$.failed'), json_extract(payload,'$.slow')
		FROM link_history WHERE step=10 AND series='echo' AND at>=? AND at<?`, window.SinceMS, window.UntilMS)
	if err != nil {
		return err
	}
	defer echo.Close()
	for echo.Next() {
		sample := OverviewSample{Kind: "echo"}
		var total, failed, slow int
		if err := echo.Scan(&sample.TunnelUUID, &sample.AtMS, &total, &failed, &slow); err != nil {
			return err
		}
		for _, item := range linkBuckets(0, total, failed, slow) {
			if item.Count > 0 {
				sample.Status, sample.Count = item.Status, item.Count
				visit(sample)
			}
		}
	}
	return echo.Err()
}
