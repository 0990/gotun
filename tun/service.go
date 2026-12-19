package tun

import (
	"fmt"
	"slices"
	"sync"
)

type Service interface {
	Run() error
	Close() error
	Cfg() Config
	Status() string
	QualitySummary() QualitySummary
	QualityDetails() map[string]QualitySnapshot
	BandwidthSummary() BandwidthSummary
	BandwidthTest() (BandwidthSummary, error)
	Probe() bool
}

func NewService(cfg Config) (Service, error) {
	switch cfg.Mode {
	case "", "default":
		return NewServer(cfg)
	case "frpc":
		return NewFrpc(cfg)
	case "frps":
		return NewFrps(cfg)
	default:
		return nil, fmt.Errorf("invalid mode: %s", cfg.Mode)
	}
}

// 运行期间仅标签可原地修改。读取配置时复制标签，避免调用方修改共享切片。
type serviceConfig struct {
	mu  sync.RWMutex
	cfg Config
}

func (s *serviceConfig) Cfg() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cfg := s.cfg
	cfg.Tags = slices.Clone(cfg.Tags)
	return cfg
}

func (s *serviceConfig) setTags(tags []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.Tags = tags
}

type disabledService struct {
	serviceConfig
}

func NewDisabledService(cfg Config) Service {
	cfg.Disabled = true
	return &disabledService{serviceConfig{cfg: cfg}}
}

func (s *disabledService) Run() error {
	return nil
}

func (s *disabledService) Close() error {
	return nil
}

func (s *disabledService) Status() string {
	return "disabled"
}

func (s *disabledService) QualitySummary() QualitySummary {
	return QualitySummary{Status: QualityStatusDisabled, LastError: "tunnel disabled"}
}

func (s *disabledService) QualityDetails() map[string]QualitySnapshot {
	return map[string]QualitySnapshot{}
}

func (s *disabledService) BandwidthSummary() BandwidthSummary {
	return BandwidthSummary{Status: BandwidthStatusDisabled, LastError: "tunnel disabled"}
}

func (s *disabledService) BandwidthTest() (BandwidthSummary, error) {
	return s.BandwidthSummary(), nil
}

func (s *disabledService) Probe() bool {
	return false
}
