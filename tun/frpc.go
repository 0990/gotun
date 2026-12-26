package tun

import (
	"errors"
	"time"

	"github.com/0990/gotun/core"
	"github.com/0990/gotun/pkg/msg"
	"github.com/sirupsen/logrus"
)

const FrpWorkerCount = 10

type Frpc struct {
	StatusX
	outputService
	worker output
	ctl    *frpcController
}

func NewFrpc(cfg Config) (*Frpc, error) {
	worker, err := NewOutput(cfg.Name, cfg.Input, cfg.InProtoCfg, cfg.InExtend, NewCommonCounter(cfg.UUID, cfg.Input), NewCommonCounter(cfg.UUID, cfg.Input))
	if err != nil {
		return nil, err
	}

	output, err := NewOutput(cfg.Name, cfg.Output, cfg.OutProtoCfg, cfg.OutExtend, NewCommonCounter(cfg.UUID, cfg.Output), NewCommonCounter(cfg.UUID, cfg.Output))
	if err != nil {
		return nil, err
	}

	c, err := NewCryptoHelperWithConfig(cfg)
	if err != nil {
		return nil, err
	}

	s := &Frpc{worker: worker, outputService: newOutputService(cfg, output, c)}
	s.SetStatus("init")
	s.ctl = newFrpcController(worker.GetStream, s.startWorker, c.SrcCrypto)
	return s, nil
}

func (s *Frpc) Run() error {
	if err := s.runStage("worker", s.worker.Run); err != nil {
		return err
	}
	if err := s.runStage("output", s.output.Run); err != nil {
		_ = s.worker.Close()
		return err
	}
	s.SetStatus("ctx run...")
	s.trafficHistory.start(time.Now())
	s.ctl.Run(s.SetStatus)
	s.SetStatus("running")
	s.startProbe()
	return nil
}

func (s *Frpc) Close() error {
	s.worker.Close()
	s.closeOutput()
	s.ctl.Close()
	return nil
}

func (s *Frpc) handleWorkerStream(src core.IStream) {
	defer src.Close()
	if err := s.sayHelloAndWait(src); err != nil {
		logrus.WithError(err).Error("准备工作连接失败")
		return
	}
	s.cryptoHelper.forward(src, s.output.GetStream, &s.trafficHistory)
}

func (s *Frpc) sayHelloAndWait(src core.IStream) error {
	rw, err := s.cryptoHelper.SrcReaderWriter(src)
	if err != nil {
		return err
	}

	//udp模式下，没有发送数据，对端并不会创建stream，所以这里需要发送一个数据包
	err = msg.WriteMsg(rw, &msg.NewWorkConn{})
	if err != nil {
		return err
	}

	rawMsg, err := msg.ReadMsg(rw)
	if err != nil {
		return err
	}

	_, ok := rawMsg.(*msg.StartWorkConn)
	if !ok {
		return errors.New("not StartWorkConn")
	}

	return nil
}

func (s *Frpc) startWorker(count int32) error {
	for i := 0; i < int(count); i++ {
		stream, err := s.worker.GetStream()
		if err != nil {
			return err
		}
		go s.handleWorkerStream(stream)
	}
	return nil
}
