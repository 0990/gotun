package tun

import (
	"sync/atomic"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

func byteCounter(name, help string) *prometheus.CounterVec {
	return promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "gotun", Subsystem: "conn", Name: name, Help: help,
	}, []string{"name", "io"})
}

var (
	connBytesUplinkTotal   = byteCounter("bytes_uplink_total", "Total bytes uplink from connections")
	connBytesDownlinkTotal = byteCounter("bytes_downlink_total", "Total bytes downlink to connections")
	connBytesCommonTotal   = byteCounter("bytes_common_total", "Total bytes common to connections")
)

type trafficCounter struct {
	name, io string
	value    atomic.Int64
}

func (p *trafficCounter) Value() int64 { return p.value.Load() }

func (p *trafficCounter) add(metric *prometheus.CounterVec, v int64) int64 {
	metric.WithLabelValues(p.name, p.io).Add(float64(v))
	return p.value.Add(v)
}

type UplinkCounter struct{ trafficCounter }

func NewUplinkCounter(name, io string) *UplinkCounter {
	return &UplinkCounter{trafficCounter{name: name, io: io}}
}

func (p *UplinkCounter) Add(v int64) int64 {
	return p.add(connBytesUplinkTotal, v)
}

type DownlinkCounter struct{ trafficCounter }

func NewDownlinkCounter(name, io string) *DownlinkCounter {
	return &DownlinkCounter{trafficCounter{name: name, io: io}}
}

func (p *DownlinkCounter) Add(v int64) int64 {
	return p.add(connBytesDownlinkTotal, v)
}

type CommonCounter struct{ trafficCounter }

func NewCommonCounter(name, io string) *CommonCounter {
	return &CommonCounter{trafficCounter{name: name, io: io}}
}

func (p *CommonCounter) Add(v int64) int64 {
	return p.add(connBytesCommonTotal, v)
}
