package tun

import (
	"errors"
	"slices"
)

type protocol int

const (
	TCP protocol = iota
	TcpMux
	QUIC
	KCP
	KcpMux
	KCPX
	KCPXMux
	UDP
	Socks5X
)

var protocolNames = [...]string{
	TCP: "tcp", TcpMux: "tcp_mux", QUIC: "quic", UDP: "udp", Socks5X: "socks5x",
	KCP: "kcp", KcpMux: "kcp_mux", KCPX: "kcpx", KCPXMux: "kcpx_mux",
}

func (p protocol) String() string {
	if p < 0 || int(p) >= len(protocolNames) {
		return "unknown"
	}
	return protocolNames[p]
}

func toProtocol(s string) (protocol, error) {
	switch s {
	case "tcpmux":
		return TcpMux, nil
	case "kcpmux":
		return KcpMux, nil
	}
	if idx := slices.Index(protocolNames[:], s); idx >= 0 {
		return protocol(idx), nil
	}
	return -1, errors.New("unknown protocol")
}
