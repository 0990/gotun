package tun

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"time"

	"github.com/0990/socks5"
	"golang.org/x/net/dns/dnsmessage"
	"golang.org/x/net/proxy"
)

func (l *linkMonitor) dialTCP(ctx context.Context) (net.Conn, error) {
	if l.proto == TCP {
		conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", l.addr)
		if err != nil || !l.cfg.Probe.HTTPConnect {
			return conn, err
		}
		if err := connectEcho(ctx, conn, l.cfg.Probe.Target); err != nil {
			conn.Close()
			return nil, err
		}
		return conn, nil
	}
	addr, a, err := routeQualityProxy(l.cfg)
	if err != nil {
		return nil, err
	}
	var auth *proxy.Auth
	if a.UserName != "" || a.Password != "" {
		auth = &proxy.Auth{User: a.UserName, Password: a.Password}
	}
	d, err := proxy.SOCKS5("tcp", addr, auth, &net.Dialer{})
	if err != nil {
		return nil, err
	}
	return d.(proxy.ContextDialer).DialContext(ctx, "tcp", l.cfg.Probe.Target)
}

// 目标已校验为 IP:端口。只有代理确认建立隧道后，才允许发送回声载荷。
func connectEcho(ctx context.Context, conn net.Conn, target string) error {
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target); err != nil {
		return fmt.Errorf("发送 HTTP CONNECT 失败: %w", err)
	}
	// 只解析有限长度的响应头，成功后连接由 TCP 探测器接管。
	r := bufio.NewReader(io.LimitReader(conn, 16<<10))
	resp, err := http.ReadResponse(r, &http.Request{Method: http.MethodConnect})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("读取 HTTP CONNECT 响应失败: %w", err)
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("HTTP CONNECT 失败，响应码 %d", resp.StatusCode)
	}
	if r.Buffered() != 0 {
		return errors.New("HTTP CONNECT 后收到非预期数据")
	}
	return conn.SetDeadline(time.Time{})
}

// 管理器在替换隧道时持有写锁并等待探测停止，读取关联成员时必须可取消。
func (l *linkMonitor) socksConfig(ctx context.Context) (Config, error) {
	for !l.mgr.lock.TryRLock() {
		select {
		case <-ctx.Done():
			return Config{}, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	defer l.mgr.lock.RUnlock()
	s := l.mgr.services[l.cfg.Probe.SocksMember]
	if !memberRunning(s) {
		return Config{}, errors.New("关联的 SOCKS5 成员未运行")
	}
	return s.Cfg(), nil
}

func localUDPMatch(input, advertised string) bool {
	_, addr, err := parseProtocol(input)
	if err != nil {
		return false
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	a, err := netip.ParseAddrPort(advertised)
	if err != nil || strconv.Itoa(int(a.Port())) != port {
		return false
	}
	ip, err := netip.ParseAddr(host)
	if host != "" && err != nil {
		return false
	}
	if ip.IsValid() && !ip.IsUnspecified() {
		return ip.Unmap() == a.Addr().Unmap()
	}
	if a.Addr().IsLoopback() {
		return true
	}
	addrs, _ := net.InterfaceAddrs()
	for _, v := range addrs {
		if p, err := netip.ParsePrefix(v.String()); err == nil && p.Addr().Unmap() == a.Addr().Unmap() {
			return true
		}
	}
	return false
}

func associate(ctrl net.Conn, a InProtoSocks5X) (string, error) {
	method := byte(socks5.MethodNone)
	if a.UserName != "" || a.Password != "" {
		method = socks5.MethodUserPass
	}
	if _, err := ctrl.Write([]byte{5, 1, method}); err != nil {
		return "", err
	}
	var reply [2]byte
	if _, err := io.ReadFull(ctrl, reply[:]); err != nil {
		return "", err
	}
	if reply != [2]byte{5, method} {
		return "", errors.New("SOCKS5 协商失败")
	}
	if method == socks5.MethodUserPass {
		if _, err := ctrl.Write(socks5.NewUserPassAuthReq([]byte(a.UserName), []byte(a.Password)).ToBytes()); err != nil {
			return "", err
		}
		if _, err := io.ReadFull(ctrl, reply[:]); err != nil {
			return "", err
		}
		if reply != [2]byte{1, 0} {
			return "", errors.New("SOCKS5 认证失败")
		}
	}
	if _, err := ctrl.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0}); err != nil {
		return "", err
	}
	r, err := socks5.NewReplyFrom(ctrl)
	if err != nil {
		return "", err
	}
	if r.Ver != 5 || r.Rep != 0 || r.Rsv != 0 {
		return "", fmt.Errorf("UDP 协商失败，响应码 %d", r.Rep)
	}
	return r.Address(), nil
}

// 保持 ASSOCIATE 控制连接直至会话关闭，校验返回源地址、端口及分片字段。
type udpAssociation struct {
	net.Conn
	ctrl   net.Conn
	header []byte
}

func (c *udpAssociation) Close() error { c.ctrl.Close(); return c.Conn.Close() }
func (c *udpAssociation) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(append(bytes.Clone(c.header), b...))
	return max(0, n-len(c.header)), err
}
func (c *udpAssociation) Read(b []byte) (int, error) {
	buf := make([]byte, len(b)+len(c.header)+1)
	for {
		n, err := c.Conn.Read(buf)
		if err != nil {
			return 0, err
		}
		if n > len(b)+len(c.header) || !bytes.HasPrefix(buf[:n], c.header) {
			continue
		}
		return copy(b, buf[len(c.header):n]), nil
	}
}

