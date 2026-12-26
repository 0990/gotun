package route

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/0990/gotun/tun"
)

type parsedRouteSSE struct {
	name string
	data string
}

func readRouteSSE(t *testing.T, reader *bufio.Reader) parsedRouteSSE {
	t.Helper()
	var ev parsedRouteSSE
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("读取路由 SSE 流失败: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if ev.name != "" || ev.data != "" {
				return ev
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "event: ") {
			ev.name = strings.TrimPrefix(line, "event: ")
		} else if strings.HasPrefix(line, "data: ") {
			ev.data = strings.TrimPrefix(line, "data: ")
		}
	}
}

func TestRouteStreamSnapshotAndChanges(t *testing.T) {
	mgr := tun.NewManager(t.TempDir())
	if err := mgr.OpenProbeHistory(); err != nil {
		t.Fatalf("open probe history: %v", err)
	}
	t.Cleanup(func() { _ = mgr.CloseProbeHistory() })

	memberCfg := tun.Config{
		Name:   "route-sse-m1",
		Input:  "tcp@" + reserveTCPAddr(t),
		Output: "tcp@127.0.0.1:1",
	}
	if err := mgr.AddService(memberCfg, true); err != nil {
		t.Fatalf("add member: %v", err)
	}
	t.Cleanup(func() {
		if svc, ok := mgr.GetService(memberCfg.Name); ok {
			_ = svc.Close()
		}
	})

	routeCfg := tun.RouteConfig{
		Name:     "route-sse-1",
		Disabled: true,
		Mode:     tun.RouteModeInput,
		Listen:   reserveTCPAddr(t),
		Members:  []string{memberCfg.Name},
	}
	if err := mgr.AddRoute(routeCfg, false); err != nil {
		t.Fatalf("add route: %v", err)
	}
	t.Cleanup(func() {
		if svc, ok := mgr.GetRoute(routeCfg.Name); ok {
			_ = svc.Close()
		}
	})

	srv := httptest.NewServer(newStreamHandler(mgr, "v-route", 50*time.Millisecond, 500*time.Millisecond, time.Minute))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect route stream: %v", err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	first := readRouteSSE(t, reader)
	if first.name != "snapshot" {
		t.Fatalf("首帧事件 = %q, want snapshot", first.name)
	}
	var snap routeSnapshotPayload
	if err := json.Unmarshal([]byte(first.data), &snap); err != nil {
		t.Fatalf("解析 snapshot 失败: %v", err)
	}
	if snap.Version != "v-route" || snap.Routes.Pagination.TotalNums != 1 || len(snap.TunnelOptions) != 1 {
		t.Fatalf("snapshot 数据异常: %+v", snap)
	}

	if err := mgr.SetRouteDisabled(routeCfg.Name, false); err != nil {
		t.Fatalf("enable route: %v", err)
	}

	for {
		ev := readRouteSSE(t, reader)
		if ev.name != "routes" {
			continue
		}
		var payload struct {
			List []struct {
				Name     string `json:"name"`
				Disabled bool   `json:"disabled"`
			} `json:"list"`
		}
		if err := json.Unmarshal([]byte(ev.data), &payload); err != nil {
			t.Fatalf("解析 routes 事件失败: %v", err)
		}
		if len(payload.List) == 1 && payload.List[0].Name == routeCfg.Name && !payload.List[0].Disabled {
			break
		}
	}
}
