package probehistory

import (
	"context"
	"errors"
	"time"
)

const timelineColumns = 360

// Timeline 按探测时间分桶，同一时间段内出现的各类结果分别计数。
type Timeline struct {
	SinceMS int64            `json:"since_ms"`
	UntilMS int64            `json:"until_ms"`
	StepMS  int64            `json:"step_ms"`
	Buckets []TimelineBucket `json:"buckets"`
}

type TimelineBucket struct {
	Index  int    `json:"index"`
	Status string `json:"status"`
	Count  int    `json:"count"`
}

func (s *Store) Timeline(ctx context.Context, f Filter) (Timeline, error) {
	result := Timeline{Buckets: []TimelineBucket{}}
	if f.TunnelUUID == "" {
		return result, errors.New("探测历史缺少隧道 UUID")
	}
	now := time.Now()
	f = f.retained(now)
	if f.Until.After(now) {
		f.Until = now
	}
	result.SinceMS, result.UntilMS = f.Since.UnixMilli(), f.Until.UnixMilli()
	span := result.UntilMS - result.SinceMS + 1
	if span <= 0 {
		return result, nil
	}
	result.StepMS = max(1000, (span+timelineColumns-1)/timelineColumns)
	where, args := f.historyConditions()
	query := `SELECT (probed_at - ?) / ? AS bucket, status, count(*) FROM probe_history` + where + ` GROUP BY bucket, status ORDER BY bucket, status`
	rows, err := s.db.QueryContext(ctx, query, append([]any{result.SinceMS, result.StepMS}, args...)...)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var bucket TimelineBucket
		if err := rows.Scan(&bucket.Index, &bucket.Status, &bucket.Count); err != nil {
			return result, err
		}
		result.Buckets = append(result.Buckets, bucket)
	}
	return result, rows.Err()
}
