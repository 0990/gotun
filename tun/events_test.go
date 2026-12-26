package tun

import (
	"testing"
	"time"
)

func TestManagerTrafficSampleEmitsDeltaEvent(t *testing.T) {
	mgr := NewManager(t.TempDir())
	ch, unsubscribe := mgr.SubscribeEvents()
	defer unsubscribe()

	cfg := Config{
		Name:   "event-traffic-1",
		UUID:   "uuid-event-traffic-1",
		Input:  "tcp@127.0.0.1:0",
		Output: "tcp@127.0.0.1:1",
	}
	srv := &Server{}
	srv.cfg = cfg
	srv.trafficHistory.start(time.Now().Add(-10 * time.Second))
	srv.trafficHistory.upload.Add(1000)
	srv.trafficHistory.download.Add(2000)

	mgr.lock.Lock()
	mgr.services[cfg.Name] = srv
	mgr.lock.Unlock()

	mgr.sampleTraffic()

	select {
	case ev := <-ch:
		if ev.Kind != ManagerEventTrafficSampled {
			t.Fatalf("event kind = %v, want ManagerEventTrafficSampled", ev.Kind)
		}
		if ev.TrafficDelta == nil {
			t.Fatal("TrafficDelta 不应为空")
		}
		sample, ok := ev.TrafficDelta.Samples[cfg.UUID]
		if !ok {
			t.Fatalf("未包含隧道 %s 的增量样本", cfg.UUID)
		}
		if sample.UploadBPS <= 0 || sample.DownloadBPS <= 0 {
			t.Fatalf("增量样本速率应为正数: %+v", sample)
		}
	case <-time.After(time.Second):
		t.Fatal("等待网速采样事件超时")
	}
}
