package tun

import (
	"net"

	"github.com/0990/gotun/pkg/stats"
)

type inputSocks5X struct {
	listenerInput
	addr                      string
	cfg                       InProtoSocks5X
	readCounter, writeCounter stats.Counter
}

func NewInputSocks5X(addr, extra string, readCounter, writeCounter stats.Counter) (*inputSocks5X, error) {
	cfg, err := parseProtoConfig(extra, defaultInSocks5XConfig)
	if err != nil {
		return nil, err
	}
	return &inputSocks5X{addr: addr, cfg: cfg, readCounter: readCounter, writeCounter: writeCounter}, nil
}

func (p *inputSocks5X) Run() error {
	return p.listenTCP(p.addr, func(raw net.Conn) {
		conn := &StatsConn{Conn: raw, readCounter: p.readCounter, writeCounter: p.writeCounter}
		p.OnNewStream(&Socks5XConn{Conn: conn, cfg: p.cfg})
	})
}

func (p *inputSocks5X) Close() error {
	err := p.listenerInput.Close()
	p.listener = nil
	return err
}
