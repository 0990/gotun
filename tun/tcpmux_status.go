package tun

// TCPMuxStatus 表示单个端点的已建立连接。只有拨出端有连接池详情。
type TCPMuxStatus struct {
	Current int               `json:"current"`
	Pool    *TCPMuxPoolStatus `json:"pool,omitzero"`
}

type TCPMuxPoolStatus struct {
	Ready    int `json:"ready"`
	Draining int `json:"draining"`
	Target   int `json:"target"`
	Business int `json:"business"`
	Min      int `json:"min"`
	Max      int `json:"max"`
}

// TCPMuxConnections 按列表的入口、出口顺序返回快照。两个方向可能同名，不能按隧道名汇总。
func TCPMuxConnections(s Service) (in, out *TCPMuxStatus) {
	switch t := s.(type) {
	case *Server:
		return acceptedTCPMux(t.input), dialedTCPMux(t.output)
	case *Frpc:
		return dialedTCPMux(t.worker), dialedTCPMux(t.output)
	case *Frps:
		return acceptedTCPMux(t.input), acceptedTCPMux(t.worker)
	default:
		return nil, nil
	}
}

func acceptedTCPMux(in input) *TCPMuxStatus {
	t, ok := in.(*inputTcpMux)
	if !ok {
		return nil
	}
	t.sessionMu.Lock()
	defer t.sessionMu.Unlock()
	current := 0
	for session := range t.sessions {
		if !session.IsClosed() {
			current++
		}
	}
	return &TCPMuxStatus{Current: current}
}

func dialedTCPMux(out output) *TCPMuxStatus {
	o, ok := out.(*Output)
	if !ok || o.pool == nil {
		return nil
	}
	p := o.pool
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.started || p.ctx.Err() != nil {
		return nil
	}
	l := p.load()
	target, _ := l.demand(o.poolNum)
	return &TCPMuxStatus{
		Current: l.current,
		Pool: &TCPMuxPoolStatus{
			Ready: l.current - l.draining, Draining: l.draining, Business: l.business,
			Target: min(target, o.extend.MuxMaxConn), Min: o.poolNum, Max: o.extend.MuxMaxConn,
		},
	}
}
