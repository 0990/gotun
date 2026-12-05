package tun

import (
	"io"
	"net"
	"time"

	"github.com/0990/gotun/core"
	"github.com/0990/gotun/pkg/pool"
	"github.com/0990/gotun/pkg/stats"
)

type inputUDP struct {
	hopKey string
	inputBase

	addr         string
	cfg          UDPConfig
	conn         net.PacketConn
	readCounter  stats.Counter
	writeCounter stats.Counter
}

// defaultUDPTimeout 是未配置 in_proto_cfg 时 UDP 会话的默认空闲超时（秒），
// 与管理后台前端默认值保持一致。timeout 为 0 会导致 UDPWorker.Read 立即失败，
// 数据根本无法转发。
const defaultUDPTimeout = 90

func NewInputUDP(addr string, extra string, readCounter, writeCounter stats.Counter) (*inputUDP, error) {
	cfg, err := parseProtoConfig(extra, UDPConfig{})
	if err != nil {
		return nil, err
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultUDPTimeout
	}

	return &inputUDP{
		addr:         addr,
		cfg:          cfg,
		readCounter:  readCounter,
		writeCounter: writeCounter,
	}, nil
}

func (p *inputUDP) Run() error {
	conn, err := net.ListenPacket("udp", p.addr)
	if err != nil {
		return err
	}

	p.conn = &StatsPacketConn{
		PacketConn:   conn,
		readCounter:  p.readCounter,
		writeCounter: p.writeCounter,
	}
	go p.serve()
	return nil
}

func (p *inputUDP) Close() error {
	if p.conn == nil {
		return nil
	}
	return p.conn.Close()
}

// send: client->relayer->sender->remote
// receive: client<-relayer<-sender<-remote
func (p *inputUDP) serve() {
	relayer := p.conn
	timeout := time.Duration(p.cfg.Timeout) * time.Second
	var tempDelay time.Duration
	var workers WorkerMap
	for {
		buf := pool.GetBuf(core.MaxSegmentSize)
		n, srcAddr, err := relayer.ReadFrom(buf)
		if err != nil {
			if retryNetworkError(err, &tempDelay) {
				continue
			}
			return
		}

		if p.hopKey != "" && hopReply(buf[:n], p.hopKey, time.Now()) {
			_, _ = relayer.WriteTo(buf[:n], srcAddr)
			pool.PutBuf(buf)
			continue
		}
		id := srcAddr.String()

		data := buf[0:n]

		worker := &UDPWorker{
			timeout:  timeout,
			srcAddr:  srcAddr,
			relayer:  relayer,
			bReaders: make(chan io.Reader, 100),
			onClear: func() {
				workers.Del(id)
			},
		}

		w, load := workers.LoadOrStore(id, worker)
		if !load {
			go p.OnNewStream(w)
		}

		w.insert(data)

		w.Logger().WithField("len", len(data)).Debug("client udp")
	}
}
