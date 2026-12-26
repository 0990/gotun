package tun

import "sync"

type StatusX struct {
	mu     sync.RWMutex
	status string
}

func (s *StatusX) SetStatus(status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = status
}

func (s *StatusX) Status() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.status
}

// 启动各阶段沿用原有状态文字，供管理界面识别异常。
func (s *StatusX) runStage(name string, run func() error) error {
	s.SetStatus(name + " run...")
	err := run()
	if err != nil {
		s.SetStatus(name + " run:" + err.Error())
	}
	return err
}
