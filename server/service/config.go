package service

import (
	"time"

	"github.com/0990/gotun/internal/configfile"
)

// SERVICE_CONFIG_SUFFIX 内置服务实例配置文件后缀，每个实例一个文件，存放于 tunnel 目录
const SERVICE_CONFIG_SUFFIX = ".service"

// 内置服务类型
const (
	TypeEcho      = "echo"           // echo 测试服务
	TypeHttpProxy = "http_proxy"     // http 代理服务
	TypeSocks5    = "socks5_server"  // 标准 socks5 服务
	TypeSocks5X   = "socks5x_server" // socks5x 服务（自定义协议）
)

// Config 内置服务实例配置
type Config struct {
	UUID      string    `json:"uuid"`
	Name      string    `json:"name"`
	Type      string    `json:"type"` // echo|http_proxy|socks5_server|socks5x_server
	Disabled  bool      `json:"disabled"`
	CreatedAt time.Time `json:"create_at"`

	Listen     string `json:"listen"`             // echo / http_proxy 监听地址，如 0.0.0.0:8081
	ListenPort int    `json:"listen_port"`        // socks5 / socks5x 监听端口
	TCPTimeout int    `json:"tcp_timeout"`        // socks5 / socks5x tcp 超时（秒）
	UDPTimeout int    `json:"udp_timeout"`        // socks5 / socks5x udp 超时（秒）
	Username   string `json:"username,omitempty"` // socks5 可选认证账号
	Password   string `json:"password,omitempty"` // socks5 可选认证密码
}

var serviceFiles = configfile.Store[Config]{Suffix: SERVICE_CONFIG_SUFFIX, Name: func(c Config) string { return c.Name }}
