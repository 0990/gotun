package tun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/sirupsen/logrus"
)

const (
	muxCloseActive       = "active_close"
	muxCloseScaleDown    = "scale_down"
	muxCloseExpired      = "expired"
	muxCloseKeepalive    = "keepalive_timeout"
	muxCloseOpenError    = "open_error"
	muxCloseWriteTimeout = "write_timeout"
	muxCloseConnReset    = "conn_reset"
	muxClosePeerEOF      = "peer_eof"
	muxCloseGoAway       = "goaway"
	muxCloseIOError      = "io_error"
	muxCloseProtocol     = "protocol_error"
	muxCloseUnknown      = "unknown"
)

const (
	muxTriggerClosed    = "closed"
	muxTriggerExpired   = "expired"
	muxTriggerOpenError = "open_error"
	muxTriggerOther     = "other"
)

var nextMuxSessionID atomic.Uint64

type muxDialMetaKey struct{}

type muxDialMeta struct {
	tunnel string
	slot   int
	gen    uint64
}

func withMuxDialMeta(ctx context.Context, tunnel string, slot int, gen uint64) context.Context {
	return context.WithValue(ctx, muxDialMetaKey{}, muxDialMeta{
		tunnel: tunnel,
		slot:   slot,
		gen:    gen,
	})
}

func muxDialMetaFromContext(ctx context.Context) (muxDialMeta, bool) {
	if ctx == nil {
		return muxDialMeta{}, false
	}
	v, ok := ctx.Value(muxDialMetaKey{}).(muxDialMeta)
	return v, ok
}

// muxSessionMeta 绑定单条底层 TCPMux 会话的标识、Yamux 日志与关闭快照。
// 地址与 session_id 仅用于结构化日志，不进入 Prometheus 指标标签。
type muxSessionMeta struct {
	sessionID  uint64
	side       string
	localAddr  string
	remoteAddr string
	createdAt  time.Time
	conn       *StatsConn
	socket     atomic.Pointer[muxSocket]
	session    atomic.Pointer[yamux.Session]

	mu           sync.Mutex
	tunnel       string
	slot         int
	gen          uint64
	markedReason string
	yamuxReason  string
	yamuxDetail  string
	yamuxAt      time.Time
	sessionErr   error
	finalReason  string
	closedOnce   sync.Once
}

func newMuxSessionMeta(tunnel, side string, slot int, gen uint64, conn *StatsConn) *muxSessionMeta {
	var local, remote string
	if conn != nil {
		if a := conn.LocalAddr(); a != nil {
			local = a.String()
		}
		if a := conn.RemoteAddr(); a != nil {
			remote = a.String()
		}
	}
	return &muxSessionMeta{
		sessionID:  nextMuxSessionID.Add(1),
		tunnel:     tunnel,
		side:       side,
		slot:       slot,
		gen:        gen,
		localAddr:  local,
		remoteAddr: remote,
		createdAt:  time.Now(),
		conn:       conn,
	}
}

func (m *muxSessionMeta) bindSlot(tunnel string, slot int, gen uint64) {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.tunnel == "" && tunnel != "" {
		m.tunnel = tunnel
	}
	if m.slot < 0 && slot >= 0 {
		m.slot = slot
	}
	if m.gen == 0 && gen > 0 {
		m.gen = gen
	}
	m.mu.Unlock()
}

func (m *muxSessionMeta) attachSocket(s *muxSocket) {
	if m == nil {
		return
	}
	m.socket.Store(s)
}

func (m *muxSessionMeta) attachSession(s *yamux.Session) {
	if m == nil || s == nil {
		return
	}
	m.session.Store(s)
}

func (m *muxSessionMeta) recordSessionErr(err error) {
	if m == nil || err == nil || errors.Is(err, yamux.ErrSessionShutdown) {
		return
	}
	m.mu.Lock()
	if m.sessionErr == nil {
		m.sessionErr = err
	}
	m.mu.Unlock()
}

func (m *muxSessionMeta) markCloseReason(reason string) {
	if m == nil || reason == "" {
		return
	}
	m.mu.Lock()
	// 主动关闭、过期或缩容表示本端有意关闭，不被后续被动错误覆盖。
	if !intentionalMuxClose(m.markedReason) {
		m.markedReason = reason
	}
	m.mu.Unlock()
}

