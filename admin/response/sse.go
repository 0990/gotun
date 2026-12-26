package response

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

const DefaultSSEKeepalive = 25 * time.Second

// EncodeSSE 将事件名与 JSON 载荷编码为完整 SSE 帧。
func EncodeSSE(event string, payload any) ([]byte, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	buf.Grow(len(event) + len(data) + 18)
	buf.WriteString("event: ")
	buf.WriteString(event)
	buf.WriteString("\ndata: ")
	buf.Write(data)
	buf.WriteString("\n\n")
	return buf.Bytes(), nil
}

// SSEHub 在多个浏览器连接间共享后台数据生产协程：零订阅者时自动停机，无额外开销。
type SSEHub struct {
	mu      sync.Mutex
	nextID  uint64
	subs    map[uint64]chan []byte
	cancel  context.CancelFunc
	produce func(ctx context.Context, hub *SSEHub)
}

func NewSSEHub(produce func(ctx context.Context, hub *SSEHub)) *SSEHub {
	return &SSEHub{
		subs:    make(map[uint64]chan []byte),
		produce: produce,
	}
}

// Subscribe 注册客户端通道；首个订阅者进入时启动生产协程，最后一个离开时停止。
func (h *SSEHub) Subscribe() (<-chan []byte, func()) {
	ch := make(chan []byte, 32)
	h.mu.Lock()
	h.nextID++
	id := h.nextID
	h.subs[id] = ch
	if len(h.subs) == 1 && h.produce != nil {
		ctx, cancel := context.WithCancel(context.Background())
		h.cancel = cancel
		go h.produce(ctx, h)
	}
	h.mu.Unlock()

	var once sync.Once
	return ch, func() {
		once.Do(func() {
			h.mu.Lock()
			delete(h.subs, id)
			if len(h.subs) == 0 && h.cancel != nil {
				h.cancel()
				h.cancel = nil
			}
			h.mu.Unlock()
		})
	}
}

// SubscriberCount 返回当前活跃订阅者数量（用于观测与测试）。
func (h *SSEHub) SubscriberCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs)
}

// BroadcastFrame 将预编码的 SSE 帧非阻塞广播给所有在线订阅者。
func (h *SSEHub) BroadcastFrame(frame []byte) {
	if len(frame) == 0 {
		return
	}
	h.mu.Lock()
	if len(h.subs) == 0 {
		h.mu.Unlock()
		return
	}
	subs := make([]chan []byte, 0, len(h.subs))
	for _, ch := range h.subs {
		subs = append(subs, ch)
	}
	h.mu.Unlock()

	for _, ch := range subs {
		select {
		case ch <- frame:
		default:
			// 丢弃最旧一帧并写入最新帧，防止慢连接积压过时数据。
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- frame:
			default:
			}
		}
	}
}

// Broadcast 编码并广播指定 SSE 事件。
func (h *SSEHub) Broadcast(event string, payload any) error {
	frame, err := EncodeSSE(event, payload)
	if err != nil {
		return err
	}
	h.BroadcastFrame(frame)
	return nil
}

// ServeSSE 处理单条 SSE 长连接：先发送首帧快照，随后转发广播帧并定期发送注释保活。
func ServeSSE(w http.ResponseWriter, r *http.Request, hub *SSEHub, initFrame func(ctx context.Context) ([]byte, error), keepalive time.Duration) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	// 先订阅再采集首帧，避免建连瞬间漏掉变更事件。
	ch, unsubscribe := hub.Subscribe()
	defer unsubscribe()

	if initFrame != nil {
		frame, err := initFrame(r.Context())
		if err != nil {
			errFrame, _ := EncodeSSE("stream_error", map[string]string{"message": err.Error()})
			_, _ = w.Write(errFrame)
			flusher.Flush()
			return
		}
		if len(frame) > 0 {
			if _, err := w.Write(frame); err != nil {
				return
			}
			flusher.Flush()
		}
	}

	if keepalive <= 0 {
		keepalive = DefaultSSEKeepalive
	}
	ping := time.NewTicker(keepalive)
	defer ping.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case frame := <-ch:
			if _, err := w.Write(frame); err != nil {
				return
			}
			flusher.Flush()
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// NextBucketDelay 计算距离下一个自然十秒桶落库（整十秒 + offset）的等待时间。
func NextBucketDelay(now time.Time, offset time.Duration) time.Duration {
	const step = 10 * time.Second
	next := now.Truncate(step).Add(step).Add(offset)
	if d := next.Sub(now); d > 0 {
		return d
	}
	return step
}
