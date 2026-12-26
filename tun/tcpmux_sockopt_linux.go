package tun

import (
	"net"

	"golang.org/x/sys/unix"
)

func setTCPNotsentLowat(c net.Conn, lowat int) error {
	tcp, ok := c.(*net.TCPConn)
	if !ok {
		return nil
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		return err
	}
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		sockErr = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_NOTSENT_LOWAT, lowat)
	}); err != nil {
		return err
	}
	return sockErr
}
