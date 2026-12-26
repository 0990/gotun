package tun

import (
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/0990/gotun/pkg/stats"
	"github.com/hashicorp/yamux"
	"github.com/sirupsen/logrus"
)

type inputTCP struct {
	listenerInput
	name, addr, head          string
	readCounter, writeCounter stats.Counter
	mux                       bool
	notsentLowat              int
	sessionMu                 sync.Mutex
	sessions                  map[*yamux.Session]*muxSessionMeta
}

type inputTcpMux struct{ *inputTCP }

func NewInputTCP(addr, extra string, readCounter, writeCounter stats.Counter) (*inputTCP, error) {
	cfg, err := parseProtoConfig(extra, InProtoTCP{})
	if err != nil {
		return nil, err
	}
	return &inputTCP{addr: addr, head: cfg.Head, readCounter: readCounter, writeCounter: writeCounter}, nil
}

func NewInputTcpMux(addr, extra string, readCounter, writeCounter stats.Counter) (*inputTcpMux, error) {
	cfg, err := parseProtoConfig(extra, InProtoTCPMux{})
	if err != nil {
		return nil, err
	}
	return &inputTcpMux{&inputTCP{
		addr:         addr,
		head:         cfg.Head,
		readCounter:  readCounter,
		writeCounter: writeCounter,
		mux:          true,
		notsentLowat: resolveTCPMuxNotsentLowat(cfg.NotsentLowat),
		sessions:     make(map[*yamux.Session]*muxSessionMeta),
	}}, nil
}

func (p *listenerInput) listenTCP(addr string, handle func(net.Conn)) error {
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	p.listener = lis
	go acceptLoop(p, lis.Accept, func(conn net.Conn) { go handle(conn) })
	return nil
}

func (p *inputTCP) Run() error {
	return p.listenTCP(p.addr, p.handleConn)
}

func (p *inputTCP) OnNewConn(conn net.Conn) error {
	return tcpTrimHead(conn, p.head)
}

func (p *inputTCP) handleConn(raw net.Conn) {
	conn := &StatsConn{Conn: raw, readCounter: p.readCounter, writeCounter: p.writeCounter}
	if err := p.OnNewConn(conn); err != nil {
		entry := logrus.WithFields(logrus.Fields{"remote": conn.RemoteAddr(), "local": conn.LocalAddr()}).WithError(err)
		if p.mux {
			entry.Error("校验连接头失败")
		} else if !errors.Is(err, io.EOF) {
			entry.Debug("校验连接头失败，关闭连接")
		}
		conn.Close()
		return
	}
	if !p.mux {
		p.OnNewStream(&TCPConn{Conn: conn})
		return
	}
	defer conn.Close()
	applyTCPMuxNotsentLowat(raw, p.notsentLowat)
	meta := newMuxSessionMeta(p.name, "accept", -1, 0, conn)
	session, err := yamux.Server(conn, newYamuxConfigWithMeta(meta))
	if err != nil {
		return
	}
	defer session.Close()
	p.sessionMu.Lock()
	if p.closed.Load() {
		p.sessionMu.Unlock()
		meta.markCloseReason(muxCloseActive)
		meta.recordClose(muxCloseActive)
		return
	}
	p.sessions[session] = meta
	p.sessionMu.Unlock()
	defer func() {
		p.sessionMu.Lock()
		delete(p.sessions, session)
		p.sessionMu.Unlock()
	}()
	socket := currentMuxMonitor.Load().attach(p.name, "accept", -1, conn, session.CloseChan())
	meta.attachSession(session)
	meta.attachSocket(socket)
	meta.watchClose(session.CloseChan())
	defer func() {
		if p.closed.Load() {
			meta.markCloseReason(muxCloseActive)
		}
		meta.recordClose("")
		socket.detach()
	}()
	logrus.WithFields(logrus.Fields{
		"tunnel":     p.name,
		"side":       "accept",
		"session_id": meta.sessionID,
		"local":      meta.localAddr,
		"remote":     meta.remoteAddr,
	}).Debug("TCPMux 接收会话已建立")
	for {
		stream, err := session.AcceptStream()
		if err != nil || p.closed.Load() {
			if err != nil && !p.closed.Load() {
				meta.recordSessionErr(err)
			}
			return
		}
		go p.OnNewStream(&TCPYamuxStream{Stream: stream})
	}
}

// 关闭监听器后，唤醒仍阻塞在 AcceptStream 的会话并停止采样。
func (p *inputTcpMux) Close() error {
	err := p.listenerInput.Close()
	p.sessionMu.Lock()
	sessions := p.sessions
	p.sessions = nil
	p.sessionMu.Unlock()
	for session, meta := range sessions {
		meta.markCloseReason(muxCloseActive)
		meta.recordClose(muxCloseActive)
		_ = session.Close()
	}
	return err
}

func tcpTrimHead(conn net.Conn, str string) error {
	if str == "" {
		return nil
	}

	conn.SetReadDeadline(time.Now().Add(time.Second * 5))

	data := make([]byte, len(str))
	_, err := io.ReadFull(conn, data)
	if err != nil {
		return err
	}

	conn.SetReadDeadline(time.Time{})

	if string(data) != str {
		return fmt.Errorf("head trim not match:%s", string(data))
	}

	return nil
}
