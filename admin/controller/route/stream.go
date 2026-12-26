package route

import (
	"bytes"
	"context"
	"net/http"
	"sort"
	"time"

	"github.com/0990/gotun/admin/response"
	"github.com/0990/gotun/tun"
)

const (
	streamPageSize        = 20
	streamStateCheckEvery = 2 * time.Second
	streamProbeOffset     = 1200 * time.Millisecond
	streamFollowupDelay   = 350 * time.Millisecond
)

type routeListPayload struct {
	response.List
	TunnelOptions []string `json:"tunnel_options"`
}

type routeSnapshotPayload struct {
	Version       string                  `json:"version"`
	Routes        response.List           `json:"routes"`
	Probe         *tun.RouteProbeOverview `json:"probe"`
	ProbeError    bool                    `json:"probe_error"`
	TunnelOptions []string                `json:"tunnel_options"`
}

type routeProbePayload struct {
	Overview *tun.RouteProbeOverview `json:"overview"`
	Error    bool                    `json:"error"`
}

// Stream 提供智能路由入口页的 SSE 实时推送接口，多标签页共享后台快照生产协程。
func Stream(mgr *tun.Manager, version string) http.HandlerFunc {
	return newStreamHandler(mgr, version, streamStateCheckEvery, streamProbeOffset, response.DefaultSSEKeepalive)
}

func newStreamHandler(mgr *tun.Manager, version string, stateInterval, probeOffset, keepalive time.Duration) http.HandlerFunc {
	hub := response.NewSSEHub(func(ctx context.Context, h *response.SSEHub) {
		runRouteStreamProducer(ctx, mgr, version, h, stateInterval, probeOffset)
	})

	return func(w http.ResponseWriter, r *http.Request) {
		initFrame := func(ctx context.Context) ([]byte, error) {
			payload := buildRouteSnapshot(ctx, mgr, version)
			return response.EncodeSSE("snapshot", payload)
		}
		response.ServeSSE(w, r, hub, initFrame, keepalive)
	}
}

func tunnelOptionNames(mgr *tun.Manager) []string {
	services := mgr.AllService()
	names := make([]string, 0, len(services))
	for name := range services {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func buildRouteListData(mgr *tun.Manager, version string) response.List {
	records := listRecords(mgr)
	return response.List{
		List:    records,
		Version: version,
		Pagination: response.Pagination{
			CurrentPage: 1,
			PageSize:    streamPageSize,
			TotalNums:   len(records),
			TotalPages:  (len(records) + streamPageSize - 1) / streamPageSize,
		},
	}
}

func buildRouteListPayload(mgr *tun.Manager, version string) routeListPayload {
	return routeListPayload{
		List:          buildRouteListData(mgr, version),
		TunnelOptions: tunnelOptionNames(mgr),
	}
}

func buildRouteProbePayload(ctx context.Context, mgr *tun.Manager) routeProbePayload {
	overview, err := mgr.RecentRouteProbeOverview(ctx)
	if err != nil {
		return routeProbePayload{Overview: nil, Error: true}
	}
	return routeProbePayload{Overview: &overview, Error: false}
}

func buildRouteSnapshot(ctx context.Context, mgr *tun.Manager, version string) routeSnapshotPayload {
	probe := buildRouteProbePayload(ctx, mgr)
	return routeSnapshotPayload{
		Version:       version,
		Routes:        buildRouteListData(mgr, version),
		Probe:         probe.Overview,
		ProbeError:    probe.Error,
		TunnelOptions: tunnelOptionNames(mgr),
	}
}

func runRouteStreamProducer(ctx context.Context, mgr *tun.Manager, version string, hub *response.SSEHub, stateInterval, probeOffset time.Duration) {
	events, unsubscribe := mgr.SubscribeEvents()
	defer unsubscribe()

	lastRoutes, _ := response.EncodeSSE("routes", buildRouteListPayload(mgr, version))
	lastProbe, _ := response.EncodeSSE("probe", buildRouteProbePayload(ctx, mgr))

	broadcastRoutesIfChanged := func() {
		frame, err := response.EncodeSSE("routes", buildRouteListPayload(mgr, version))
		if err != nil || bytes.Equal(frame, lastRoutes) {
			return
		}
		lastRoutes = frame
		hub.BroadcastFrame(frame)
	}

	broadcastProbeIfChanged := func() {
		frame, err := response.EncodeSSE("probe", buildRouteProbePayload(ctx, mgr))
		if err != nil || bytes.Equal(frame, lastProbe) {
			return
		}
		lastProbe = frame
		hub.BroadcastFrame(frame)
	}

	if stateInterval <= 0 {
		stateInterval = streamStateCheckEvery
	}
	stateTicker := time.NewTicker(stateInterval)
	defer stateTicker.Stop()

	probeTimer := time.NewTimer(response.NextBucketDelay(time.Now(), probeOffset))
	defer probeTimer.Stop()

	var followupTimer *time.Timer
	var followupCh <-chan time.Time
	scheduleFollowup := func() {
		if followupTimer != nil {
			followupTimer.Stop()
		}
		followupTimer = time.NewTimer(streamFollowupDelay)
		followupCh = followupTimer.C
	}
	defer func() {
		if followupTimer != nil {
			followupTimer.Stop()
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-events:
			if ev.Kind&(tun.ManagerEventRouteChanged|tun.ManagerEventTunnelChanged) != 0 {
				broadcastRoutesIfChanged()
				broadcastProbeIfChanged()
				scheduleFollowup()
			}
		case <-followupCh:
			followupCh = nil
			broadcastRoutesIfChanged()
			broadcastProbeIfChanged()
		case <-stateTicker.C:
			broadcastRoutesIfChanged()
		case <-probeTimer.C:
			broadcastProbeIfChanged()
			broadcastRoutesIfChanged()
			probeTimer.Reset(response.NextBucketDelay(time.Now(), probeOffset))
		}
	}
}
