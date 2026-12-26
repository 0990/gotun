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
	session       *yamux.Session
	businessBytes atomic.Uint64
	business      atomic.Int64 // 当前会话的业务流，含正在打开的流
	conn          *StatsConn
	socket        *muxSocket
	meta          *muxSessionMeta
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
		if p.meta != nil {
			p.meta.recordSessionErr(err)
		}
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
	return p.closeWithReason(muxCloseActive)
}

func (p *TCPYamuxSession) closeWithReason(reason string) error {
	if p.meta != nil {
		if reason != "" {
			p.meta.markCloseReason(reason)
		}
		p.meta.recordClose(reason)
	}
	defer p.socket.detach()
	return p.session.Close()
}

type TCPYamuxStream struct {
	*yamux.Stream
	socket        *muxSocket
	purpose       int
	released      atomic.Bool
	businessBytes *atomic.Uint64
	business      *atomic.Int64
}

// 只累计动态池拨出端的业务载荷，探测、测速和 Yamux 保活不参与扩容。
func (c *TCPYamuxStream) Read(b []byte) (int, error) {
	n, err := c.Stream.Read(b)
	if c.businessBytes != nil && n > 0 {
		c.businessBytes.Add(uint64(n))
	}
	return n, err
}

func (c *TCPYamuxStream) Write(b []byte) (int, error) {
	n, err := c.Stream.Write(b)
	if c.businessBytes != nil && n > 0 {
		c.businessBytes.Add(uint64(n))
	}
	return n, err
}

func (c *TCPYamuxStream) Close() error {
	if c.released.CompareAndSwap(false, true) {
		if c.socket != nil {
			c.socket.active[c.purpose].Add(-1)
		}
		if c.business != nil {
			c.business.Add(-1)
		}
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
	applyTCPMuxNotsentLowat(conn, resolveTCPMuxNotsentLowat(cfg.NotsentLowat))
	dm, ok := muxDialMetaFromContext(ctx)
	slot := -1
	if ok {
		slot = dm.slot
	}
	meta := newMuxSessionMeta(dm.tunnel, "dial", slot, dm.gen, conn)
	session, err := yamux.Client(conn, newYamuxConfigWithMeta(meta))
	if err != nil {
		conn.Close()
		return nil, err
	}
	meta.attachSession(session)
	meta.watchClose(session.CloseChan())
	logrus.WithFields(logrus.Fields{
		"tunnel":     dm.tunnel,
		"slot":       slot,
		"gen":        dm.gen,
		"session_id": meta.sessionID,
		"target":     addr,
		"localAddr":  conn.LocalAddr(),
		"remoteAddr": conn.RemoteAddr(),
	}).Debug("dialTCPYamuxBuilder")

	return &TCPYamuxSession{session: session, conn: conn, meta: meta}, nil
}
