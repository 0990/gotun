package tun

import (
	"errors"
	"time"

	"github.com/0990/gotun/core"
	"github.com/0990/gotun/pkg/msg"
	"github.com/sirupsen/logrus"
)

type Frps struct {
	trafficHistory
	cfg          Config
	input        input
	worker       input
	cryptoHelper *CryptoHelper

	ctlMgr *frpsControllerManager
	StatusX
}

func NewFrps(cfg Config) (*Frps, error) {
	input, err := newInput(cfg.Input, cfg.InProtoCfg, NewCommonCounter(cfg.UUID, cfg.Input), NewCommonCounter(cfg.UUID, cfg.Input))
	if err != nil {
		return nil, err
	}

	worker, err := newInput(cfg.Output, cfg.OutProtoCfg, NewCommonCounter(cfg.UUID, cfg.Output), NewCommonCounter(cfg.UUID, cfg.Output))
	if err != nil {
		return nil, err
	}

	c, err := NewCryptoHelperWithConfig(cfg)
	if err != nil {
		return nil, err
	}

	s := &Frps{
		cfg:          cfg,
		input:        input,
		worker:       worker,
		cryptoHelper: c,
		ctlMgr:       newFrpsControllerManager(),
	}
	s.SetStatus("init")
	return s, nil
}

func (s *Frps) Run() error {
	s.trafficHistory.start(time.Now())
	if err := s.runStage("input", s.input.Run); err != nil {
		return err
	}
	s.input.SetOnNewStream(s.handleInputStream)
	if err := s.runStage("worker", s.worker.Run); err != nil {
		return err
	}
	s.worker.SetOnNewStream(s.HandlerWorkerStream)
	s.SetStatus("running")
	return nil
}

func (s *Frps) Cfg() Config {
	return s.cfg
}

func (s *Frps) HandlerWorkerStream(src core.IStream) {
	err := s.handleWorkerStream(src)
	if err != nil {
		logrus.WithError(err).Error("handleWorkerStream")
	}
}

func (s *Frps) handleWorkerStream(src core.IStream) error {
	rw, err := s.cryptoHelper.DstCrypto(src)
	if err != nil {
		return err
	}

	rawMsg, err := msg.ReadMsg(rw)
	if err != nil {
		return err
	}

	switch rawMsg.(type) {
	case *msg.Login:
		err := msg.WriteMsg(rw, &msg.LoginResp{})
		if err != nil {
			return err
		}

		ctl := NewFrpsController(rw)
		ctl.Run()
		s.ctlMgr.Set(ctl)
	case *msg.NewWorkConn:
		ctl, ok := s.ctlMgr.Get()
		if !ok {
			return errors.New("no controller")
		}
		ctl.RegisterWorker(src)
	}
	return nil
}

func (s *Frps) Close() error {
	s.input.Close()
	s.worker.Close()
	s.ctlMgr.Close()
	return nil
}

func (s *Frps) handleInputStream(src core.IStream) {
	defer src.Close()

	s.cryptoHelper.forward(src, s.openWorker, &s.trafficHistory)
}

func (s *Frps) openWorker() (core.IStream, error) {
	ctl, ok := s.ctlMgr.Get()
	if !ok {
		return nil, errors.New("no controller")
	}
	dst, err := ctl.GetWorkConn()
	if err != nil {
		return nil, err
	}
	// 通知对端开始工作后，再按业务流协议发送握手。
	rw, err := s.cryptoHelper.DstReaderWriter(dst)
	if err == nil {
		err = msg.WriteMsg(rw, &msg.StartWorkConn{})
	}
	if err != nil {
		dst.Close()
		return nil, err
	}
	return dst, nil
}

func (s *Frps) QualitySummary() QualitySummary {
	return QualitySummary{Status: QualityStatusDisabled}
}

func (s *Frps) QualityDetails() map[string]QualitySnapshot {
	return map[string]QualitySnapshot{}
}

func (s *Frps) BandwidthSummary() BandwidthSummary {
	return BandwidthSummary{Status: BandwidthStatusDisabled, LastError: "frps mode unsupported"}
}

func (s *Frps) BandwidthTest() (BandwidthSummary, error) {
	return s.BandwidthSummary(), nil
}

func (s *Frps) Probe() bool {
	return false
}
