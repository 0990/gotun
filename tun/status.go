package tun

type StatusX struct {
	status string
}

func (s *StatusX) SetStatus(status string) {
	s.status = status
}

func (s *StatusX) Status() string {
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