func (m *muxSessionMeta) recordYamuxLog(msg string) {
	if m == nil {
		return
	}
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return
	}
	reason := classifyYamuxLog(msg)
	now := time.Now()

	m.mu.Lock()
	tunnel, slot, gen := m.tunnel, m.slot, m.gen
	if reason != "" && m.yamuxReason == "" {
		m.yamuxReason = reason
		m.yamuxDetail = msg
		m.yamuxAt = now
	}
	m.mu.Unlock()

	fields := logrus.Fields{
		"tunnel":     tunnel,
		"side":       m.side,
		"slot":       slot,
		"gen":        gen,
		"session_id": m.sessionID,
		"local":      m.localAddr,
		"remote":     m.remoteAddr,
		"yamux_msg":  msg,
	}
	if reason != "" {
		fields["reason"] = reason
	}
	entry := logrus.WithFields(fields)
	if strings.Contains(msg, "[ERR]") {
		entry.Warn("TCPMux Yamux 异常")
	} else if strings.Contains(msg, "[WARN]") {
		entry.Info("TCPMux Yamux 告警")
	} else {
		entry.Debug("TCPMux Yamux 日志")
	}
}

func (m *muxSessionMeta) watchClose(closeCh <-chan struct{}) {
	if m == nil || closeCh == nil {
		return
	}
	go func() {
		<-closeCh
		m.recordClose("")
		if s := m.socket.Load(); s != nil {
			s.detach()
		}
	}()
}

func (m *muxSessionMeta) closeReason() string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.finalReason
}

// recordClose 保证每条会话只记录一次关闭快照与指标。
// 在主动关闭路径上应先于 session.Close() 调用，以便采集关闭前实时 TCP_INFO。
func (m *muxSessionMeta) recordClose(hint string) string {
	if m == nil {
		return ""
	}
	m.closedOnce.Do(func() {
		now := time.Now()
		m.mu.Lock()
		tunnel, slot, gen := m.tunnel, m.slot, m.gen
		marked := m.markedReason
		yamuxReason := m.yamuxReason
		yamuxDetail := m.yamuxDetail
		sessionErr := m.sessionErr
		m.mu.Unlock()

		// 当 Yamux 在未写错误日志的路径下静默退出（如 recvLoop 触发 ErrConnectionWriteTimeout
		// 或 ErrInvalidMsgType），从已关闭会话补取内部 shutdownErr，避免落入 unknown。
		if sessionErr == nil &&
			!intentionalMuxClose(marked) &&
			!intentionalMuxClose(hint) {
			if extracted := extractYamuxShutdownErr(m.session.Load()); extracted != nil {
				sessionErr = extracted
				m.recordSessionErr(extracted)
			}
		}

		var readErr, writeErr error
		var rxBytes, txBytes uint64
		lastReadAgoMS, lastWriteAgoMS := int64(-1), int64(-1)
		if m.conn != nil {
			rxBytes = m.conn.BytesRead()
			txBytes = m.conn.BytesWritten()
			readErr, writeErr = m.conn.LastIOErrors()
			if t := m.conn.LastReadTime(); !t.IsZero() {
				lastReadAgoMS = max(0, now.Sub(t).Milliseconds())
			}
			if t := m.conn.LastWriteTime(); !t.IsZero() {
				lastWriteAgoMS = max(0, now.Sub(t).Milliseconds())
			}
		}

		reason := resolveCloseReason(marked, hint, yamuxReason, sessionErr, readErr, writeErr)

		m.mu.Lock()
		m.finalReason = reason
		m.mu.Unlock()

		mon := currentMuxMonitor.Load()
		if mon != nil && tunnel != "" {
			mon.recordSessionClose(tunnel, m.side, slot, reason)
		}

		// 优先采集关闭前实时 TCP_INFO；若 fd 已关闭则回退到最近一次监控采样缓存。
		var info muxTCPInfo
		infoSource := "none"
		var sampleAgeMS int64 = -1
		var peak15s uint32
		hasPeak15s := false
		var active, pending [3]int64

		if sock := m.socket.Load(); sock != nil {
			snap := sock.snapshotForClose(now)
			active = snap.active
			pending = snap.pending
			if snap.hasPeak {
				peak15s = snap.peak15s
				hasPeak15s = true
			}
			if snap.hasInfo {
				info = snap.info
				infoSource = "cached"
				sampleAgeMS = max(0, now.Sub(snap.lastOK).Milliseconds())
			}
		}

		if m.conn != nil {
			reader := readMuxTCPInfo
			if mon != nil && mon.readInfo != nil {
				reader = mon.readInfo
			}
			if live, err := reader(m.conn.Conn); err == nil {
				info = live
				infoSource = "live"
				sampleAgeMS = 0
				if live.hasQueue && (!hasPeak15s || live.notsent > peak15s) {
					peak15s = live.notsent
					hasPeak15s = true
				}
			}
		}

		fields := logrus.Fields{
			"tunnel":            tunnel,
			"side":              m.side,
			"slot":              slot,
			"gen":               gen,
			"session_id":        m.sessionID,
			"local":             m.localAddr,
			"remote":            m.remoteAddr,
			"reason":            reason,
			"age_ms":            max(0, now.Sub(m.createdAt).Milliseconds()),
			"rx_bytes":          rxBytes,
			"tx_bytes":          txBytes,
			"last_read_ago_ms":  lastReadAgoMS,
			"last_write_ago_ms": lastWriteAgoMS,
			"active_business":   active[0],
			"active_probe":      active[1],
			"active_bandwidth":  active[2],
			"pending_opens":     pending[0] + pending[1] + pending[2],
			"tcp_info_source":   infoSource,
		}
		if yamuxDetail != "" {
			fields["yamux_detail"] = yamuxDetail
		}
		if sessionErr != nil {
			fields["session_err"] = sessionErr.Error()
		}
		if readErr != nil {
			fields["last_read_err"] = readErr.Error()
		}
		if writeErr != nil {
			fields["last_write_err"] = writeErr.Error()
		}
		if infoSource != "none" {
			fields["tcp_rtt_ms"] = info.rtt * 1000
			fields["tcp_cwnd"] = info.cwnd
			fields["tcp_info_age_ms"] = sampleAgeMS
			if info.hasQueue {
				fields["tcp_notsent"] = info.notsent
			}
			if hasPeak15s {
				fields["tcp_notsent_peak_15s"] = peak15s
			}
			if info.hasRetrans {
				fields["tcp_retrans"] = info.retrans
			}
			if info.hasDelivery {
				fields["tcp_delivery_bps"] = info.delivery
			}
		}

		entry := logrus.WithFields(fields)
		if intentionalMuxClose(reason) {
			entry.Info("TCPMux 会话关闭")
		} else {
			entry.Warn("TCPMux 会话异常关闭")
		}
	})
	return m.closeReason()
}

