//go:build !linux

package tun

import "net"

func setTCPNotsentLowat(net.Conn, int) error {
	return nil
}
