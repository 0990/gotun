package tun

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/0990/gotun/core"
	"github.com/0990/gotun/pkg/stats"
	"github.com/hashicorp/yamux"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	"github.com/sirupsen/logrus"
)

func muxCounterValue(t *testing.T, r *prometheus.Registry, name string, want map[string]string) float64 {
	t.Helper()
	mfs, err := r.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	fullName := "gotun_tcpmux_" + name
	for _, mf := range mfs {
		if mf.GetName() != fullName {
			continue
		}
		for _, m := range mf.GetMetric() {
			if matchMetricLabels(m.GetLabel(), want) {
				return m.GetCounter().GetValue()
			}
		}
	}
	return 0
}

func muxHistogramCount(t *testing.T, r *prometheus.Registry, name string, want map[string]string) uint64 {
	t.Helper()
	mfs, err := r.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	fullName := "gotun_tcpmux_" + name
	for _, mf := range mfs {
		if mf.GetName() != fullName {
			continue
		}
		for _, m := range mf.GetMetric() {
			if matchMetricLabels(m.GetLabel(), want) {
				return m.GetHistogram().GetSampleCount()
			}
		}
	}
	return 0
}

func matchMetricLabels(got []*dto.LabelPair, want map[string]string) bool {
	if len(got) != len(want) {
		return false
	}
	for _, lp := range got {
		v, ok := want[lp.GetName()]
		if !ok || v != lp.GetValue() {
			return false
		}
	}
	return true
}

func assertNoHighCardinalityLabels(t *testing.T, r *prometheus.Registry) {
	t.Helper()
	forbidden := map[string]bool{
		"session_id": true, "local": true, "remote": true,
		"local_addr": true, "remote_addr": true, "addr": true, "gen": true,
	}
	mfs, err := r.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	for _, mf := range mfs {
		for _, m := range mf.GetMetric() {
			for _, lp := range m.GetLabel() {
				if forbidden[lp.GetName()] {
					t.Fatalf("指标 %s 包含禁止的高基数标签 %s", mf.GetName(), lp.GetName())
				}
			}
		}
	}
}

type captureLogHook struct {
	mu      sync.Mutex
	entries []*logrus.Entry
}

func (h *captureLogHook) Levels() []logrus.Level { return logrus.AllLevels }

func (h *captureLogHook) Fire(e *logrus.Entry) error {
	cp := e.Dup()
	cp.Message = e.Message
	cp.Level = e.Level
	h.mu.Lock()
	h.entries = append(h.entries, cp)
	h.mu.Unlock()
	return nil
}

func (h *captureLogHook) snapshot() []*logrus.Entry {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]*logrus.Entry, len(h.entries))
	copy(out, h.entries)
	return out
}

func TestTCPMuxActiveCloseAndAcceptClose(t *testing.T) {
	_, r := startMuxTest(t, 2)
	in := muxTestInput(t, "127.0.0.1:0", func(s core.IStream) { defer s.Close(); _, _ = io.Copy(s, s) })
	o := muxTestOutput(t, in, 1)
	if err := o.Run(); err != nil {
		t.Fatalf("o.Run: %v", err)
	}

	// 验证一轮正常读写以更新 StatsConn 读写时间。
	s, err := o.GetStream()
	if err != nil {
		t.Fatalf("GetStream: %v", err)
	}
	if _, err := s.Write([]byte("ping")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(s, buf); err != nil {
		t.Fatalf("ReadFull: %v", err)
	}
	_ = s.Close()

	// 主动关闭拨出端。
	if err := o.Close(); err != nil {
		t.Fatalf("o.Close: %v", err)
	}
	if got := muxCounterValue(t, r, "session_closes_total", map[string]string{
		"tunnel": "lab", "side": "dial", "slot": "0", "reason": muxCloseActive,
	}); got != 1 {
		t.Fatalf("dial active_close = %v, want 1", got)
	}

	// 另起一条连接测试接收端主动关闭。
	in2 := muxTestInput(t, "127.0.0.1:0", func(s core.IStream) { defer s.Close(); _, _ = io.Copy(s, s) })
	o2 := muxTestOutput(t, in2, 1)
	if err := o2.Run(); err != nil {
		t.Fatalf("o2.Run: %v", err)
	}
	defer o2.Close()

	deadline := time.Now().Add(2 * time.Second)
	for {
		in2.sessionMu.Lock()
		n := len(in2.sessions)
		in2.sessionMu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("等待接收端会话就绪超时")
		}
		time.Sleep(5 * time.Millisecond)
	}

	if err := in2.Close(); err != nil {
		t.Fatalf("in2.Close: %v", err)
	}
	if got := muxCounterValue(t, r, "session_closes_total", map[string]string{
		"tunnel": "lab", "side": "accept", "slot": "all", "reason": muxCloseActive,
	}); got != 1 {
		t.Fatalf("accept active_close = %v, want 1", got)
	}
	assertNoHighCardinalityLabels(t, r)
}

