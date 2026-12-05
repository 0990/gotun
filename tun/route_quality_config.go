package tun

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"strings"
	"time"
)

const (
	defaultRouteFailoverFailures  = 2
	defaultRouteRecoverySuccesses = 2
	defaultRouteSwitchCooldownSec = 60
)

// RouteQualityConfig 控制完整业务路径探测与切换。字节数是未压缩响应正文长度。
type RouteQualityConfig struct {
	LinkMode           string `json:"link_mode,omitempty"`
	IndependentUDP     bool   `json:"independent_udp,omitempty"`
	DownloadURL        string `json:"download_url"`
	ConnectivityURL    string `json:"connectivity_url"`
	DownloadStatus     int    `json:"download_status"`
	ConnectivityStatus int    `json:"connectivity_status"`
	DownloadBytes      int64  `json:"download_bytes"`
	IntervalSec        int    `json:"interval_sec"`
	TimeoutMS          int    `json:"timeout_ms"`
	NormalMS           int    `json:"normal_ms"`
	FailoverFailures   int    `json:"failover_failures"`
	RecoverySuccesses  int    `json:"recovery_successes"`
	SwitchCooldownSec  *int   `json:"switch_cooldown_sec,omitempty"` // 缺省采用默认值，零秒表示立即满足冷却条件。
}

func (c *RouteQualityConfig) normalize() {
	c.DownloadURL = cmp.Or(c.DownloadURL, "https://speed.cloudflare.com/__down?bytes=16384")
	c.ConnectivityURL = cmp.Or(c.ConnectivityURL, "https://www.gstatic.com/generate_204")
	c.DownloadStatus = cmp.Or(c.DownloadStatus, 200)
	c.ConnectivityStatus = cmp.Or(c.ConnectivityStatus, 204)
	c.DownloadBytes = cmp.Or(c.DownloadBytes, 16384)
	c.IntervalSec = cmp.Or(c.IntervalSec, 30)
	c.TimeoutMS = cmp.Or(c.TimeoutMS, 5000)
	c.NormalMS = cmp.Or(c.NormalMS, 2000)
	c.FailoverFailures = cmp.Or(c.FailoverFailures, defaultRouteFailoverFailures)
	c.RecoverySuccesses = cmp.Or(c.RecoverySuccesses, defaultRouteRecoverySuccesses)
	if c.SwitchCooldownSec == nil {
		seconds := defaultRouteSwitchCooldownSec
		c.SwitchCooldownSec = &seconds
	}
}

func (c RouteQualityConfig) validate() error {
	if c.LinkMode != "" && c.LinkMode != "observe" && c.LinkMode != "auto" {
		return errors.New("未知链路选路模式")
	}
	if c.LinkMode == "" && c.IndependentUDP {
		return errors.New("独立 UDP 选路须开启链路评估")
	}
	for _, target := range []string{c.DownloadURL, c.ConnectivityURL} {
		u, err := url.Parse(target)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
			return errors.New("探测目标必须是有效的 HTTPS URL，不能包含账号或片段")
		}
		if u.Port() != "" {
			if _, err := net.LookupPort("tcp", u.Port()); err != nil {
				return errors.New("探测目标端口无效")
			}
		}
	}
	if c.DownloadStatus < 200 || c.DownloadStatus > 299 || c.ConnectivityStatus < 200 || c.ConnectivityStatus > 299 {
		return errors.New("探测预期状态码必须在 200 到 299 之间")
	}
	if c.DownloadBytes < 1 || c.DownloadBytes > 1024*1024 {
		return errors.New("探测下载字节数必须在 1 到 1048576 之间")
	}
	if c.IntervalSec < 10 || c.IntervalSec > 3600 {
		return errors.New("探测间隔必须在 10 到 3600 秒之间")
	}
	if c.TimeoutMS < 100 || c.TimeoutMS > 30000 || c.NormalMS < 1 || c.NormalMS > c.TimeoutMS {
		return errors.New("总超时必须在 100 到 30000 毫秒之间，正常时间必须大于零且不超过总超时")
	}
	if c.FailoverFailures < 1 || c.RecoverySuccesses < 1 {
		return errors.New("连续失败次数和备用连续正常次数必须为正整数")
	}
	if seconds := *c.SwitchCooldownSec; seconds < 0 || int64(seconds) > math.MaxInt64/int64(time.Second) {
		return errors.New("切换冷却时间必须为可表示的非负秒数")
	}
	return nil
}

// routeQualityProxy 只接受可直接协商的 SOCKS5 入口，并将通配监听转换为回环地址。
func routeQualityProxy(cfg Config) (string, InProtoSocks5X, error) {
	p, addr, err := parseProtocol(cfg.Input)
	if err != nil || p != Socks5X {
		return "", InProtoSocks5X{}, errors.New("完整链路探测要求 member 的 input 为 socks5x")
	}
	if cfg.InDecryptMode != "" && cfg.InDecryptMode != "none" {
		return "", InProtoSocks5X{}, errors.New("完整链路探测要求 member 的 input 不加密")
	}
	ext, err := parseExtend(cfg.InExtend)
	if err != nil {
		return "", InProtoSocks5X{}, fmt.Errorf("input 扩展配置无效: %w", err)
	}
	if ext.FrameHeaderEnable {
		return "", InProtoSocks5X{}, errors.New("完整链路探测要求 member 的 input 不启用帧头")
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", InProtoSocks5X{}, err
	}
	if host == "" || host == "0.0.0.0" {
		host = "127.0.0.1"
	}
	if host == "::" {
		host = "::1"
	}
	var auth InProtoSocks5X
	if strings.TrimSpace(cfg.InProtoCfg) != "" {
		if err := json.Unmarshal([]byte(cfg.InProtoCfg), &auth); err != nil {
			return "", auth, fmt.Errorf("SOCKS5 认证配置无效: %w", err)
		}
	}
	return net.JoinHostPort(host, port), auth, nil
}
