package tun

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/0990/gotun/pkg/probehistory"
)

type RouteProbeOverview struct {
	probehistory.OverviewWindow
	Entries map[string]*RouteProbeOverviewEntry `json:"entries"`
}

type RouteProbeOverviewEntry struct {
	Current  string                        `json:"current"`
	Segments []RouteProbeSegment           `json:"segments"`
	Switches []RouteProbeSwitch            `json:"switches"`
	Echo     []probehistory.TimelineBucket `json:"echo"`
	Frame    []probehistory.TimelineBucket `json:"frame"`
	Route    []probehistory.TimelineBucket `json:"route"`
}

type RouteProbeSegment struct {
	SinceMS int64  `json:"since_ms"`
	UntilMS int64  `json:"until_ms"`
	Member  string `json:"member"`
}

type RouteProbeSwitch struct {
	AtMS   int64  `json:"at_ms"`
	From   string `json:"from"`
	To     string `json:"to"`
	Reason string `json:"reason"`
}

type routeProbeSource struct {
	TunnelUUID string
	Kind       string
	RouteUUID  string // 只有完整链路探测关联入口。
}

type routeProbeBucket struct {
	index  int
	status string
}

type routeProbeInterval struct {
	span   RouteProbeSegment
	counts map[routeProbeBucket]int
}

type routeProbeSnapshot struct {
	cfg      RouteConfig
	current  string
	switches []RouteSwitchEvent
}

// RecentRouteProbeOverview 使用已有探测和切换记录还原入口每个时段的探测质量。
func (m *Manager) RecentRouteProbeOverview(ctx context.Context) (RouteProbeOverview, error) {
	if m.history == nil {
		return RouteProbeOverview{}, errors.New("探测历史尚未启用")
	}
	routes := m.AllRoute()
	snapshots := make([]routeProbeSnapshot, 0, len(routes))
	for _, route := range routes {
		snapshot := routeProbeSnapshot{cfg: route.RouteCfg()}
		if !snapshot.cfg.Disabled && route.Status() == "running" {
			snapshot.current = route.PreferredMember()
			snapshot.switches = route.SwitchEvents()
			// 完整链路的首选与事件由同一个选路器更新，采用最新事件避免读到切换前的首选。
			if snapshot.cfg.usesFullPathProbe() && len(snapshot.switches) > 0 {
				snapshot.current = snapshot.switches[0].To
			}
		}
		snapshots = append(snapshots, snapshot)
	}

	m.lock.RLock()
	memberUUIDs := make(map[string]string, len(m.services))
	for name, svc := range m.services {
		memberUUIDs[name] = svc.Cfg().UUID
	}
	m.lock.RUnlock()

	return buildRouteProbeOverview(ctx, m.history, probehistory.RecentOverviewWindow(time.Now()), snapshots, memberUUIDs)
}

func buildRouteProbeOverview(ctx context.Context, store *probehistory.Store, window probehistory.OverviewWindow, routes []routeProbeSnapshot, memberUUIDs map[string]string) (RouteProbeOverview, error) {
	result := RouteProbeOverview{OverviewWindow: window, Entries: make(map[string]*RouteProbeOverviewEntry, len(routes))}
	intervals := make(map[routeProbeSource][]routeProbeInterval)
	type entryCounts struct {
		echo, frame, route map[routeProbeBucket]int
	}
	countsByEntry := make(map[string]entryCounts, len(routes))
	for _, snapshot := range routes {
		segments, switches := routeProbeSegments(window, snapshot.switches)
		result.Entries[snapshot.cfg.UUID] = &RouteProbeOverviewEntry{
			Current: snapshot.current, Segments: segments, Switches: switches,
			Echo: []probehistory.TimelineBucket{}, Frame: []probehistory.TimelineBucket{}, Route: []probehistory.TimelineBucket{},
		}
		counts := entryCounts{
			echo: make(map[routeProbeBucket]int), frame: make(map[routeProbeBucket]int), route: make(map[routeProbeBucket]int),
		}
		countsByEntry[snapshot.cfg.UUID] = counts
		for _, span := range segments {
			uuid := memberUUIDs[span.Member]
			if uuid == "" {
				continue
			}
			echo := routeProbeSource{TunnelUUID: uuid, Kind: "echo"}
			intervals[echo] = append(intervals[echo], routeProbeInterval{span, counts.echo})
			frame := routeProbeSource{TunnelUUID: uuid, Kind: "frame"}
			intervals[frame] = append(intervals[frame], routeProbeInterval{span, counts.frame})
			if snapshot.cfg.usesFullPathProbe() {
				route := routeProbeSource{TunnelUUID: uuid, Kind: "route", RouteUUID: snapshot.cfg.UUID}
				intervals[route] = append(intervals[route], routeProbeInterval{span, counts.route})
			}
		}
	}
	if len(intervals) == 0 {
		return result, nil
	}
	if err := store.VisitOverviewSamples(ctx, window, func(sample probehistory.OverviewSample) {
		source := routeProbeSource{TunnelUUID: sample.TunnelUUID, Kind: sample.Kind}
		if sample.Kind == "route" {
			source.RouteUUID = sample.RouteUUID
		}
		bucket := routeProbeBucket{index: int((sample.AtMS - window.SinceMS) / window.StepMS), status: sample.Status}
		for _, interval := range intervals[source] {
			if sample.AtMS >= interval.span.SinceMS && sample.AtMS < interval.span.UntilMS {
				interval.counts[bucket] += sample.Count
			}
		}
	}); err != nil {
		return result, err
	}
	for uuid, entry := range result.Entries {
		counts := countsByEntry[uuid]
		entry.Echo = orderedRouteProbeBuckets(counts.echo)
		entry.Frame = orderedRouteProbeBuckets(counts.frame)
		entry.Route = orderedRouteProbeBuckets(counts.route)
	}
	return result, nil
}

func routeProbeSegments(window probehistory.OverviewWindow, events []RouteSwitchEvent) ([]RouteProbeSegment, []RouteProbeSwitch) {
	segments := make([]RouteProbeSegment, 0, len(events)+1)
	switches := make([]RouteProbeSwitch, 0, len(events))
	start, member, known := window.SinceMS, "", false
	// 记录最新在前。从最早可靠事件开始，启动前与环形缓冲截断的时段不推断首选。
	for i := len(events) - 1; i >= 0; i-- {
		event := events[i]
		at := event.Time.UnixMilli()
		if at >= window.UntilMS {
			continue
		}
		if known && at > start {
			segments = append(segments, RouteProbeSegment{start, at, member})
		}
		start, member, known = max(window.SinceMS, at), event.To, true
		if at >= window.SinceMS {
			switches = append(switches, RouteProbeSwitch{at, event.From, event.To, event.Reason})
		}
	}
	if known {
		segments = append(segments, RouteProbeSegment{start, window.UntilMS, member})
	}
	return segments, switches
}

func orderedRouteProbeBuckets(counts map[routeProbeBucket]int) []probehistory.TimelineBucket {
	buckets := make([]probehistory.TimelineBucket, 0, len(counts))
	for bucket, count := range counts {
		buckets = append(buckets, probehistory.TimelineBucket{Index: bucket.index, Status: bucket.status, Count: count})
	}
	slices.SortFunc(buckets, func(a, b probehistory.TimelineBucket) int {
		if a.Index != b.Index {
			return cmp.Compare(a.Index, b.Index)
		}
		return cmp.Compare(a.Status, b.Status)
	})
	return buckets
}