func (l *linkMonitor) dialUDP(ctx context.Context, target string) (net.Conn, error) {
	d := &net.Dialer{}
	if l.cfg.Probe.SocksMember == "" {
		return d.DialContext(ctx, "udp", l.addr)
	}
	cfg, err := l.socksConfig(ctx)
	if err != nil {
		return nil, err
	}
	addr, a, err := routeQualityProxy(cfg)
	if err != nil {
		return nil, err
	}
	ctrl, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			ctrl.Close()
		}
	}()
	stop := context.AfterFunc(ctx, func() { ctrl.Close() })
	defer stop()
	if deadline, has := ctx.Deadline(); has {
		ctrl.SetDeadline(deadline)
	}
	advertised, err := associate(ctrl, a)
	if err != nil {
		return nil, err
	}
	if !localUDPMatch(l.cfg.Input, advertised) {
		return nil, errors.New("SOCKS5 返回的 UDP 地址与本隧道监听不匹配")
	}
	if err := ctrl.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	dst, err := socks5.NewAddrByteFromString(target)
	if err != nil {
		return nil, err
	}
	conn, err := d.DialContext(ctx, "udp", advertised)
	if err != nil {
		return nil, err
	}
	ok = true
	go func() { var b [1]byte; ctrl.Read(b[:]); conn.Close() }()
	return &udpAssociation{conn, ctrl, append([]byte{0, 0, 0}, dst...)}, nil
}

func (l *linkMonitor) dns(ctx context.Context) error {
	c, err := l.dialUDP(ctx, l.cfg.Probe.DNS)
	if err != nil {
		return err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	c.SetDeadline(deadline)
	q, err := dnsQuestion(l.cfg.Probe.DNSName)
	if err != nil {
		return err
	}
	var id [2]byte
	rand.Read(id[:])
	req := dnsmessage.Message{Header: dnsmessage.Header{ID: binary.BigEndian.Uint16(id[:]), RecursionDesired: true}, Questions: []dnsmessage.Question{q}}
	b, err := req.Pack()
	if err != nil {
		return err
	}
	if _, err = c.Write(b); err != nil {
		return err
	}
	buf := make([]byte, 4096)
	n, err := c.Read(buf)
	if err != nil {
		return err
	}
	var r dnsmessage.Message
	if err = r.Unpack(buf[:n]); err != nil {
		return err
	}
	if r.ID != req.ID || !r.Response || r.Truncated || r.RCode != dnsmessage.RCodeSuccess || len(r.Questions) != 1 || r.Questions[0] != q || len(r.Answers) == 0 {
		return errors.New("DNS 响应标识、问题或结果异常")
	}
	return nil
}
