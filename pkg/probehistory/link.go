package probehistory

import (
	"context"
	"encoding/json"
	"time"
)

// Step 取 10/60 秒聚合，0 为卡顿事件，-1 为选路评估，-2 为实际 TCP 首选变化。
type LinkPoint struct {
	Series string          `json:"series"`
	At     int64           `json:"at"`
	Step   int             `json:"step"`
	Data   json.RawMessage `json:"data"`
}

func (s *Store) RecordLink(owner, series string, step int, at time.Time, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return s.Record(Record{TunnelUUID: owner, link: &LinkPoint{series, at.UnixMilli(), step, b}})
}

type Trend struct {
	Series string `json:"series"`
	At     int64  `json:"at"`
	Count  int    `json:"count"`
	Failed int    `json:"failed"`
	Slow   int    `json:"slow"`
	P95    int64  `json:"p95"`
}
type LinkHistory struct {
	Trends []Trend     `json:"trends"`
	Events []LinkPoint `json:"events"`
	Since  int64       `json:"since"`
	Until  int64       `json:"until"`
	Step   int64       `json:"step"`
}

// 显示宽时间范围时取各桶 P95 的最大值，避免平均分位数掩盖短时波动。
func (s *Store) LinkHistory(ctx context.Context, owner string, now time.Time, window time.Duration) (LinkHistory, error) {
	window = min(30*24*time.Hour, max(10*time.Minute, window))
	step := 10
	if window > 6*time.Hour {
		step = 60
	}
	width := max(int64(step)*1000, window.Milliseconds()/360)
	width = (width + int64(step)*1000 - 1) / (int64(step) * 1000) * int64(step) * 1000
	h := LinkHistory{Since: now.Add(-window).UnixMilli(), Until: now.UnixMilli(), Step: width}
	rows, err := s.db.QueryContext(ctx, `SELECT series,(at / ?) * ? AS bucket,
 sum(json_extract(payload,'$.count')),sum(json_extract(payload,'$.failed')),sum(json_extract(payload,'$.slow')),max(json_extract(payload,'$.p95'))
 FROM link_history WHERE owner=? AND step=? AND at BETWEEN ? AND ? GROUP BY series,bucket ORDER BY bucket`, width, width, owner, step, h.Since, h.Until)
	if err != nil {
		return h, err
	}
	defer rows.Close()
	for rows.Next() {
		var v Trend
		if err := rows.Scan(&v.Series, &v.At, &v.Count, &v.Failed, &v.Slow, &v.P95); err != nil {
			return h, err
		}
		h.Trends = append(h.Trends, v)
	}
	if err := rows.Err(); err != nil {
		return h, err
	}
	// HTTPS 沿用逐次业务历史，每格显示最慢请求，分入口展示。
	httpRows, err := s.db.QueryContext(ctx, `SELECT route_name,(probed_at / ?) * ? AS bucket,count(*),sum(status IN ('failed','common_failure')),sum(status='slow'),max(duration_ms) FROM probe_history WHERE tunnel_uuid=? AND kind='route' AND probed_at BETWEEN ? AND ? AND NOT (duration_ms=0 AND error=?) GROUP BY route_name,bucket ORDER BY bucket`, width, width, owner, max(h.Since, now.Add(-Retention).UnixMilli()), h.Until, SkippedRouteError)
	if err != nil {
		return h, err
	}
	defer httpRows.Close()
	for httpRows.Next() {
		var v Trend
		if err := httpRows.Scan(&v.Series, &v.At, &v.Count, &v.Failed, &v.Slow, &v.P95); err != nil {
			return h, err
		}
		v.Series = "https / " + v.Series
		h.Trends = append(h.Trends, v)
	}
	if err := httpRows.Err(); err != nil {
		return h, err
	}
	h.Events, err = s.LinkEvents(ctx, owner, 0, h.Since, h.Until)
	return h, err
}
func (s *Store) LinkEvents(ctx context.Context, owner string, step int, since, until int64) ([]LinkPoint, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT series,at,step,payload FROM link_history WHERE owner=? AND step=? AND at BETWEEN ? AND ? ORDER BY at DESC,id DESC LIMIT 100", owner, step, since, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LinkPoint
	for rows.Next() {
		var p LinkPoint
		var raw string
		if err := rows.Scan(&p.Series, &p.At, &p.Step, &raw); err != nil {
			return nil, err
		}
		p.Data = json.RawMessage(raw)
		out = append(out, p)
	}
	return out, rows.Err()
}
