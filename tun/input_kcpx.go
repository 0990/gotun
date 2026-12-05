package tun

import (
	"net"

	"github.com/0990/gotun/core"
	kcpx "github.com/0990/kcpx-go"
	"github.com/xtaci/smux"
)

type inputKCPX struct {
	listenerInput
	addr       string
	cfg        KCPXConfig
	packetConn *net.UDPConn
	mux        bool
}

type inputKCPXMux struct{ *inputKCPX }

func NewInputKCPXMux(addr, extra string) (*inputKCPXMux, error) {
	p, err := NewInputKCPX(addr, extra)
	if err != nil {
		return nil, err
	}
	p.mux = true
	return &inputKCPXMux{p}, nil
}

func NewInputKCPX(addr string, extra string) (*inputKCPX, error) {
	cfg, err := parseKCPXConfig(extra)
	if err != nil {
		return nil, err
	}

	return &inputKCPX{
		addr: addr,
		cfg:  cfg,
	}, nil
}

func (p *inputKCPX) Run() error {
	udpAddr, err := net.ResolveUDPAddr("udp", p.addr)
	if err != nil {
		return err
	}

	conn, err := net.ListenUDP("udp", udpAddr)
	if err != nil {
		return err
	}
	configureKCPXListenSocket(conn, p.cfg)

	lis, err := kcpx.ServeConn(conn, p.cfg.ToOptions())
	if err != nil {
		_ = conn.Close()
		return err
	}

	p.packetConn = conn
	p.listener = lis

	go acceptLoop(&p.listenerInput, lis.AcceptKCP, func(conn *kcpx.Conn) {
		applyKCPXSessionConfig(conn.Session(), p.cfg)
		if p.mux {
			go p.serveSmux(conn, p.cfg.StreamBuf, func(s *smux.Stream) core.IStream { return &KCPXsmuxStream{Stream: s} })
		} else {
			go p.OnNewStream(&KCPXConn{Conn: conn})
		}
	})
	return nil
}

func (p *inputKCPX) Close() error {
	err := p.listenerInput.Close()
	if p.packetConn != nil {
		if sockErr := p.packetConn.Close(); err == nil {
			err = sockErr
		}
	}
	return err
}
