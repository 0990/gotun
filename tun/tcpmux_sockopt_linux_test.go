package tun

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/0990/gotun/core"
	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/sys/unix"
)

func readTCPNotsentLowat(t *testing.T, c net.Conn) int {
	t.Helper()
	if tc, ok := c.(*TCPConn); ok {
		c = tc.Conn
	}
	if sc, ok := c.(*StatsConn); ok {
		c = sc.Conn
	}
	tcp, ok := c.(*net.TCPConn)
	if !ok {
		t.Fatalf("期望 *net.TCPConn，实际为 %T", c)
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		t.Fatalf("SyscallConn: %v", err)
	}
	var val int
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		val, sockErr = unix.GetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_NOTSENT_LOWAT)
	}); err != nil {
		t.Fatalf("Control: %v", err)
	}
	if sockErr != nil {
		t.Fatalf("GetsockoptInt(TCP_NOTSENT_LOWAT): %v", sockErr)
	}
	return val
}

// 部分内核在拨出端和接收端返回不同的默认值，分别用同方向的普通连接作对照。
func systemDefaultNotsentLowat(t *testing.T) (dial, accept int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer c.Close()
	srv, err := ln.Accept()
	if err != nil {
		t.Fatalf("accept: %v", err)
	}
	defer srv.Close()
	return readTCPNotsentLowat(t, c), readTCPNotsentLowat(t, srv)
}

func TestTCPMuxNotsentLowatApplied(t *testing.T) {
	dialDefault, acceptDefault := systemDefaultNotsentLowat(t)

	cases := []struct {
		name    string
		inCfg   string
		outCfg  string
		wantIn  int
		wantOut int
	}{
		{
			name:    "空配置默认128KiB",
			inCfg:   "",
			outCfg:  "",
			wantIn:  defaultTCPMuxNotsentLowat,
			wantOut: defaultTCPMuxNotsentLowat,
		},
		{
			name:    "老配置仅含head默认128KiB",
			inCfg:   `{"head":"hi"}`,
			outCfg:  `{"head":"hi"}`,
			wantIn:  defaultTCPMuxNotsentLowat,
			wantOut: defaultTCPMuxNotsentLowat,
		},
		{
			name:    "自定义不同阈值",
			inCfg:   `{"notsent_lowat":32768}`,
			outCfg:  `{"notsent_lowat":65536}`,
			wantIn:  32768,
			wantOut: 65536,
		},
		{
			name:    "负数关闭沿用系统默认",
			inCfg:   `{"notsent_lowat":-1}`,
			outCfg:  `{"notsent_lowat":-1}`,
			wantIn:  acceptDefault,
			wantOut: dialDefault,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg := prometheus.NewRegistry()
			stop := StartTCPMuxMetrics(reg, 4)
			defer stop()

			in, err := NewInputTcpMux("127.0.0.1:0", tc.inCfg, NewCommonCounter("in", "r"), NewCommonCounter("in", "w"))
			if err != nil {
				t.Fatalf("NewInputTcpMux: %v", err)
			}
			in.name = "test-lowat"
			in.SetOnNewStream(func(s core.IStream) { _ = s.Close() })
			if err := in.Run(); err != nil {
				t.Fatalf("in.Run: %v", err)
			}
			defer in.Close()

			maker, err := dialTCPYamuxBuilder(context.Background(), in.listener.(net.Listener).Addr().String(), tc.outCfg, NewCommonCounter("out", "r"), NewCommonCounter("out", "w"))
			if err != nil {
				t.Fatalf("dialTCPYamuxBuilder: %v", err)
			}
			sess := maker.(*TCPYamuxSession)
			defer sess.Close()

			if got := readTCPNotsentLowat(t, sess.conn); got != tc.wantOut {
				t.Fatalf("dial TCP_NOTSENT_LOWAT = %d, want %d", got, tc.wantOut)
			}

			var acceptConn net.Conn
			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				for _, s := range currentMuxMonitor.Load().snapshot() {
					if s.keys[0].side == "accept" && s.conn.RemoteAddr().String() == sess.conn.LocalAddr().String() {
						acceptConn = s.conn
						break
					}
				}
				if acceptConn != nil {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if acceptConn == nil {
				t.Fatal("未找到 accept 侧 TCPMux 连接")
			}

			if got := readTCPNotsentLowat(t, acceptConn); got != tc.wantIn {
				t.Fatalf("accept TCP_NOTSENT_LOWAT = %d, want %d", got, tc.wantIn)
			}
		})
	}
}

func TestPlainTCPDoesNotSetNotsentLowat(t *testing.T) {
	dialDefault, acceptDefault := systemDefaultNotsentLowat(t)

	in, err := NewInputTCP("127.0.0.1:0", "", NewCommonCounter("in", "r"), NewCommonCounter("in", "w"))
	if err != nil {
		t.Fatalf("NewInputTCP: %v", err)
	}
	gotSrv := make(chan int, 1)
	in.SetOnNewStream(func(s core.IStream) {
		defer s.Close()
		gotSrv <- readTCPNotsentLowat(t, s.(*TCPConn))
	})
	if err := in.Run(); err != nil {
		t.Fatalf("in.Run: %v", err)
	}
	defer in.Close()

	cli, err := dialTCP(in.listener.(net.Listener).Addr().String(), "", NewCommonCounter("out", "r"), NewCommonCounter("out", "w"))
	if err != nil {
		t.Fatalf("dialTCP: %v", err)
	}
	defer cli.Close()

	if got := readTCPNotsentLowat(t, cli.(*TCPConn)); got != dialDefault {
		t.Fatalf("plain TCP dial lowat = %d, want system default %d", got, dialDefault)
	}
	select {
	case got := <-gotSrv:
		if got != acceptDefault {
			t.Fatalf("plain TCP accept lowat = %d, want system default %d", got, acceptDefault)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("等待普通 TCP accept 超时")
	}
}
