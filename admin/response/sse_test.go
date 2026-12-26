package response

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSSEHubLifecycleAndBroadcast(t *testing.T) {
	var starts atomic.Int32
	stopped := make(chan struct{}, 2)

	hub := NewSSEHub(func(ctx context.Context, h *SSEHub) {
		starts.Add(1)
		<-ctx.Done()
		stopped <- struct{}{}
	})

	if starts.Load() != 0 {
		t.Fatalf("零订阅者时不应启动生产协程，starts=%d", starts.Load())
	}

	ch1, unsub1 := hub.Subscribe()
	ch2, unsub2 := hub.Subscribe()

	if got := hub.SubscriberCount(); got != 2 {
		t.Fatalf("订阅者数 = %d, want 2", got)
	}
	if err := hub.Broadcast("tunnels", map[string]int{"count": 3}); err != nil {
		t.Fatalf("broadcast: %v", err)
	}

	for idx, ch := range []<-chan []byte{ch1, ch2} {
		select {
		case frame := <-ch:
			text := string(frame)
			if !strings.HasPrefix(text, "event: tunnels\ndata: {\"count\":3}\n\n") {
				t.Fatalf("订阅者 %d 收到异常帧: %q", idx+1, text)
			}
		case <-time.After(time.Second):
			t.Fatalf("订阅者 %d 等待广播超时", idx+1)
		}
	}

	unsub1()
	select {
	case <-stopped:
		t.Fatal("仍有订阅者在线，不应停止生产协程")
	case <-time.After(50 * time.Millisecond):
	}

	unsub2()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("全部订阅者断开后应立即停止生产协程")
	}
	if got := starts.Load(); got != 1 {
		t.Fatalf("多订阅者应共享同一生产协程，starts=%d", got)
	}
}

func TestNextBucketDelay(t *testing.T) {
	now := time.Date(2026, 12, 18, 14, 0, 3, 500_000_000, time.UTC)
	got := NextBucketDelay(now, 1200*time.Millisecond)
	want := 7700 * time.Millisecond
	if got != want {
		t.Fatalf("NextBucketDelay = %v, want %v", got, want)
	}
}
