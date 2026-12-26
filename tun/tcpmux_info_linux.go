package tun

import (
	"net"
	"unsafe"

	"golang.org/x/sys/unix"
)

func readMuxTCPInfo(c net.Conn) (muxTCPInfo, error) {
	tcp, ok := c.(*net.TCPConn)
	if !ok {
		return muxTCPInfo{}, errTCPUnsupported
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		return muxTCPInfo{}, err
	}
	var info unix.TCPInfo
	// GetsockoptTCPInfo 不返回实际长度。用同一 ABI 并保留长度，避免把老内核缺失的字段误报成 0。
	size := uint32(unsafe.Sizeof(info))
	var errno unix.Errno
	err = raw.Control(func(fd uintptr) {
		_, _, errno = unix.Syscall6(unix.SYS_GETSOCKOPT, fd, unix.IPPROTO_TCP, unix.TCP_INFO,
			uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&size)), 0)
	})
	if err != nil {
		return muxTCPInfo{}, err
	}
	if errno != 0 {
		return muxTCPInfo{}, errno
	}
	n := uintptr(size)
	if n < unsafe.Offsetof(info.Snd_cwnd)+unsafe.Sizeof(info.Snd_cwnd) {
		return muxTCPInfo{}, errTCPUnsupported
	}
	return muxTCPInfo{
		rtt: float64(info.Rtt) / 1e6, cwnd: info.Snd_cwnd, notsent: info.Notsent_bytes,
		delivery: info.Delivery_rate, retrans: info.Bytes_retrans,
		hasQueue:    n >= unsafe.Offsetof(info.Notsent_bytes)+unsafe.Sizeof(info.Notsent_bytes),
		hasDelivery: n >= unsafe.Offsetof(info.Delivery_rate)+unsafe.Sizeof(info.Delivery_rate),
		hasRetrans:  n >= unsafe.Offsetof(info.Bytes_retrans)+unsafe.Sizeof(info.Bytes_retrans),
	}, nil
}
