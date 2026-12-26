package tun

import (
	"io"
	"net"
	"slices"
	"testing"
	"time"
)

func TestTrafficSampleDirectionAndRate(t *testing.T) {
	at := time.Unix(1000, 0)
	var history trafficHistory
	history.sample(at)
	if len(history.samples) != 0 {
		t.Fatal("服务开始前不应生成网速样本")
	}
	history.start(at)
	left, right := net.Pipe()
	if err := left.SetDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		left.Close()
		right.Close()
	})
	stream := &trafficStream{stream: &TCPConn{Conn: left}, history: &history}
	const uploadBytes, downloadBytes = 5, 15
	go func() {
		_, _ = io.ReadFull(right, make([]byte, uploadBytes))
		_, _ = right.Write(make([]byte, downloadBytes))
	}()
	if _, err := stream.Write(make([]byte, uploadBytes)); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Read(make([]byte, downloadBytes)); err != nil {
		t.Fatal(err)
	}
	// 按实际经过的时间计算，空闲区间仍应保留零速率样本。
	first := at.Add(5 * time.Second)
	history.sample(first)
	second := first.Add(trafficSampleInterval)
	history.sample(second)
	want := []TrafficSample{{AtMS: first.UnixMilli(), UploadBPS: 8, DownloadBPS: 24}, {AtMS: second.UnixMilli()}}
	got := history.recent(at.UnixMilli(), second.UnixMilli())
	if !slices.Equal(got, want) {
		t.Fatalf("网速样本 = %+v，预期 %+v", got, want)
	}
}

func TestTrafficOverviewWindow(t *testing.T) {
	mgr := NewManager(t.TempDir())
	const uuid = "traffic-tunnel-uuid"
	svc := &Server{outputService: outputService{serviceConfig: serviceConfig{cfg: Config{UUID: uuid}}}}
	mgr.services["traffic-tunnel"] = svc
	mgr.services["disabled"] = NewDisabledService(Config{UUID: "disabled-uuid"})
	start := time.Unix(1000, 0)
	svc.trafficHistory.start(start)
	for i := range trafficSampleLimit + 2 {
		svc.trafficHistory.sample(start.Add(time.Duration(i+1) * trafficSampleInterval))
	}
	last := start.Add(trafficWindow + 2*trafficSampleInterval)
	overview := mgr.RecentTrafficOverview(last)
	samples := overview.Tunnels[uuid]
	if len(overview.Tunnels) != 1 || len(samples) != trafficSampleLimit {
		t.Fatalf("统计中应只有一条启用的隧道，且保留 %d 个样本，实际 %+v", trafficSampleLimit, overview.Tunnels)
	}
	if samples[0].AtMS != start.Add(3*trafficSampleInterval).UnixMilli() || samples[len(samples)-1].AtMS != last.UnixMilli() {
		t.Fatalf("时间窗口端点不正确，首个样本 %+v，最后一个样本 %+v", samples[0], samples[len(samples)-1])
	}
	if overview := mgr.RecentTrafficOverview(last.Add(trafficWindow + time.Second)); len(overview.Tunnels) != 0 {
		t.Fatalf("过期样本应从时间窗口剔除，实际 %+v", overview.Tunnels)
	}
}
