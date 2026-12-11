package tun

import (
	"cmp"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/0990/gotun/pkg/linkprobe"
	"golang.org/x/net/dns/dnsmessage"
)

// LinkConfig 随隧道保存。普通转发只有显式确认目标为专用 Echo 时才发探测数据。
type LinkConfig struct {
	Enabled         bool   `json:"enabled,omitempty"`
	Group           string `json:"group,omitempty"`
	Target          string `json:"target,omitempty"`
	SocksMember     string `json:"socks_member,omitempty"`
	HTTPConnect     bool   `json:"http_connect,omitempty"`
	EchoOnly        bool   `json:"echo_only,omitempty"`
	IntervalMS      int    `json:"interval_ms,omitempty"`
	TimeoutMS       int    `json:"timeout_ms,omitempty"`
	PayloadSize     int    `json:"payload_size,omitempty"`
	TCPReconnectSec int    `json:"tcp_reconnect_sec,omitempty"`
	DNS             string `json:"dns,omitempty"`
	DNSName         string `json:"dns_name,omitempty"`
	UDPHop          bool   `json:"udp_hop,omitempty"`
	HopReply        bool   `json:"hop_reply,omitempty"`
	RemoteNode      string `json:"remote_node,omitempty"`
	RemoteTunnel    string `json:"remote_tunnel,omitempty"`
}

func (p LinkConfig) options() linkprobe.Options {
	return linkprobe.Options{
		Interval: cmp.Or(time.Duration(p.IntervalMS)*time.Millisecond, 2*time.Second),
		Timeout:  time.Duration(cmp.Or(p.TimeoutMS, 3000)) * time.Millisecond,
		Size:     cmp.Or(p.PayloadSize, 64),
		Rotate:   time.Duration(cmp.Or(p.TCPReconnectSec, 60)) * time.Second,
	}
}

func localListener(input string) (string, error) {
	_, addr, err := parseProtocol(input)
	if err != nil {
		return "", err
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", err
	}
	if host == "" || host == "0.0.0.0" {
		host = "127.0.0.1"
	} else if host == "::" {
		host = "::1"
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", errors.New("监听端口无效")
	}
	return net.JoinHostPort(host, port), nil
}

var nodeAlias = regexp.MustCompile("^[A-Z0-9_]{1,40}$")

func (c Config) validateLink() error {
	p := c.Probe
	if !p.Enabled && !p.UDPHop && !p.HopReply && p.RemoteNode == "" && p.RemoteTunnel == "" {
		return nil
	}
	if c.Mode != "" && c.Mode != "default" {
		return errors.New("链路探测仅支持普通模式隧道")
	}
	in, _, err := parseProtocol(c.Input)
	if err != nil {
		return err
	}
	out, _, err := parseProtocol(c.Output)
	if err != nil {
		return err
	}
	if p.RemoteNode != "" || p.RemoteTunnel != "" {
		if !nodeAlias.MatchString(p.RemoteNode) || strings.TrimSpace(p.RemoteTunnel) == "" {
			return errors.New("上游节点使用大写字母、数字或下划线，需同时填写上游隧道名")
		}
	}
	if p.UDPHop && (out != UDP || c.OutCryptMode != "gcm" || c.OutCryptKey == "") {
		return errors.New("UDP 单跳发送要求 UDP 出口配置 GCM 密钥")
	}
	if p.HopReply && (in != UDP || c.InDecryptMode != "gcm" || c.InDecryptKey == "") {
		return errors.New("UDP 单跳应答要求 UDP 入口配置 GCM 密钥")
	}
	if !p.Enabled {
		return nil
	}
	if _, err := localListener(c.Input); err != nil {
		return err
	}
	if p.IntervalMS != 0 && (p.IntervalMS < 100 || p.IntervalMS > 10000) || p.TimeoutMS != 0 && (p.TimeoutMS < 100 || p.TimeoutMS > 30000) || p.PayloadSize != 0 && (p.PayloadSize < 24 || p.PayloadSize > 1200) || p.TCPReconnectSec != 0 && (p.TCPReconnectSec < 10 || p.TCPReconnectSec > 3600) {
		return errors.New("间隔 100–10000 ms，超时 100–30000 ms，载荷 24–1200 字节，轮换 10–3600 秒")
	}
	if in != Socks5X && in != TCP && in != UDP {
		return errors.New("端到端探测要求 socks5x、tcp 或 udp 入口")
	}
	ext, _ := parseExtend(c.InExtend)
	if ext.FrameHeaderEnable || c.InDecryptMode != "" && c.InDecryptMode != "none" {
		return errors.New("本地探测入口须为明文且无帧头")
	}
	if in == Socks5X {
		if _, _, err := routeQualityProxy(c); err != nil {
			return err
		}
	}
	if p.SocksMember != "" && in != UDP {
		return errors.New("仅 UDP 入口可以关联 SOCKS5 成员")
	}
	if p.HTTPConnect && (in != TCP || p.EchoOnly) {
		return errors.New("HTTP CONNECT 仅适用于 TCP 入口，不能同时选择专用 Echo 转发")
	}
	if in == Socks5X || p.SocksMember != "" || p.HTTPConnect {
		a, err := netip.ParseAddrPort(p.Target)
		if err != nil || a.Port() == 0 || a.Addr().Zone() != "" {
			return errors.New("请填写出口 Echo IP:端口，IPv6 使用方括号")
		}
	} else if !p.EchoOnly || p.Target != "" {
		return errors.New("普通转发须确认最终目标为专用 Echo 服务，并留空代理目标")
	}
	if p.DNS != "" {
		a, err := netip.ParseAddrPort(p.DNS)
		if in != UDP || p.SocksMember == "" || err != nil || a.Port() == 0 || a.Addr().Zone() != "" {
			return errors.New("DNS 探测要求关联 SOCKS5 成员的 UDP 隧道和有效的 DNS IP:端口")
		}
		if _, err := dnsQuestion(p.DNSName); err != nil {
			return fmt.Errorf("DNS 查询名无效: %w", err)
		}
	}
	return nil
}

func dnsQuestion(name string) (dnsmessage.Question, error) {
	n, err := dnsmessage.NewName(strings.TrimSuffix(cmp.Or(name, "example.com"), ".") + ".")
	q := dnsmessage.Question{Name: n, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}
	if err == nil {
		_, err = (&dnsmessage.Message{Questions: []dnsmessage.Question{q}}).Pack()
	}
	return q, err
}
