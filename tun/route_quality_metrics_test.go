package tun

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func TestRouteProbeMetrics(t *testing.T) {
	m := NewManager(t.TempDir())
	m.services["甲"] = aliveSvc("甲")
	m.services["乙"] = aliveSvc("乙")
	m.services["停用"] = NewDisabledService(Config{Name: "停用", Disabled: true})
	q := newRouteQualityMonitor(RouteConfig{Name: t.Name(), Members: []string{"甲", "乙", "停用"}}, m, &routeSwitchLog{})
	t.Cleanup(q.close)
	other := newRouteQualityMonitor(RouteConfig{Name: t.Name() + "Other", Members: []string{"甲"}}, m, &routeSwitchLog{})
	t.Cleanup(other.close)

	results := map[string]string{"甲": routeProbeNormal, "乙": routeProbeSlow}
	probe := func(_ context.Context, cfg Config, _ RouteQualityConfig) routeProbeResult {
		return routeProbeResult{status: results[cfg.Name], duration: 2500 * time.Millisecond}
	}
	q.probe = probe
	other.probe = probe
	q.round()
	other.round()
	results["甲"] = routeProbeFailed
	q.round()
	results["乙"] = routeProbeFailed
	q.round()

	scrape := func() string {
		w := httptest.NewRecorder()
		promhttp.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		if w.Code != 200 {
			t.Fatalf("抓取指标失败：%d", w.Code)
		}
		return w.Body.String()
	}
	body := scrape()
	for _, line := range []string{
		`gotun_route_probe_results_total{result="normal",route="TestRouteProbeMetrics",service="甲"} 1`,
		`gotun_route_probe_results_total{result="slow",route="TestRouteProbeMetrics",service="甲"} 0`,
		`gotun_route_probe_results_total{result="failed",route="TestRouteProbeMetrics",service="甲"} 1`,
		`gotun_route_probe_results_total{result="common_failure",route="TestRouteProbeMetrics",service="甲"} 1`,
		`gotun_route_probe_results_total{result="slow",route="TestRouteProbeMetrics",service="乙"} 2`,
		`gotun_route_probe_duration_seconds_sum{route="TestRouteProbeMetrics",service="甲"} 2.5`,
		`gotun_route_probe_duration_seconds_count{route="TestRouteProbeMetrics",service="甲"} 1`,
	} {
		if !strings.Contains(body, line+"\n") {
			t.Errorf("缺少指标：%s", line)
		}
	}
	if strings.Contains(body, `route="TestRouteProbeMetrics",service="停用"`) {
		t.Error("停用成员不应计入探测指标")
	}
	q.close()
	q.round()
	body = scrape()
	if strings.Contains(body, `route="TestRouteProbeMetrics"`) || !strings.Contains(body, `route="TestRouteProbeMetricsOther"`) {
		t.Error("关闭入口应只清理该入口的指标")
	}
}
