package tun

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	routeProbeResults = promauto.NewCounterVec(prometheus.CounterOpts{
		Namespace: "gotun",
		Subsystem: "route_probe",
		Name:      "results_total",
		Help:      "Total completed full-path probes by result.",
	}, []string{"route", "service", "result"})

	routeProbeDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: "gotun",
		Subsystem: "route_probe",
		Name:      "duration_seconds",
		Help:      "Duration of successful full-path download probes in seconds.",
		Buckets:   []float64{0.05, 0.1, 0.25, 0.5, 1, 1.5, 2, 3, 5, 10, 20, 30},
	}, []string{"route", "service"})
)

func recordRouteProbeMetrics(route, service, result string, duration time.Duration) {
	// 先注册所有结果，便于 Prometheus 观察从零开始的首次失败或变慢。
	for _, status := range [...]string{routeProbeNormal, routeProbeSlow, routeProbeFailed, routeProbeCommon} {
		routeProbeResults.WithLabelValues(route, service, status)
	}
	routeProbeResults.WithLabelValues(route, service, result).Inc()
	latency := routeProbeDuration.WithLabelValues(route, service)
	if result == routeProbeNormal || result == routeProbeSlow {
		latency.Observe(duration.Seconds())
	}
}
