package tun

import (
	"time"

	"github.com/0990/gotun/internal/configfile"
)

const TUN_CONFIG_SUFFIX = ".tun"

type Config struct {
	Probe    LinkConfig `json:"probe,omitzero"`
	UUID     string     `json:"uuid"`
	Name     string     `json:"name"`
	Tags     []string   `json:"tags,omitempty"`
	Disabled bool       `json:"disabled"`
	Mode     string     `json:"mode"` //工作模式 nil|frpc|frps frpc模式下 Input为worker,配置是输出模式;frps模式下 output为worker,配置是输入模式

	Input         string `json:"input"`
	InProtoCfg    string `json:"in_proto_cfg"`
	InDecryptMode string `json:"in_decrypt_mode"`
	InDecryptKey  string `json:"in_decrypt_key"`
	InExtend      string `json:"in_extend"`

	Output       string `json:"output"`
	OutProtoCfg  string `json:"out_proto_cfg"`
	OutCryptMode string `json:"out_crypt_mode"`
	OutCryptKey  string `json:"out_crypt_key"`
	OutExtend    string `json:"out_extend"`

	CreatedAt time.Time `json:"create_at"`
}

type Extend struct {
	MuxConn           int  `json:"mux_conn,omitzero"`
	MuxMinConn        int  `json:"mux_min_conn,omitzero"`
	MuxMaxConn        int  `json:"mux_max_conn,omitzero"`
	AutoExpire        int  `json:"auto_expire"`
	FrameHeaderEnable bool `json:"frame_header_enable"`
	ProbeIntervalSec  int  `json:"probe_interval_sec"`
	ProbeTimeoutMS    int  `json:"probe_timeout_ms"`
	ProbeWindowSize   int  `json:"probe_window_size"`
}

type InProtoTCP struct {
	Head string `json:"head"` //头部字段匹配删除
}

type OutProtoTCP struct {
	Head string `json:"head"` //头部数据填充
}

type InProtoTCPMux struct {
	Head         string `json:"head"`                    //头部字段匹配删除
	NotsentLowat int    `json:"notsent_lowat,omitempty"` //TCP_NOTSENT_LOWAT（字节）：0 默认 128 KiB，负数关闭，正数自定义
}

type OutProtoTCPMux struct {
	Head         string `json:"head"`                    //头部数据填充
	NotsentLowat int    `json:"notsent_lowat,omitempty"` //TCP_NOTSENT_LOWAT（字节）：0 默认 128 KiB，负数关闭，正数自定义
}

type InProtoSocks5X struct {
	UserName   string `json:"username"`
	Password   string `json:"password"`
	TCPTimeout int32  `json:"tcp_timeout"`

	UDPAdvertisedIP   string `json:"udp_advertised_ip"`
	UDPAdvertisedPort int    `json:"udp_advertised_port"`
}

var defaultInSocks5XConfig = InProtoSocks5X{
	UserName:          "",
	Password:          "",
	TCPTimeout:        300,
	UDPAdvertisedIP:   "",
	UDPAdvertisedPort: 0,
}

type QUICConfig struct {
}

type KCPConfig struct {
	WriteDelay   bool `json:"write_delay"`
	MTU          int  `json:"mtu"`
	SndWnd       int  `json:"sndwnd"`
	RcvWnd       int  `json:"rcvwnd"`
	DataShard    int  `json:"datashard"`
	ParityShard  int  `json:"parityshard"`
	DSCP         int  `json:"dscp"`
	AckNodelay   bool `json:"acknodelay"`
	NoDelay      int  `json:"nodelay"`
	Interval     int  `json:"interval"`
	Resend       int  `json:"resend"`
	NoCongestion int  `json:"nc"`
	SockBuf      int  `json:"sockbuf"`
	StreamBuf    int  `json:"streambuf"`
}

var defaultKCPConfig = KCPConfig{
	WriteDelay:   true,
	MTU:          990,
	SndWnd:       2048,
	RcvWnd:       1024,
	DataShard:    0,
	ParityShard:  0,
	DSCP:         46,
	AckNodelay:   true,
	NoDelay:      0,
	Interval:     30,
	Resend:       0,
	NoCongestion: 0,
	SockBuf:      16777217,
	StreamBuf:    4194304,
}

type UDPConfig struct {
	Timeout int `json:"timeout"`
}

type IOConfig struct {
	Addr      string `json:"addr"`
	ProtoCfg  string `json:"proto_cfg"`
	CryptMode string `json:"crypt_mode"`
	CryptKey  string `json:"crypt_key"`
	Extend    string `json:"extend"`
}

var tunnelFiles = configfile.Store[Config]{Suffix: TUN_CONFIG_SUFFIX, Name: func(c Config) string { return c.Name }}
var routeFiles = configfile.Store[RouteConfig]{Suffix: ROUTE_CONFIG_SUFFIX, Name: func(c RouteConfig) string { return c.Name }}

func loadAllServiceFile(dir string) ([]Config, error)    { return tunnelFiles.Load(dir) }
func loadAllRouteFile(dir string) ([]RouteConfig, error) { return routeFiles.Load(dir) }
func createRouteFile(dir string, cfg RouteConfig) error  { return routeFiles.Create(dir, cfg) }
