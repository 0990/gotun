package service

import (
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/0990/gotun/server/echo"
	"github.com/0990/gotun/server/socks5x"
	"github.com/0990/httpproxy"
	"github.com/0990/socks5"
)

// Service 内置服务实例生命周期接口
// 四种实现均持有底层可关闭句柄，Close 会释放监听端口，支持 web 端热启停。
type Service interface {
	Run() error
	Close() error
	Cfg() Config
	Status() string // running|disabled|error
}

// 实例只在启动成功后接管监听句柄，启停共用同一把锁。
type instance struct {
	cfg    Config
	start  func(Config) (io.Closer, error)
	mu     sync.Mutex
	server io.Closer
}

func NewService(cfg Config) (Service, error) {
	switch cfg.Type {
	case TypeHttpProxy:
		return newHTTPProxyService(cfg), nil
	case TypeEcho, TypeSocks5, TypeSocks5X:
		return &instance{cfg: cfg, start: startServer}, nil
	default:
		return nil, fmt.Errorf("invalid service type: %s", cfg.Type)
	}
}

func newHTTPProxyService(cfg Config) Service {
	return &instance{cfg: cfg, start: startHTTPProxy}
}

func newDisabledService(cfg Config) Service {
	cfg.Disabled = true
	return &instance{cfg: cfg}
}

func (s *instance) Cfg() Config { return s.cfg }

func (s *instance) Status() string {
	if s.start == nil {
		return "disabled"
	}
	return "running"
}

func (s *instance) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.server == nil {
		return nil
	}
	return s.server.Close()
}

func (s *instance) Run() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.start == nil {
		return nil
	}
	srv, err := s.start(s.cfg)
	if err == nil {
		s.server = srv
	}
	return err
}

func startHTTPProxy(cfg Config) (io.Closer, error) {
	srv := httpproxy.NewServer(httpproxy.Config{BindAddr: cfg.Listen, Hosts: []string{"*"}})
	// ListenAndServe 在监听成功后持续阻塞，短暂等待以捕获端口占用等启动错误。
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe() }()
	select {
	case err := <-done:
		return nil, err
	case <-time.After(200 * time.Millisecond):
		return srv, nil
	}
}

func startServer(cfg Config) (io.Closer, error) {
	if cfg.Type == TypeEcho {
		srv := echo.NewServer(cfg.Listen)
		return srv, srv.Run()
	}
	if cfg.TCPTimeout <= 0 {
		cfg.TCPTimeout = 300
	}
	if cfg.UDPTimeout <= 0 {
		cfg.UDPTimeout = 120
	}
	if cfg.Type == TypeSocks5X {
		srv, err := socks5x.NewServer(cfg.ListenPort, cfg.TCPTimeout, cfg.UDPTimeout)
		if err != nil {
			return nil, err
		}
		return srv, srv.Run()
	}
	srv, err := socks5.NewServer(socks5.ServerCfg{
		ListenPort: cfg.ListenPort, UserName: cfg.Username, Password: cfg.Password,
		TCPTimeout: cfg.TCPTimeout, UDPTimout: cfg.UDPTimeout, LogLevel: "error",
	})
	if err != nil {
		return nil, err
	}
	return srv, srv.Run()
}