func TestTCPMuxLateOldSessionClose(t *testing.T) {
	_, r := startMuxTest(t, 2)
	in := muxTestInput(t, "127.0.0.1:0", func(s core.IStream) { defer s.Close(); _, _ = io.Copy(s, s) })
	o := muxTestOutput(t, in, 1)
	if err := o.Run(); err != nil {
		t.Fatalf("o.Run: %v", err)
	}
	defer o.Close()

	w := o.makerPools[0]
	oldMaker, ok := w.GetMaker()
	if !ok {
		t.Fatal("未获取到初始会话")
	}
	oldSess := oldMaker.(*TCPYamuxSession)
	if oldSess.meta.gen != 1 {
		t.Fatalf("初始会话代次 = %d, want 1", oldSess.meta.gen)
	}

	// 模拟槽位过期并替换为第 2 代会话。
	w.mu.Lock()
	w.autoExpire = 1
	w.created = time.Now().Add(-5 * time.Second)
	w.mu.Unlock()

	newMaker, err := dialTCPYamuxBuilder(withMuxDialMeta(context.Background(), "lab", 0, w.nextGen()),
		in.listener.(net.Listener).Addr().String(), "", NewCommonCounter("r", "dial"), NewCommonCounter("w", "dial"))
	if err != nil {
		t.Fatalf("dial new session: %v", err)
	}
	w.SetMaker(newMaker, 0)

	curMaker, ok := w.GetMaker()
	if !ok || curMaker != newMaker {
		t.Fatal("新会话未生效")
	}
	newSess := curMaker.(*TCPYamuxSession)
	if newSess.meta.gen != 2 {
		t.Fatalf("新会话代次 = %d, want 2", newSess.meta.gen)
	}

	// 旧会话迟到触发 invalidate 和再次 Close，不得影响新会话，也不得重复计数。
	w.invalidate(oldMaker)
	_ = oldSess.Close()
	oldSess.meta.recordClose(muxCloseOpenError)

	if newSess.IsClosed() {
		t.Fatal("旧会话迟到失效误关了新会话")
	}
	if cur, ok := w.GetMaker(); !ok || cur != newMaker {
		t.Fatal("旧会话迟到失效破坏了当前槽位")
	}
	if got := muxCounterValue(t, r, "session_closes_total", map[string]string{
		"tunnel": "lab", "side": "dial", "slot": "0", "reason": muxCloseExpired,
	}); got != 1 {
		t.Fatalf("expired 关闭次数 = %v, want 1", got)
	}
	if got := muxCounterValue(t, r, "session_closes_total", map[string]string{
		"tunnel": "lab", "side": "dial", "slot": "0", "reason": muxCloseOpenError,
	}); got != 0 {
		t.Fatalf("旧会话迟到重复记入 open_error = %v, want 0", got)
	}
}

