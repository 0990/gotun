package tun

import (
	"context"
	"fmt"
	"time"

	"github.com/0990/gotun/core"
	"github.com/0990/gotun/pkg/stats"
	"github.com/hashicorp/yamux"
	"github.com/sirupsen/logrus"
)

type TCPYamuxSession struct {
	session *yamux.Session
}

func (p *TCPYamuxSession) OpenStream() (core.IStream, error) {
	steam, err := p.session.OpenStream()
	return &TCPYamuxStream{Stream: steam}, err
}

func (p *TCPYamuxSession) IsClosed() bool {
	return p.session.IsClosed()
}

func (p *TCPYamuxSession) Close() error {
	return p.session.Close()
}

type TCPYamuxStream struct {
	*yamux.Stream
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

	return &TCPYamuxSession{session: session}, nil
}
