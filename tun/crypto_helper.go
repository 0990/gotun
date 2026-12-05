package tun

import (
	"crypto/cipher"
	"errors"
	"io"
	"time"

	"github.com/0990/gotun/core"
	"github.com/0990/gotun/pkg/crypto"
	"github.com/0990/gotun/pkg/util"
	"github.com/sirupsen/logrus"
)

type CryptoHelper struct {
	srcMode, dstMode crypto.Mode
	srcAead, dstAead cipher.AEAD
	srcExtend        Extend
	dstExtend        Extend
}

func NewCryptoHelperWithConfig(config Config) (*CryptoHelper, error) {
	srcExtend, _ := parseExtend(config.InExtend)
	dstExtend, _ := parseExtend(config.OutExtend)
	return NewCryptoHelper(config.InDecryptMode, config.InDecryptKey, config.OutCryptMode, config.OutCryptKey, srcExtend, dstExtend)
}

func NewCryptoHelper(inDecryptMode, inDecryptKey, outDecryptMode, outDecryptKey string, srcExtend, dstExtend Extend) (*CryptoHelper, error) {
	srcMode, err := crypto.ToMode(inDecryptMode)
	if err != nil {
		return nil, err
	}
	dstMode, err := crypto.ToMode(outDecryptMode)
	if err != nil {
		return nil, err
	}

	srcAead, err := util.CreateAesGcmAead(util.StringToAesKey(inDecryptKey, 32))
	if err != nil {
		return nil, err
	}

	dstAead, err := util.CreateAesGcmAead(util.StringToAesKey(outDecryptKey, 32))
	if err != nil {
		return nil, err
	}

	return &CryptoHelper{
		srcMode:   srcMode,
		dstMode:   dstMode,
		srcAead:   srcAead,
		dstAead:   dstAead,
		srcExtend: srcExtend,
		dstExtend: dstExtend,
	}, nil
}

func (c *CryptoHelper) Pipe(dst, src core.IStream) {
	srcWrapped, _, err := c.WrapSrcWithRole(src)
	if err != nil {
		return
	}
	dstWrapped, err := c.WrapDst(dst)
	if err != nil {
		return
	}
	c.PipePrepared(dstWrapped, srcWrapped)
}

func (c *CryptoHelper) PipePrepared(dst, src core.IStream) {
	id := util.TraceID(4)
	log := logrus.WithFields(logrus.Fields{
		"inLocal":   src.LocalAddr(),
		"inRemote":  src.RemoteAddr(),
		"in":        src.ID(),
		"outLocal":  dst.LocalAddr(),
		"outRemote": dst.RemoteAddr(),
		"out":       dst.ID(),
		"id":        id,
	})

	now := time.Now()
	log.Debug("stream opened")
	closeReason := "eof"
	defer func() {
		log.WithFields(logrus.Fields{
			"duration": int(time.Since(now).Seconds()),
			"reason":   closeReason,
		}).Debug("stream closed")
	}()

	if err := c.pipePrepared(dst, src, id); err != nil && !errors.Is(err, io.EOF) {
		closeReason = err.Error()
	}
}

func (c *CryptoHelper) pipePrepared(dst, src core.IStream, id string) error {
	if h, ok := findCustomCopy(src); ok {
		return h.CustomCopy(src, dst, id)
	}

	return core.Pipe(src, dst, time.Second*300)
}

func findCustomCopy(stream core.IStream) (CustomCopy, bool) {
	switch s := stream.(type) {
	case *FrameStream:
		return findCustomCopy(s.stream)
	case *CryptoStream:
		return findCustomCopy(s.stream)
	default:
		h, ok := stream.(CustomCopy)
		return h, ok
	}
}

func (c *CryptoHelper) SrcReaderWriter(rw io.ReadWriter) (io.ReadWriter, error) {
	return crypto.NewReaderWriter(rw, c.srcMode, c.srcAead)
}

func (c *CryptoHelper) DstReaderWriter(rw io.ReadWriter) (io.ReadWriter, error) {
	return crypto.NewReaderWriter(rw, c.dstMode, c.dstAead)
}

// 包装层只重写读写，地址、流标识、截止时间和关闭操作委托给底层流。
type stream = core.IStream

type CryptoStream struct {
	stream
	rw io.ReadWriter
}

func (p *CryptoStream) Read(b []byte) (int, error) {
	return p.rw.Read(b)
}

func (p *CryptoStream) Write(b []byte) (int, error) {
	return p.rw.Write(b)
}

func wrapCrypto(s core.IStream, mode crypto.Mode, aead cipher.AEAD) (core.IStream, error) {
	rw, err := crypto.NewReaderWriter(s, mode, aead)
	if err != nil {
		return nil, err
	}
	return &CryptoStream{stream: s, rw: rw}, nil
}

func (c *CryptoHelper) SrcCrypto(s core.IStream) (core.IStream, error) {
	return wrapCrypto(s, c.srcMode, c.srcAead)
}

func (c *CryptoHelper) DstCrypto(s core.IStream) (core.IStream, error) {
	return wrapCrypto(s, c.dstMode, c.dstAead)
}

func (c *CryptoHelper) WrapSrc(s core.IStream) (core.IStream, error) {
	stream, _, err := c.WrapSrcWithRole(s)
	return stream, err
}

func (c *CryptoHelper) WrapSrcWithRole(s core.IStream) (core.IStream, streamRole, error) {
	stream, err := c.SrcCrypto(s)
	if err != nil {
		return nil, streamRoleBusiness, err
	}
	if !c.srcExtend.FrameHeaderEnable {
		return stream, streamRoleBusiness, nil
	}
	role, err := readStreamHandshake(stream)
	if err != nil {
		return nil, streamRoleBusiness, err
	}
	return NewFrameStream(stream, role), role, nil
}

func (c *CryptoHelper) WrapDst(s core.IStream) (core.IStream, error) {
	return c.wrapDstWithRole(s, streamRoleBusiness)
}

func (c *CryptoHelper) WrapProbeDst(s core.IStream) (core.IStream, error) {
	return c.wrapDstWithRole(s, streamRoleProbe)
}

func (c *CryptoHelper) WrapBandwidthDst(s core.IStream) (core.IStream, error) {
	return c.wrapDstWithRole(s, streamRoleBandwidth)
}

func (c *CryptoHelper) wrapDstWithRole(s core.IStream, role streamRole) (core.IStream, error) {
	stream, err := c.DstCrypto(s)
	if err != nil {
		return nil, err
	}
	if !c.dstExtend.FrameHeaderEnable {
		return stream, nil
	}
	if err := writeStreamHandshake(stream, role); err != nil {
		return nil, err
	}
	return NewFrameStream(stream, role), nil
}

func (c *CryptoHelper) SrcFrameEnabled() bool {
	return c.srcExtend.FrameHeaderEnable
}

func (c *CryptoHelper) DstFrameEnabled() bool {
	return c.dstExtend.FrameHeaderEnable
}

func (c *CryptoHelper) DstProbeConfig() Extend {
	return c.dstExtend
}
