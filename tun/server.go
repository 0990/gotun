package tun

import (
	"errors"
	"io"
	"sync"

	"github.com/0990/gotun/core"
	"github.com/sirupsen/logrus"
)

type Server struct {
	links *linkMonitor
	input input
	StatusX
	outputService
}

// 普通隧道与 frpc 共用出口、质量探测与带宽测试的生命周期。
type outputService struct {
	cfg          Config
	output       output
	cryptoHelper *CryptoHelper
	probeRunner  *FrameProbeRunner
	probeChannel *ProbeChannel
	bandwidth    *BandwidthTracker
	bandwidthMu  sync.Mutex
}

func NewServer(cfg Config) (*Server, error) {
	input, err := newInput(cfg.Input, cfg.InProtoCfg, NewUplinkCounter(cfg.Name, cfg.Input), NewDownlinkCounter(cfg.Name, cfg.Input))
	if err != nil {
		return nil, err
	}

	output, err := NewOutput(cfg.Name, cfg.Output, cfg.OutProtoCfg, cfg.OutExtend, NewDownlinkCounter(cfg.Name, cfg.Output), NewUplinkCounter(cfg.Name, cfg.Output))
	if err != nil {
		return nil, err
	}

	c, err := NewCryptoHelperWithConfig(cfg)
	if err != nil {
		return nil, err
	}

	s := &Server{input: input, outputService: newOutputService(cfg, output, c)}
	s.SetStatus("init")
	return s, nil
}

func newOutputService(cfg Config, out output, c *CryptoHelper) outputService {
	return outputService{
		cfg: cfg, output: out, cryptoHelper: c,
		bandwidth: NewBandwidthTracker(out.FrameHeaderEnabled()),
	}
}

func (s *Server) Run() error {
	if err := s.runForwarder(s.input, s.output, s.handleInputStream); err != nil {
		return err
	}
	if s.links != nil {
		if ready := s.links.mgr.linkReady; ready != nil {
			go func() {
				select {
				case <-ready:
					s.links.start()
				case <-s.links.ctx.Done():
				}
			}()
		} else {
			s.links.start()
		}
	}
	s.startProbe()
	return nil
}

func (s *StatusX) runForwarder(in input, out output, handle func(core.IStream)) error {
	if err := s.runStage("output", out.Run); err != nil {
		return err
	}
	if err := s.runStage("input", func() error {
		in.SetOnNewStream(handle)
		return in.Run()
	}); err != nil {
		return err
	}
	s.SetStatus("running")
	return nil
}

func (s *Server) Close() error {
	if s.links != nil {
		s.links.close()
	}
	s.input.Close()
	s.closeOutput()
	return nil
}

func (s *outputService) closeOutput() {
	if s.probeRunner != nil {
		s.probeRunner.Close()
	}
	if s.probeChannel != nil {
		s.probeChannel.Close()
	}
	s.output.Close()
}

func (s *outputService) Cfg() Config {
	return s.cfg
}

func (s *outputService) handleInputStream(src core.IStream) {
	defer src.Close()
	s.cryptoHelper.forward(src, s.openStream)
}

func (s *outputService) openStream() (core.IStream, *CryptoHelper, error) {
	dst, err := s.output.GetStream()
	return dst, s.cryptoHelper, err
}

// 控制流在本端终止，只有业务流需要拨号。路由顺延时，出口和加密配置必须来自同一成员。
func (c *CryptoHelper) forward(src core.IStream, open func() (core.IStream, *CryptoHelper, error)) {
	srcStream, role, err := c.WrapSrcWithRole(src)
	if err != nil {
		logrus.WithError(err).Error("封装入口流失败")
		return
	}
	if role != streamRoleBusiness {
		frame, ok := srcStream.(*FrameStream)
		if !ok {
			logrus.Error("控制流需要帧头")
			return
		}
		if role == streamRoleProbe {
			if err := frame.ServeControlLoop(); err != nil && !errors.Is(err, io.EOF) {
				logrus.WithError(err).Debug("处理探测流失败")
			}
		} else if err := ServeBandwidthLoop(frame); err != nil {
			logrus.WithError(err).Debug("处理测速流失败")
		}
		return
	}
	dst, helper, err := open()
	if err != nil {
		logrus.WithError(err).Error("打开出口流失败")
		return
	}
	defer dst.Close()
	if helper == nil {
		helper = c
	}
	dstStream, err := helper.WrapDst(dst)
	if err != nil {
		logrus.WithError(err).Error("封装出口流失败")
		return
	}
	c.PipePrepared(dstStream, srcStream)
}

func (s *outputService) QualitySummary() QualitySummary {
	return s.output.QualitySummary()
}

func (s *outputService) QualityDetails() map[string]QualitySnapshot {
	return map[string]QualitySnapshot{
		"output": s.output.QualitySnapshot(),
	}
}

func (s *outputService) BandwidthSummary() BandwidthSummary {
	return s.bandwidth.Summary()
}

func (s *outputService) BandwidthTest() (BandwidthSummary, error) {
	s.bandwidthMu.Lock()
	defer s.bandwidthMu.Unlock()

	if !s.output.FrameHeaderEnabled() {
		return s.bandwidth.DisabledSummary("frame_header_enable disabled"), nil
	}

	summary, err := RunBandwidthTest(s.output, s.cryptoHelper)
	if err != nil {
		return s.bandwidth.ErrorSummary(err), err
	}
	s.bandwidth.Store(summary)
	return summary, nil
}

func (s *outputService) startProbe() {
	if !s.output.FrameHeaderEnabled() {
		return
	}
	s.probeChannel = NewProbeChannel(s.output, s.cryptoHelper)
	s.probeChannel.Run()
	s.probeRunner = NewFrameProbeRunner(s.probeChannel, outputTracker(s.output), s.output.ProbeConfig())
	s.probeRunner.Run()
}

func (s *outputService) Probe() bool {
	if s.probeRunner == nil {
		return false
	}
	return s.probeRunner.TriggerProbe()
}