func TestTCPMuxRedialFailureAndRecovery(t *testing.T) {
	_, r := startMuxTest(t, 2)
	in := muxTestInput(t, "127.0.0.1:0", func(s core.IStream) { defer s.Close(); _, _ = io.Copy(s, s) })
	o := muxTestOutput(t, in, 1)
	o.redialBackoff = 10 * time.Millisecond

	var calls atomic.Int32
	o.makeStreamMaker = func(ctx context.Context, addr, cfg string, rc, wc stats.Counter) (core.IStreamMaker, error) {
		n := calls.Add(1)
		switch n {
		case 2:
			return nil, context.DeadlineExceeded
		case 3:
			return nil, errors.New("dial tcp 127.0.0.1:1: connect: connection refused")
		default:
			return dialTCPYamuxBuilder(ctx, addr, cfg, rc, wc)
		}
	}

	if err := o.Run(); err != nil {
		t.Fatalf("o.Run: %v", err)
	}
	defer o.Close()

	// 人为关闭第 1 代底层会话，模拟连接失效后触发重拨。
	m1, ok := o.makerPools[0].GetMaker()
	if !ok {
		t.Fatal("初始会话不存在")
	}
	_ = m1.(*TCPYamuxSession).session.Close()

	// 发起请求触发异步重拨并等待恢复。
	var stream core.IStream
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		s, err := o.GetStream()
		if err == nil {
			stream = s
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if stream == nil {
		t.Fatal("重拨未在超时前恢复")
	}
	_ = stream.Close()

	m2, ok := o.makerPools[0].GetMaker()
	if !ok {
		t.Fatal("恢复后槽位无可用会话")
	}
	if got := m2.(*TCPYamuxSession).meta.gen; got != 2 {
		t.Fatalf("恢复后代次 = %d, want 2", got)
	}

	if got := muxCounterValue(t, r, "redial_total", map[string]string{
		"tunnel": "lab", "slot": "0", "result": "error", "reason": "timeout",
	}); got != 1 {
		t.Fatalf("timeout 重拨失败次数 = %v, want 1", got)
	}
	if got := muxCounterValue(t, r, "redial_total", map[string]string{
		"tunnel": "lab", "slot": "0", "result": "error", "reason": "refused",
	}); got != 1 {
		t.Fatalf("refused 重拨失败次数 = %v, want 1", got)
	}
	if got := muxCounterValue(t, r, "redial_total", map[string]string{
		"tunnel": "lab", "slot": "0", "result": "success", "reason": muxTriggerClosed,
	}); got != 1 {
		t.Fatalf("重拨成功次数 = %v, want 1", got)
	}
	if got := muxHistogramCount(t, r, "redial_duration_seconds", map[string]string{
		"tunnel": "lab", "slot": "0", "result": "error",
	}); got != 2 {
		t.Fatalf("重拨失败耗时样本数 = %d, want 2", got)
	}
	if got := muxHistogramCount(t, r, "redial_duration_seconds", map[string]string{
		"tunnel": "lab", "slot": "0", "result": "success",
	}); got != 1 {
		t.Fatalf("重拨成功耗时样本数 = %d, want 1", got)
	}
	assertNoHighCardinalityLabels(t, r)
}

func TestTCPMuxKeepaliveTimeoutAndCloseSnapshot(t *testing.T) {
	m, r := startMuxTest(t, 2)
	m.readInfo = func(net.Conn) (muxTCPInfo, error) {
		return muxTCPInfo{
			rtt: 0.042, cwnd: 18, notsent: 65536, delivery: 2500000, retrans: 4096,
			hasQueue: true, hasDelivery: true, hasRetrans: true,
		}, nil
	}

	hook := &captureLogHook{}
	logrus.AddHook(hook)
	// 测试结束移除 hook，避免影响后续用例。
	t.Cleanup(func() {
		for lvl, hooks := range logrus.StandardLogger().Hooks {
			filtered := hooks[:0]
			for _, h := range hooks {
				if h != hook {
					filtered = append(filtered, h)
				}
			}
			logrus.StandardLogger().Hooks[lvl] = filtered
		}
	})

	a, b := net.Pipe()
	defer b.Close()
	// 对端持续吞掉数据但不回复任何 Yamux Ping，稳定触发保活超时。
	go func() { _, _ = io.Copy(io.Discard, b) }()

	sc := &StatsConn{Conn: a, readCounter: NewCommonCounter("r", "dial"), writeCounter: NewCommonCounter("w", "dial")}
	meta := newMuxSessionMeta("lab", "dial", 0, 1, sc)

	cfg := newYamuxConfigWithMeta(meta)
	cfg.KeepAliveInterval = 60 * time.Millisecond
	cfg.ConnectionWriteTimeout = 60 * time.Millisecond

	session, err := yamux.Client(sc, cfg)
	if err != nil {
		t.Fatalf("yamux.Client: %v", err)
	}
	sock := m.attach("lab", "dial", 0, sc, session.CloseChan())
	meta.attachSocket(sock)
	sock.sample()
	meta.watchClose(session.CloseChan())

	deadline := time.Now().Add(3 * time.Second)
	for meta.closeReason() == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	if got := meta.closeReason(); got != muxCloseKeepalive {
		t.Fatalf("保活超时关闭原因 = %q, want %q", got, muxCloseKeepalive)
	}
	if got := muxCounterValue(t, r, "session_closes_total", map[string]string{
		"tunnel": "lab", "side": "dial", "slot": "0", "reason": muxCloseKeepalive,
	}); got != 1 {
		t.Fatalf("keepalive_timeout 指标 = %v, want 1", got)
	}

	var sawYamuxLog, sawCloseLog bool
	for _, e := range hook.snapshot() {
		if e.Data["session_id"] != meta.sessionID {
			continue
		}
		if e.Message == "TCPMux Yamux 异常" && e.Data["reason"] == muxCloseKeepalive {
			sawYamuxLog = true
		}
		if e.Message == "TCPMux 会话异常关闭" &&
			e.Data["reason"] == muxCloseKeepalive &&
			e.Data["tcp_notsent"] == uint32(65536) &&
			e.Data["tcp_retrans"] == uint64(4096) &&
			e.Data["gen"] == uint64(1) {
			sawCloseLog = true
		}
	}
	if !sawYamuxLog {
		t.Fatal("未捕获绑定到该会话的 Yamux 保活异常日志")
	}
	if !sawCloseLog {
		t.Fatal("未捕获包含关闭前 TCP_INFO 快照的会话关闭日志")
	}
	assertNoHighCardinalityLabels(t, r)
}

// blockingWriteConn 模拟底层 TCP 写入持续阻塞（如拥塞窗口跌至 1 且对端无进展），
// 用来复现 Yamux recvLoop 在 sendNoWait 中触发 ErrConnectionWriteTimeout 的静默退出场景。
type blockingWriteConn struct {
	net.Conn
	blockWrites atomic.Bool
	unblockOnce sync.Once
	unblockCh   chan struct{}
}

func newBlockingWriteConn(c net.Conn) *blockingWriteConn {
	return &blockingWriteConn{Conn: c, unblockCh: make(chan struct{})}
}

func (c *blockingWriteConn) Write(b []byte) (int, error) {
	if c.blockWrites.Load() {
		<-c.unblockCh
		return 0, net.ErrClosed
	}
	return c.Conn.Write(b)
}

func (c *blockingWriteConn) Close() error {
	c.unblockOnce.Do(func() { close(c.unblockCh) })
	return c.Conn.Close()
}

func TestTCPMuxWriteTimeoutSilentExitReason(t *testing.T) {
	_, r := startMuxTest(t, 2)
	serverRaw, clientRaw := net.Pipe()
	defer clientRaw.Close()

	bw := newBlockingWriteConn(serverRaw)
	defer bw.Close()

	sc := &StatsConn{Conn: bw, readCounter: NewCommonCounter("r", "accept"), writeCounter: NewCommonCounter("w", "accept")}
	meta := newMuxSessionMeta("lab", "accept", -1, 0, sc)

	srvCfg := newYamuxConfigWithMeta(meta)
	srvCfg.EnableKeepAlive = false
	srvCfg.ConnectionWriteTimeout = 80 * time.Millisecond

	cliCfg := yamux.DefaultConfig()
	cliCfg.EnableKeepAlive = false
	cliCfg.ConnectionWriteTimeout = 2 * time.Second

	srvSess, err := yamux.Server(sc, srvCfg)
	if err != nil {
		t.Fatalf("yamux.Server: %v", err)
	}
	defer srvSess.Close()

	cliSess, err := yamux.Client(clientRaw, cliCfg)
	if err != nil {
		t.Fatalf("yamux.Client: %v", err)
	}
	defer cliSess.Close()

	meta.attachSession(srvSess)
	meta.watchClose(srvSess.CloseChan())

	// 先建立一条正常流，随后阻塞服务端底层 Write 并填满 Yamux sendCh（默认缓冲 64）。
	acceptCh := make(chan *yamux.Stream, 1)
	go func() {
		s, err := srvSess.AcceptStream()
		if err == nil {
			acceptCh <- s
		}
	}()

	cliStream, err := cliSess.OpenStream()
	if err != nil {
		t.Fatalf("OpenStream: %v", err)
	}
	defer cliStream.Close()
	srvStream := <-acceptCh

	bw.blockWrites.Store(true)
	for range 80 {
		go func() { _, _ = srvStream.Write([]byte("x")) }()
	}
	time.Sleep(20 * time.Millisecond)

	// 模拟 input_tcp.go 的 AcceptStream 循环：客户端发起新流后，服务端在 AcceptStream -> sendWindowUpdate
	// 中命中 ErrConnectionWriteTimeout 并退出，随后先记录关闭快照再关闭会话（无写超时 Yamux 日志）。
	acceptDone := make(chan error, 1)
	go func() {
		_, err := srvSess.AcceptStream()
		if err != nil {
			meta.recordSessionErr(err)
		}
		meta.recordClose("")
		_ = srvSess.Close()
		acceptDone <- err
	}()

	go func() { _, _ = cliSess.OpenStream() }()

	select {
	case err := <-acceptDone:
		if !errors.Is(err, yamux.ErrConnectionWriteTimeout) {
			t.Fatalf("AcceptStream err = %v, want ErrConnectionWriteTimeout", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("等待 AcceptStream 写超时退出超时")
	}

	if got := meta.closeReason(); got != muxCloseWriteTimeout {
		t.Fatalf("静默写超时关闭原因 = %q, want %q", got, muxCloseWriteTimeout)
	}
	if got := muxCounterValue(t, r, "session_closes_total", map[string]string{
		"tunnel": "lab", "side": "accept", "slot": "all", "reason": muxCloseWriteTimeout,
	}); got != 1 {
		t.Fatalf("write_timeout 指标 = %v, want 1", got)
	}
}

func TestTCPMuxInvalidMsgTypeCloseReason(t *testing.T) {
	_, r := startMuxTest(t, 2)
	serverRaw, clientRaw := net.Pipe()
	defer clientRaw.Close()

	sc := &StatsConn{Conn: serverRaw, readCounter: NewCommonCounter("r", "accept"), writeCounter: NewCommonCounter("w", "accept")}
	meta := newMuxSessionMeta("lab", "accept", -1, 0, sc)

	srvCfg := newYamuxConfigWithMeta(meta)
	srvCfg.EnableKeepAlive = false
	srvSess, err := yamux.Server(sc, srvCfg)
	if err != nil {
		t.Fatalf("yamux.Server: %v", err)
	}
	meta.attachSession(srvSess)
	meta.watchClose(srvSess.CloseChan())

	// 构造版本合法(0)但消息类型非法(0x09)的 12 字节 Yamux 帧头，触发 recvLoop 返回 ErrInvalidMsgType。
	badHdr := []byte{0x00, 0x09, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00}
	if _, err := clientRaw.Write(badHdr); err != nil {
		t.Fatalf("write bad header: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for meta.closeReason() == "" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}

	if got := meta.closeReason(); got != muxCloseProtocol {
		t.Fatalf("非法帧类型关闭原因 = %q, want %q", got, muxCloseProtocol)
	}
	if got := muxCounterValue(t, r, "session_closes_total", map[string]string{
		"tunnel": "lab", "side": "accept", "slot": "all", "reason": muxCloseProtocol,
	}); got != 1 {
		t.Fatalf("protocol_error 指标 = %v, want 1", got)
	}
}

func TestTCPMuxRemoteGoAwayCloseReason(t *testing.T) {
	_, r := startMuxTest(t, 2)
	serverRaw, clientRaw := net.Pipe()

	srvCfg := yamux.DefaultConfig()
	srvCfg.EnableKeepAlive = false
	srvSess, err := yamux.Server(serverRaw, srvCfg)
	if err != nil {
		t.Fatalf("yamux.Server: %v", err)
	}
	defer srvSess.Close()

	sc := &StatsConn{Conn: clientRaw, readCounter: NewCommonCounter("r", "dial"), writeCounter: NewCommonCounter("w", "dial")}
	meta := newMuxSessionMeta("lab", "dial", 0, 1, sc)
	cliCfg := newYamuxConfigWithMeta(meta)
	cliCfg.EnableKeepAlive = false
	cliSess, err := yamux.Client(sc, cliCfg)
	if err != nil {
		t.Fatalf("yamux.Client: %v", err)
	}
	meta.attachSession(cliSess)
	meta.watchClose(cliSess.CloseChan())
	y := &TCPYamuxSession{session: cliSess, conn: sc, meta: meta}

	if err := srvSess.GoAway(); err != nil {
		t.Fatalf("GoAway: %v", err)
	}
	// 等待客户端收到 GoAway 并尝试开流触发 ErrRemoteGoAway。
	var openErr error
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		s, err := y.open(0)
		if err != nil {
			openErr = err
			break
		}
		_ = s.Close()
		time.Sleep(10 * time.Millisecond)
	}
	if !errors.Is(openErr, yamux.ErrRemoteGoAway) {
		t.Fatalf("openErr = %v, want ErrRemoteGoAway", openErr)
	}

	_ = y.closeWithReason(muxCloseOpenError)
	if got := meta.closeReason(); got != muxCloseGoAway {
		t.Fatalf("远端 GoAway 关闭原因 = %q, want %q", got, muxCloseGoAway)
	}
	if got := muxCounterValue(t, r, "session_closes_total", map[string]string{
		"tunnel": "lab", "side": "dial", "slot": "0", "reason": muxCloseGoAway,
	}); got != 1 {
		t.Fatalf("goaway 指标 = %v, want 1", got)
	}
}
