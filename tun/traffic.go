package tun

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

const (
	trafficSampleInterval = 10 * time.Second
	trafficWindow         = 5 * time.Minute
	trafficSampleLimit    = int(trafficWindow / trafficSampleInterval)
)

type TrafficSample struct {
	AtMS        int64   `json:"at_ms"`
	UploadBPS   float64 `json:"upload_bps"`
	DownloadBPS float64 `json:"download_bps"`
}

type TrafficOverview struct {
	SinceMS int64                      `json:"since_ms"`
	UntilMS int64                      `json:"until_ms"`
	Tunnels map[string][]TrafficSample `json:"tunnels"`
}

// 每个服务实例独立计数，编辑或重新启用时从新实例开始采样。
type trafficHistory struct {
	upload, download atomic.Uint64

	mu                       sync.Mutex
	lastAt                   time.Time
	lastUpload, lastDownload uint64
	samples                  []TrafficSample
}

func (h *trafficHistory) start(at time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.lastAt = at
	h.lastUpload, h.lastDownload = h.upload.Load(), h.download.Load()
}

func (h *trafficHistory) sample(at time.Time) (TrafficSample, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lastAt.IsZero() || !at.After(h.lastAt) {
		return TrafficSample{}, false
	}
	upload, download := h.upload.Load(), h.download.Load()
	bitsPerBytePerSecond := 8 / at.Sub(h.lastAt).Seconds()
	if len(h.samples) == trafficSampleLimit {
		copy(h.samples, h.samples[1:])
		h.samples = h.samples[:trafficSampleLimit-1]
	}
	s := TrafficSample{
		AtMS:        at.UnixMilli(),
		UploadBPS:   float64(upload-h.lastUpload) * bitsPerBytePerSecond,
		DownloadBPS: float64(download-h.lastDownload) * bitsPerBytePerSecond,
	}
	h.samples = append(h.samples, s)
	h.lastAt, h.lastUpload, h.lastDownload = at, upload, download
	return s, true
}

func (h *trafficHistory) recent(sinceMS, untilMS int64) []TrafficSample {
	h.mu.Lock()
	defer h.mu.Unlock()
	var recent []TrafficSample
	for _, sample := range h.samples {
		if sample.AtMS >= sinceMS && sample.AtMS <= untilMS {
			recent = append(recent, sample)
		}
	}
	return recent
}

func (h *trafficHistory) traffic() *trafficHistory { return h }

type trafficSource interface {
	traffic() *trafficHistory
}

// 在解密、解帧后的出口业务流上记录双向数据，各传输协议共用此处。
type trafficStream struct {
	stream
	history *trafficHistory
}

func (s *trafficStream) Write(p []byte) (int, error) {
	n, err := s.stream.Write(p)
	if n > 0 {
		s.history.upload.Add(uint64(n))
	}
	return n, err
}

func (s *trafficStream) Read(p []byte) (int, error) {
	n, err := s.stream.Read(p)
	if n > 0 {
		s.history.download.Add(uint64(n))
	}
	return n, err
}

// RunTrafficSampler 定期采样，与管理页面是否打开无关。
func (m *Manager) RunTrafficSampler(ctx context.Context) {
	ticker := time.NewTicker(trafficSampleInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.sampleTraffic()
		}
	}
}

func (m *Manager) sampleTraffic() {
	at := time.Now()
	samples := make(map[string]TrafficSample)

	m.lock.RLock()
	for _, svc := range m.services {
		if source, ok := svc.(trafficSource); ok {
			if s, ok := source.traffic().sample(at); ok {
				samples[svc.Cfg().UUID] = s
			}
		}
	}
	m.lock.RUnlock()

	if len(samples) > 0 {
		m.emitEvent(ManagerEvent{
			Kind: ManagerEventTrafficSampled,
			TrafficDelta: &TrafficDelta{
				SinceMS: at.Add(-trafficWindow).UnixMilli(),
				UntilMS: at.UnixMilli(),
				Samples: samples,
			},
		})
	}
}

func (m *Manager) RecentTrafficOverview(now time.Time) TrafficOverview {
	overview := TrafficOverview{
		SinceMS: now.Add(-trafficWindow).UnixMilli(),
		UntilMS: now.UnixMilli(),
		Tunnels: make(map[string][]TrafficSample),
	}
	for _, svc := range m.AllService() {
		if source, ok := svc.(trafficSource); ok {
			if samples := source.traffic().recent(overview.SinceMS, overview.UntilMS); len(samples) > 0 {
				overview.Tunnels[svc.Cfg().UUID] = samples
			}
		}
	}
	return overview
}
