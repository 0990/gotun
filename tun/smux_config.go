package tun

import (
	"net"

	"github.com/xtaci/smux"
)

func newSmuxConfig(streamBuf int) (*smux.Config, error) {
	cfg := smux.DefaultConfig()
	if streamBuf > 0 {
		cfg.MaxReceiveBuffer = streamBuf
		cfg.MaxStreamBuffer = streamBuf
	}
	if err := smux.VerifyConfig(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

func newSmuxClient(conn net.Conn, buf int) (*smux.Session, error) {
	cfg, err := newSmuxConfig(buf)
	if err != nil {
		conn.Close()
		return nil, err
	}
	session, err := smux.Client(conn, cfg)
	if err != nil {
		conn.Close()
	}
	return session, err
}
