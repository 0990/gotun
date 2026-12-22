package tun

import (
	"context"
	"io"
	"net"

	"github.com/0990/gotun/core"
	"github.com/0990/gotun/pkg/stats"
)

type TCPConn struct {
	net.Conn
}

func (c *TCPConn) ID() string {
	return "tcp"
}

func dialTCP(addr string, config string, readerCounter, writeCounter stats.Counter) (core.IStream, error) {
	cfg, err := parseProtoConfig(config, OutProtoTCP{})
	if err != nil {
		return nil, err
	}
	conn, err := dialTCPConn(context.Background(), addr, cfg.Head, readerCounter, writeCounter)
	if err != nil {
		return nil, err
	}
	return &TCPConn{Conn: conn}, nil
}

func dialTCPConn(ctx context.Context, addr, head string, readCounter, writeCounter stats.Counter) (*StatsConn, error) {
	var dialer net.Dialer
	raw, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	conn := &StatsConn{Conn: raw, readCounter: readCounter, writeCounter: writeCounter}
	if err := tcpHeadAppend(conn, head); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func tcpHeadAppend(conn net.Conn, str string) error {
	head := []byte(str)
	if len(head) == 0 {
		return nil
	}
	n, err := conn.Write(head)
	if err != nil {
		return err
	}

	if n != len(head) {
		return io.ErrShortWrite
	}
	return nil
}
