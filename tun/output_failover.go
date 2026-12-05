package tun

import (
	"errors"

	"github.com/0990/gotun/core"
)

// failoverOutput 出口模式的组合输出：实现现有 output 接口，
// 自身不持有 socket，把每次取流委托给按优先级+健康选中的 member 的 output。
type failoverOutput struct {
	name     string
	selector *routeSelector
}

func newFailoverOutput(name string, selector *routeSelector) *failoverOutput {
	return &failoverOutput{name: name, selector: selector}
}

// 选址和取流只执行一次，失败时将流和加密助手一起切换到下一个成员。
func (f *failoverOutput) dial(open func(output) (core.IStream, error), unsupported string) (core.IStream, *CryptoHelper, error) {
	var lastErr error
	for _, svc := range f.selector.candidates() {
		srv, ok := svc.(*Server)
		if !ok {
			lastErr = errors.New(unsupported + svc.Cfg().Name)
			continue
		}
		stream, err := open(srv.output)
		if err == nil {
			return stream, srv.cryptoHelper, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("没有可用的 member（全部禁用/未运行/健康为 down）")
	}
	return nil, nil, lastErr
}

func (f *failoverOutput) getStream(open func(output) (core.IStream, error)) (core.IStream, error) {
	stream, _, err := f.dial(open, "member 无 output 可拨号: ")
	return stream, err
}

func (f *failoverOutput) Run() error   { return nil }
func (f *failoverOutput) Close() error { return nil }

func (f *failoverOutput) GetStreamWithCrypto() (core.IStream, *CryptoHelper, error) {
	return f.dial(output.GetStream, "member 非 Server 类型，无 output 可拨号: ")
}

func (f *failoverOutput) GetStream() (core.IStream, error) {
	return f.getStream(output.GetStream)
}

func (f *failoverOutput) GetProbeStream() (core.IStream, error) {
	return f.getStream(output.GetProbeStream)
}

func (f *failoverOutput) GetBandwidthStream() (core.IStream, error) {
	return f.getStream(output.GetBandwidthStream)
}

// QualitySummary 报告当前首选 member 的健康；无可用 member 时报 down
func (f *failoverOutput) QualitySummary() QualitySummary {
	for _, svc := range f.selector.candidates() {
		return svc.QualitySummary()
	}
	return QualitySummary{Status: QualityStatusDown, LastError: "no available member"}
}

// QualitySnapshot 报告当前首选 member 的快照；无可用 member 时报 down
func (f *failoverOutput) QualitySnapshot() QualitySnapshot {
	for _, svc := range f.selector.candidates() {
		if srv, ok := svc.(*Server); ok {
			return srv.output.QualitySnapshot()
		}
	}
	return QualitySnapshot{Status: QualityStatusDown}
}

// FrameHeaderEnabled 当前首选 member 是否开启帧头（决定探测/带宽测试是否可用）
func (f *failoverOutput) FrameHeaderEnabled() bool {
	for _, svc := range f.selector.candidates() {
		if srv, ok := svc.(*Server); ok {
			return srv.output.FrameHeaderEnabled()
		}
	}
	return false
}

// ProbeConfig 返回当前首选 member 的探测配置
func (f *failoverOutput) ProbeConfig() Extend {
	for _, svc := range f.selector.candidates() {
		if srv, ok := svc.(*Server); ok {
			return srv.output.ProbeConfig()
		}
	}
	return Extend{}
}
