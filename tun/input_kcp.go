package tun

import (
	"net"

	"github.com/0990/gotun/core"
	kcp "github.com/0990/kcp-go"
	"github.com/xtaci/smux"
)

type inputKCP struct {
	listenerInput
	addr string
	cfg  KCPConfig
	mux  bool
}

type inputKCPMux struct{ *inputKCP }

func NewInputKCP(addr, extra string) (*inputKCP, error) {
	cfg, err := parseProtoConfig(extra, defaultKCPConfig)
	if err != nil {
		return nil, err
	}
	return &inputKCP{addr: addr, cfg: cfg}, nil
}

func NewInputKCPMux(addr, extra string) (*inputKCPMux, error) {
	p, err := NewInputKCP(addr, extra)
	if err != nil {
		return nil, err
	}
	p.mux = true
	return &inputKCPMux{p}, nil
}

func (p *inputKCP) Run() error {
	lis, err := kcp.ListenWithOptions(p.addr, nil, p.cfg.DataShard, p.cfg.ParityShard)
	if err != nil {
		return err
	}
	configureKCPSocket(lis, p.cfg.DSCP, p.cfg.SockBuf)
	p.listener = lis
	go acceptLoop(&p.listenerInput, lis.AcceptKCP, func(conn *kcp.UDPSession) {
		p.cfg.configure(conn)
		if p.mux {
			go p.serveSmux(conn, p.cfg.StreamBuf, func(s *smux.Stream) core.IStream { return &KCPsmuxStream{Stream: s} })
		} else {
			go p.OnNewStream(&KCPSession{UDPSession: conn})
		}
	})
	return nil
}

func (p *listenerInput) serveSmux(conn net.Conn, buf int, wrap func(*smux.Stream) core.IStream) {
	cfg, err := newSmuxConfig(buf)
	if err != nil {
		conn.Close()
		return
	}
	mux, err := smux.Server(conn, cfg)
	if err != nil {
		conn.Close()
		return
	}
	defer mux.Close()
	for {
		stream, err := mux.AcceptStream()
		if err != nil || p.closed.Load() {
			return
		}
		go p.OnNewStream(wrap(stream))
	}
}
