package tun

import (
	"context"
	"fmt"

	"github.com/0990/gotun/core"
	"github.com/0990/gotun/pkg/stats"
	"github.com/xtaci/smux"
)

func dialKCPBuilder(ctx context.Context, addr string, config string, readCounter, writeCounter stats.Counter) (core.IStreamMaker, error) {
	cfg, err := parseProtoConfig(config, defaultKCPConfig)
	if err != nil {
		return nil, err
	}
	session, err := dialKCPConn(ctx, addr, cfg)
	if err != nil {
		return nil, err
	}

	smuxSess, err := newSmuxClient(session, cfg.StreamBuf)
	if err != nil {
		return nil, err
	}
	return &KCPsmuxSession{session: smuxSess}, nil
}

type KCPsmuxSession struct {
	session *smux.Session
}

func (p *KCPsmuxSession) OpenStream() (core.IStream, error) {
	steam, err := p.session.OpenStream()
	return &KCPsmuxStream{Stream: steam}, err
}

func (p *KCPsmuxSession) IsClosed() bool {
	return p.session.IsClosed()
}

func (p *KCPsmuxSession) Close() error {
	return p.session.Close()
}

type KCPsmuxStream struct {
	*smux.Stream
}

func (p *KCPsmuxStream) ID() string {
	return fmt.Sprintf("kcpsmuxstream-%d", p.Stream.ID())
}