func intentionalMuxClose(reason string) bool {
	return reason == muxCloseActive || reason == muxCloseExpired || reason == muxCloseScaleDown
}

func resolveCloseReason(marked, hint, yamuxReason string, sessionErr, readErr, writeErr error) string {
	if intentionalMuxClose(marked) {
		return marked
	}
	if intentionalMuxClose(hint) {
		return hint
	}
	if yamuxReason != "" {
		return yamuxReason
	}
	if r := classifyYamuxSessionErr(sessionErr); r != "" {
		return r
	}
	if r := classifyIOErr(writeErr, true); r != "" {
		return r
	}
	if r := classifyIOErr(readErr, false); r != "" {
		return r
	}
	if marked != "" {
		return marked
	}
	if hint != "" {
		return hint
	}
	return muxCloseUnknown
}

func extractYamuxShutdownErr(s *yamux.Session) error {
	if s == nil || !s.IsClosed() {
		return nil
	}
	// 会话已关闭时 AcceptStream 不会阻塞；若 acceptCh 仍有残留流则清理后继续读取 shutdownErr。
	for range 64 {
		stream, err := s.AcceptStream()
		if err != nil {
			if errors.Is(err, yamux.ErrSessionShutdown) {
				return nil
			}
			return err
		}
		if stream != nil {
			_ = stream.Close()
		}
	}
	return nil
}

