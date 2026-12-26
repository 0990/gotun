package tunnel

import (
	"bytes"
	"context"
	"net/http"
	"time"

	"github.com/0990/gotun/admin/response"
	"github.com/0990/gotun/pkg/probehistory"
	"github.com/0990/gotun/tun"
)

const (
	streamPageSize        = 20
	streamStateCheckEvery = 2 * time.Second
	streamProbeOffset     = 1200 * time.Millisecond
	streamFollowupDelay   = 350 * time.Millisecond
)

type tunnelSnapshotPayload struct {
	Version    string                 `json:"version"`
	Tunnels    response.List          `json:"tunnels"`
	Probe      *probehistory.Overview `json:"probe"`
	ProbeError bool                   `json:"probe_error"`
	Traffic    tun.TrafficOverview    `json:"traffic"`
}

type tunnelProbePayload struct {
	Overview *probehistory.Overview `json:"overview"`
	Error    bool                   `json:"error"`
}

// Stream 提供隧道管理页的 SSE 实时推送接口，多标签页共享后台快照生产协程。
func Stream(mgr *tun.Manager, version string) http.HandlerFunc {
	return newStreamHandler(mgr, version, streamStateCheckEvery, streamProbeOffset, response.DefaultSSEKeepalive)
}

func newStreamHandler(mgr *tun.Manager, version string, stateInterval, probeOffset, keepalive time.Duration) http.HandlerFunc {
	hub := response.NewSSEHub(func(ctx context.Context, h *response.SSEHub) {
		runTunnelStreamProducer(ctx, mgr, version, h, stateInterval, probeOffset)
	})

	return func(w http.ResponseWriter, r *http.Request) {
		initFrame := func(ctx context.Context) ([]byte, error) {
			payload := buildTunnelSnapshot(ctx, mgr, version)
			return response.EncodeSSE("snapshot", payload)
		}
		response.ServeSSE(w, r, hub, initFrame, keepalive)
	}
}

func buildTunnelListPayload(mgr *tun.Manager, version string) response.List {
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

func buildTunnelProbePayload(ctx context.Context, mgr *tun.Manager) tunnelProbePayload {
	overview, err := mgr.RecentProbeOverview(ctx)
	if err != nil {
		return tunnelProbePayload{Overview: nil, Error: true}
	}
	return tunnelProbePayload{Overview: &overview, Error: false}
}

func buildTunnelSnapshot(ctx context.Context, mgr *tun.Manager, version string) tunnelSnapshotPayload {
	probe := buildTunnelProbePayload(ctx, mgr)
	return tunnelSnapshotPayload{
		Version:    version,
		Tunnels:    buildTunnelListPayload(mgr, version),
		Probe:      probe.Overview,
		ProbeError: probe.Error,
		Traffic:    mgr.RecentTrafficOverview(time.Now()),
	}
}

func runTunnelStreamProducer(ctx context.Context, mgr *tun.Manager, version string, hub *response.SSEHub, stateInterval, probeOffset time.Duration) {
	events, unsubscribe := mgr.SubscribeEvents()
	defer unsubscribe()

	// 以当前状态初始化指纹基线，避免建连后立即重复推送相同内容。
	lastTunnels, _ := response.EncodeSSE("tunnels", buildTunnelListPayload(mgr, version))
	lastProbe, _ := response.EncodeSSE("probe", buildTunnelProbePayload(ctx, mgr))

	broadcastTunnelsIfChanged := func() {
		frame, err := response.EncodeSSE("tunnels", buildTunnelListPayload(mgr, version))
		if err != nil || bytes.Equal(frame, lastTunnels) {
			return
		}
		lastTunnels = frame
		hub.BroadcastFrame(frame)
	}

	broadcastProbeIfChanged := func() {
		frame, err := response.EncodeSSE("probe", buildTunnelProbePayload(ctx, mgr))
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
			if ev.Kind&tun.ManagerEventTrafficSampled != 0 && ev.TrafficDelta != nil {
				_ = hub.Broadcast("traffic_append", ev.TrafficDelta)
			}
			if ev.Kind&tun.ManagerEventTunnelChanged != 0 {
				broadcastTunnelsIfChanged()
				broadcastProbeIfChanged()
				scheduleFollowup()
			}
		case <-followupCh:
			followupCh = nil
			// 覆盖服务异步启动后的状态跃迁。
			broadcastTunnelsIfChanged()
			broadcastProbeIfChanged()
		case <-stateTicker.C:
			// 纯内存读取，覆盖后台运行状态、质量汇总与带宽测速变化，无变化不推送。
			broadcastTunnelsIfChanged()
		case <-probeTimer.C:
			broadcastProbeIfChanged()
			broadcastTunnelsIfChanged()
			probeTimer.Reset(response.NextBucketDelay(time.Now(), probeOffset))
		}
	}
}
