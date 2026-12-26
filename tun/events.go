package tun

// ManagerEventKind 表示 Manager 广播的轻量变更事件类型。
type ManagerEventKind uint8

const (
	ManagerEventTunnelChanged ManagerEventKind = 1 << iota
	ManagerEventRouteChanged
	ManagerEventTrafficSampled
)

// TrafficDelta 表示一次网速采样周期内各隧道新增的单点样本。
type TrafficDelta struct {
	SinceMS int64                    `json:"since_ms"`
	UntilMS int64                    `json:"until_ms"`
	Samples map[string]TrafficSample `json:"samples"`
}

// ManagerEvent 是 Manager 向管理后台推送流发送的非阻塞通知。
type ManagerEvent struct {
	Kind         ManagerEventKind
	TrafficDelta *TrafficDelta
}

// SubscribeEvents 订阅 Manager 变更事件，调用返回函数取消订阅。
func (m *Manager) SubscribeEvents() (<-chan ManagerEvent, func()) {
	ch := make(chan ManagerEvent, 16)
	m.eventMu.Lock()
	if m.eventSubs == nil {
		m.eventSubs = make(map[uint64]chan ManagerEvent)
	}
	m.eventNextID++
	id := m.eventNextID
	m.eventSubs[id] = ch
	m.eventMu.Unlock()

	return ch, func() {
		m.eventMu.Lock()
		delete(m.eventSubs, id)
		m.eventMu.Unlock()
	}
}

func (m *Manager) emitEvent(ev ManagerEvent) {
	m.eventMu.RLock()
	if len(m.eventSubs) == 0 {
		m.eventMu.RUnlock()
		return
	}
	subs := make([]chan ManagerEvent, 0, len(m.eventSubs))
	for _, ch := range m.eventSubs {
		subs = append(subs, ch)
	}
	m.eventMu.RUnlock()

	for _, ch := range subs {
		select {
		case ch <- ev:
		default:
			// 慢消费者不阻塞业务路径，后续周期推送会补齐最新状态。
		}
	}
}
