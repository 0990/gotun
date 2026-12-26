package tun

import (
	"net"

	"github.com/sirupsen/logrus"
)

const defaultTCPMuxNotsentLowat = 128 << 10

// resolveTCPMuxNotsentLowat 解析 TCPMux 的 TCP_NOTSENT_LOWAT 配置：
// 0 表示使用默认 128 KiB，负数表示关闭（沿用系统默认），正数表示按指定字节数设置。
func resolveTCPMuxNotsentLowat(v int) int {
	if v < 0 {
		return 0
	}
	if v == 0 {
		return defaultTCPMuxNotsentLowat
	}
	return v
}

func applyTCPMuxNotsentLowat(c net.Conn, lowat int) {
	if lowat <= 0 || c == nil {
		return
	}
	if sc, ok := c.(*StatsConn); ok {
		c = sc.Conn
	}
	if err := setTCPNotsentLowat(c, lowat); err != nil {
		logrus.WithFields(logrus.Fields{
			"local":  c.LocalAddr(),
			"remote": c.RemoteAddr(),
			"lowat":  lowat,
		}).WithError(err).Warn("设置 TCP_NOTSENT_LOWAT 失败，继续沿用系统默认")
	}
}
