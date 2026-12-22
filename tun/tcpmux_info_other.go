//go:build !linux

package tun

import "net"

func readMuxTCPInfo(net.Conn) (muxTCPInfo, error) {
	return muxTCPInfo{}, errTCPUnsupported
}
