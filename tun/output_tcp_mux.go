package tun

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/0990/gotun/core"
	"github.com/0990/gotun/pkg/stats"
	"github.com/hashicorp/yamux"
	"github.com/sirupsen/logrus"
)

type TCPYamuxSession struct {
	session *yamux.Session
	conn    *StatsConn
	socket  *muxSocket
}

func (p *TCPYamuxSession) OpenStream() (core.IStream, error) {
	return p.open(0)
}

func (p *TCPYamuxSession) open(purpose int) (core.IStream, error) {
	if p.socket != nil {
		p.socket.pending[purpose].Add(1)
		defer p.socket.pending[purpose].Add(-1)
	}
	stream, err := p.session.OpenStream()
	if err != nil {
		return nil, err
	}
	if p.socket != nil {
		p.socket.active[purpose].Add(1)
	}
	return &TCPYamuxStream{Stream: stream, socket: p.socket, purpose: purpose}, nil
}

func (p *TCPYamuxSession) IsClosed() bool {
	return p.session.IsClosed()
}

func (p *TCPYamuxSession) Close() error {
	defer p.socket.detach()
	return p.session.Close()
}

type TCPYamuxStream struct {
	*yamux.Stream
	socket   *muxSocket
	purpose  int
	released atomic.Bool
}

func (c *TCPYamuxStream) Close() error {
	if c.socket != nil && c.released.CompareAndSwap(false, true) {
		c.socket.active[c.purpose].Add(-1)
	}
	return c.Stream.Close()
}

func (c *TCPYamuxStream) ID() string {
	return fmt.Sprintf("yamuxstream-%d", c.StreamID())
}

func newYamuxConfig() *yamux.Config {
	cfg := yamux.DefaultConfig()
	cfg.KeepAliveInterval = 20 * time.Second
	cfg.MaxStreamWindowSize = 6 * 1024 * 1024
	return cfg
}

func dialTCPYamuxBuilder(ctx context.Context, addr string, config string, readCounter, writeCounter stats.Counter) (core.IStreamMaker, error) {
	cfg, err := parseProtoConfig(config, OutProtoTCPMux{})
	if err != nil {
		return nil, err
	}
	conn, err := dialTCPConn(ctx, addr, cfg.Head, readCounter, writeCounter)
	if err != nil {
		return nil, err
	}
	session, err := yamux.Client(conn, newYamuxConfig())
	if err != nil {
		conn.Close()
		return nil, err
	}
	logrus.WithFields(logrus.Fields{
		"target":     addr,
		"localAddr":  conn.LocalAddr(),
		"remoteAddr": conn.RemoteAddr(),
	}).Debug("dialTCPYamuxBuilder")

	return &TCPYamuxSession{session: session, conn: conn}, nil
}
