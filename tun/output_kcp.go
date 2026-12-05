package tun

import (
	"context"

	"github.com/0990/gotun/core"
	"github.com/0990/gotun/pkg/stats"
	kcp "github.com/0990/kcp-go"
)

type KCPSession struct {
	*kcp.UDPSession
}

func (c *KCPSession) ID() string {
	return "kcpsession"
}

func dialKCP(addr string, config string, readCounter, writeCounter stats.Counter) (core.IStream, error) {
	cfg, err := parseProtoConfig(config, defaultKCPConfig)
	if err != nil {
		return nil, err
	}
	session, err := dialKCPConn(context.Background(), addr, cfg)
	if err != nil {
		return nil, err
	}
	return &KCPSession{UDPSession: session}, nil
}

func dialKCPConn(ctx context.Context, addr string, config KCPConfig) (*kcp.UDPSession, error) {
	kcpConn, err := kcp.DialWithOptions(addr, nil, config.DataShard, config.ParityShard)
	if err != nil {
		return nil, err
	}
	config.configure(kcpConn)
	configureKCPSocket(kcpConn, config.DSCP, config.SockBuf)
	return kcpConn, nil
}