func classifyYamuxSessionErr(err error) string {
	if err == nil || errors.Is(err, yamux.ErrSessionShutdown) {
		return ""
	}
	switch {
	case errors.Is(err, yamux.ErrKeepAliveTimeout):
		return muxCloseKeepalive
	case errors.Is(err, yamux.ErrConnectionWriteTimeout):
		return muxCloseWriteTimeout
	case errors.Is(err, yamux.ErrRemoteGoAway):
		return muxCloseGoAway
	case errors.Is(err, yamux.ErrInvalidVersion),
		errors.Is(err, yamux.ErrInvalidMsgType),
		errors.Is(err, yamux.ErrDuplicateStream),
		errors.Is(err, yamux.ErrRecvWindowExceeded),
		errors.Is(err, yamux.ErrUnexpectedFlag),
		errors.Is(err, yamux.ErrStreamsExhausted):
		return muxCloseProtocol
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "go away") ||
		strings.Contains(lower, "yamux protocol error") ||
		strings.Contains(lower, "remote yamux internal error") {
		return muxCloseGoAway
	}
	return classifyIOErr(err, false)
}

func classifyYamuxLog(msg string) string {
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, "keepalive failed"):
		return muxCloseKeepalive
	case strings.Contains(lower, "connection write timeout"):
		return muxCloseWriteTimeout
	case strings.Contains(lower, "failed to write header"), strings.Contains(lower, "failed to write body"):
		if strings.Contains(lower, "timeout") {
			return muxCloseWriteTimeout
		}
		if isResetString(lower) {
			return muxCloseConnReset
		}
		if strings.Contains(lower, "use of closed") {
			return ""
		}
		return muxCloseIOError
	case strings.Contains(lower, "failed to read header"), strings.Contains(lower, "failed to discard data"):
		if strings.Contains(lower, "eof") {
			return muxClosePeerEOF
		}
		if isResetString(lower) {
			return muxCloseConnReset
		}
		if strings.Contains(lower, "use of closed") {
			return ""
		}
		return muxCloseIOError
	case strings.Contains(lower, "go away"):
		return muxCloseGoAway
	case strings.Contains(lower, "invalid protocol version"),
		strings.Contains(lower, "duplicate stream"),
		strings.Contains(lower, "receive window exceeded"),
		strings.Contains(lower, "unexpected flag"),
		strings.Contains(lower, "aborted stream open"),
		strings.Contains(lower, "syn tracking"),
		strings.Contains(lower, "without inflight syn"):
		return muxCloseProtocol
	default:
		return ""
	}
}

func classifyIOErr(err error, isWrite bool) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return muxClosePeerEOF
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		if isWrite {
			return muxCloseWriteTimeout
		}
		return muxCloseIOError
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "use of closed") || errors.Is(err, net.ErrClosed) {
		return ""
	}
	if isResetString(lower) {
		return muxCloseConnReset
	}
	if strings.Contains(lower, "timeout") {
		if isWrite {
			return muxCloseWriteTimeout
		}
		return muxCloseIOError
	}
	return muxCloseIOError
}

func classifyRedialError(err error) string {
	if err == nil {
		return "ok"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return "eof"
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "dns"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timeout"
	}
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "timeout"):
		return "timeout"
	case strings.Contains(lower, "connection refused"), strings.Contains(lower, "actively refused"):
		return "refused"
	case strings.Contains(lower, "no such host"), strings.Contains(lower, "lookup "):
		return "dns"
	case isResetString(lower):
		return "reset"
	case strings.Contains(lower, "eof"):
		return "eof"
	default:
		return "other"
	}
}

func isResetString(lower string) bool {
	return strings.Contains(lower, "connection reset") ||
		strings.Contains(lower, "broken pipe") ||
		strings.Contains(lower, "forcibly closed") ||
		strings.Contains(lower, "reset by peer")
}

type muxYamuxLogger struct {
	meta *muxSessionMeta
}

func (l *muxYamuxLogger) Print(v ...interface{}) {
	l.meta.recordYamuxLog(fmt.Sprint(v...))
}

func (l *muxYamuxLogger) Printf(format string, v ...interface{}) {
	l.meta.recordYamuxLog(fmt.Sprintf(format, v...))
}

func (l *muxYamuxLogger) Println(v ...interface{}) {
	l.meta.recordYamuxLog(fmt.Sprintln(v...))
}

func newYamuxConfigWithMeta(meta *muxSessionMeta) *yamux.Config {
	cfg := newYamuxConfig()
	if meta != nil {
		cfg.LogOutput = nil
		cfg.Logger = &muxYamuxLogger{meta: meta}
	}
	return cfg
}
