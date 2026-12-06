package route

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/0990/gotun/tun"
)

func TestEntryProbeOverviewResponse(t *testing.T) {
	mgr := tun.NewManager(t.TempDir())
	if err := mgr.OpenProbeHistory(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = mgr.CloseProbeHistory() })
	if err := mgr.AddService(tun.Config{Name: "member", Disabled: true, Input: "socks5x@127.0.0.1:0"}, false); err != nil {
		t.Fatal(err)
	}
	if err := mgr.AddRoute(tun.RouteConfig{
		UUID: "entry-id", Name: "测试入口", Mode: tun.RouteModeInput, Disabled: true,
		Listen: "127.0.0.1:0", Members: []string{"member"},
	}, false); err != nil {
		t.Fatal(err)
	}
	svc, _ := mgr.GetRoute("测试入口")
	t.Cleanup(func() { _ = svc.Close() })

	res := httptest.NewRecorder()
	ProbeOverview(mgr)(res, httptest.NewRequest(http.MethodGet, "/api/route_input/probe_overview", nil))
	var response struct {
		Code int                    `json:"code"`
		Data tun.RouteProbeOverview `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &response); err != nil || response.Code != http.StatusOK {
		t.Fatalf("入口探测接口返回异常：%v %s", err, res.Body.String())
	}
	if res.Header().Get("Cache-Control") != "no-store" || response.Data.StepMS != 10000 || response.Data.UntilMS-response.Data.SinceMS != 600000 {
		t.Fatalf("入口探测接口时间或缓存头异常：%+v %+v", response.Data, res.Header())
	}
	entry := response.Data.Entries["entry-id"]
	if entry == nil || entry.Current != "" || entry.Segments == nil || entry.Switches == nil || entry.Echo == nil || entry.Frame == nil || entry.Route == nil {
		t.Fatalf("空入口应返回空数组结构：%s", res.Body.String())
	}
}
