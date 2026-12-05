package tun

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"math/big"

	"github.com/quic-go/quic-go"
)

type inputQUIC struct {
	listenerInput
	addr string
}

func NewInputQUIC(addr, extra string) (*inputQUIC, error) {
	if _, err := parseProtoConfig(extra, QUICConfig{}); err != nil {
		return nil, err
	}
	return &inputQUIC{addr: addr}, nil
}

func (p *inputQUIC) Run() error {
	lis, err := quic.ListenAddr(p.addr, generateTLSConfig(), nil)
	if err != nil {
		return err
	}
	p.listener = lis
	accept := func() (*quic.Conn, error) { return lis.Accept(context.Background()) }
	go acceptLoop(&p.listenerInput, accept, func(session *quic.Conn) { go p.handleSession(session) })
	return nil
}

func (p *inputQUIC) handleSession(session *quic.Conn) {
	defer session.CloseWithError(1, "quic server close session")
	for {
		stream, err := session.AcceptStream(context.Background())
		if err != nil || p.closed.Load() {
			return
		}
		go p.OnNewStream(&QUICStream{Stream: stream, localAddr: session.LocalAddr(), remoteAddr: session.RemoteAddr()})
	}
}

func generateTLSConfig() *tls.Config {
	key, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		panic(err)
	}
	template := x509.Certificate{SerialNumber: big.NewInt(1)}
	certDER, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		panic(err)
	}
	tlsCert := tls.Certificate{Certificate: [][]byte{certDER}, PrivateKey: key}
	return &tls.Config{
		Certificates: []tls.Certificate{tlsCert},
		NextProtos:   []string{"quic-stunnel"},
	}
}
