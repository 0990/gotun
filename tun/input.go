package tun

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync/atomic"
	"time"

	"github.com/0990/gotun/core"
	"github.com/0990/gotun/pkg/stats"
	"github.com/sirupsen/logrus"
)

type input interface {
	Run() error
	Close() error
	SetOnNewStream(func(stream core.IStream))
}

func newInput(name, input, config string, readCounter, writeCounter stats.Counter) (input, error) {
	proto, addr, err := parseProtocol(input)
	if err != nil {
		return nil, err
	}
	switch proto {
	case TCP:
		return NewInputTCP(addr, config, readCounter, writeCounter)
	case TcpMux:
		in, err := NewInputTcpMux(addr, config, readCounter, writeCounter)
		if err != nil {
			return nil, err
		}
		in.name = name
		return in, nil
	case UDP:
		return NewInputUDP(addr, config, readCounter, writeCounter)
	case QUIC:
		return NewInputQUIC(addr, config)
	case KCP:
		return NewInputKCP(addr, config)
	case KcpMux:
		return NewInputKCPMux(addr, config)
	case KCPX:
		return NewInputKCPX(addr, config)
	case KCPXMux:
		return NewInputKCPXMux(addr, config)
	case Socks5X:
		return NewInputSocks5X(addr, config, readCounter, writeCounter)
	default:
		return nil, errors.New("unknown protocol")
	}
}

type inputBase struct {
	newStream func(stream core.IStream)
	newConn   func(conn net.Conn)
}

func (i *inputBase) SetOnNewConn(f func(conn net.Conn)) {
	i.newConn = f
}

func (i *inputBase) SetOnNewStream(f func(stream core.IStream)) {
	i.newStream = f
}

func (i *inputBase) OnNewStream(stream core.IStream) {
	if i.newStream != nil {
		i.newStream(stream)
	}
}

// 仅空配置使用默认值，部分 JSON 配置中的缺省字段保留零值。
func parseProtoConfig[T any](raw string, defaults T) (T, error) {
	if raw == "" {
		return defaults, nil
	}
	var cfg T
	err := json.Unmarshal([]byte(raw), &cfg)
	return cfg, err
}

type listenerInput struct {
	inputBase
	listener io.Closer
	closed   atomic.Bool
}

func (p *listenerInput) Close() error {
	p.closed.Store(true)
	if p.listener == nil {
		return nil
	}
	return p.listener.Close()
}

// 不同监听器返回的连接类型不同，统一处理临时错误退避。连接配置完成后由各协议并发分发。
func acceptLoop[T any](p *listenerInput, accept func() (T, error), handle func(T)) {
	var delay time.Duration
	for {
		conn, err := accept()
		if err == nil {
			handle(conn)
			continue
		}
		if p.closed.Load() || !retryNetworkError(err, &delay) {
			return
		}
	}
}

func retryNetworkError(err error, delay *time.Duration) bool {
	logrus.WithError(err).Error("接收连接或数据失败")
	if op, ok := err.(*net.OpError); !ok || !op.Temporary() {
		return false
	}
	*delay = min(time.Second, max(5*time.Millisecond, 2*(*delay)))
	logrus.WithError(err).Errorf("临时网络错误，%v 后重试", *delay)
	time.Sleep(*delay)
	return true
}
