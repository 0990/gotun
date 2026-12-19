package tunnel

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/0990/gotun/admin/model"
	"github.com/0990/gotun/admin/response"
	"github.com/0990/gotun/tun"
)

func TestDisplayTimesBeijing(t *testing.T) {
	instant := time.Date(2026, 10, 9, 18, 6, 13, 0, time.UTC)
	want := "2026-10-10T02:06:13+08:00"
	if got := Config2Model(tun.Config{CreatedAt: instant}).CreatedAt; got != want {
		t.Fatalf("创建时间应使用北京时间：%s", got)
	}
	if got := bandwidthSummaryToModel(tun.BandwidthSummary{TestedAt: instant}).TestedAt; got != want {
		t.Fatalf("测速时间应使用北京时间：%s", got)
	}
	if got := ParseTime2String(time.Time{}); got != "" {
		t.Fatalf("空时间应保持为空：%s", got)
	}
}

func TestCreateReturnsErrorWithoutDirtyState(t *testing.T) {
	blockPath := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blockPath, []byte("x"), 0o666); err != nil {
		t.Fatalf("write block file: %v", err)
	}

	mgr := tun.NewManager(blockPath)
	addr := reserveControllerTCPAddr(t)
	payload := model.Tunnel{
		Name:   "create-handler-fail",
		Input:  "tcp@" + addr,
		Output: "tcp@127.0.0.1:1",
	}

	ret := invokeTunnelHandler(t, Create(mgr), payload)
	if ret.Code != 500 {
		t.Fatalf("ret code = %d, want 500", ret.Code)
	}
	if _, ok := mgr.GetService(payload.Name); ok {
		t.Fatal("service should not remain after create failure")
	}
}

func TestEditReturnsErrorAndKeepsExistingTunnel(t *testing.T) {
	mgr := tun.NewManager(t.TempDir())
	originalAddr := reserveControllerTCPAddr(t)
	cfg := tun.Config{
		Name:   "edit-handler-keep",
		Input:  "tcp@" + originalAddr,
		Output: "tcp@127.0.0.1:1",
	}
	if err := mgr.AddService(cfg, true); err != nil {
		t.Fatalf("add service: %v", err)
	}

	originalSvc, ok := mgr.GetService(cfg.Name)
	if !ok {
		t.Fatal("service should exist")
	}
	defer closeControllerService(t, mgr, cfg.Name)

	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen blocker: %v", err)
	}
	defer blocker.Close()

	payload := Config2Model(originalSvc.Cfg())
	payload.Input = "tcp@" + blocker.Addr().String()

	ret := invokeTunnelHandler(t, Edit(mgr), payload)
	if ret.Code != 500 {
		t.Fatalf("ret code = %d, want 500", ret.Code)
	}

	currentSvc, ok := mgr.GetService(cfg.Name)
	if !ok {
		t.Fatal("original service should still exist")
	}
	if currentSvc.Cfg().Input != originalSvc.Cfg().Input {
		t.Fatal("original config should remain after edit failure")
	}
}

func TestSetTagsKeepsServiceAndPersists(t *testing.T) {
	dir := t.TempDir()
	mgr := tun.NewManager(dir)
	cfg := model.Tunnel{Name: "tags", UUID: "id", Input: "tcp@127.0.0.1:0", Output: "tcp@127.0.0.1:1"}
	if ret := invokeTunnelHandler(t, Create(mgr), cfg); ret.Code != 200 {
		t.Fatal(ret.Msg)
	}
	defer closeControllerService(t, mgr, cfg.Name)
	before, _ := mgr.GetService(cfg.Name)
	handler := SetTags(mgr)
	for _, payload := range []map[string]any{
		{"uuid": "id", "name": cfg.Name},
		{"uuid": "旧隧道", "name": cfg.Name, "tags": []string{"错误"}},
	} {
		if ret := invokeRawTunnelHandler(t, handler, payload); ret.Code == 200 {
			t.Fatal("缺少标签或隧道已被替换时应拒绝更新")
		}
	}
	cfg.Tags = []string{" 香港 ", "生产", "香港", " "}
	if ret := invokeTunnelHandler(t, handler, cfg); ret.Code != 200 {
		t.Fatal(ret.Msg)
	}
	want := []string{"香港", "生产"}
	after, _ := mgr.GetService(cfg.Name)
	if after != before || !slices.Equal(Config2Model(after.Cfg()).Tags, want) {
		t.Fatal("保存标签应保留运行实例并去重")
	}
	after.Cfg().Tags[0] = "外部修改"
	if !slices.Equal(after.Cfg().Tags, want) {
		t.Fatal("读取配置不应暴露共享切片")
	}
	// 旧版编辑表单没有 tags，停用后重载时仍应保留。
	cfg.Tags, cfg.Disabled = nil, true
	if ret := invokeTunnelHandler(t, Edit(mgr), cfg); ret.Code != 200 {
		t.Fatal(ret.Msg)
	}
	reloaded := tun.NewManager(dir)
	if err := reloaded.Run(); err != nil {
		t.Fatal(err)
	}
	svc, ok := reloaded.GetService(cfg.Name)
	if !ok || !slices.Equal(svc.Cfg().Tags, want) {
		t.Fatal("重载后标签丢失")
	}
	payload := map[string]any{"uuid": cfg.UUID, "name": cfg.Name, "tags": []string{}}
	if ret := invokeRawTunnelHandler(t, SetTags(reloaded), payload); ret.Code != 200 || len(svc.Cfg().Tags) != 0 {
		t.Fatal("空数组应清除停用隧道的标签")
	}
}

func TestSetTagsWriteFailure(t *testing.T) {
	dir := t.TempDir()
	mgr := tun.NewManager(dir)
	cfg := model.Tunnel{Name: "test", UUID: "id", Disabled: true, Tags: []string{"原标签"}}
	if ret := invokeTunnelHandler(t, Import(mgr), cfg); ret.Code != 200 {
		t.Fatal(ret.Msg)
	}
	stage := filepath.Join(dir, ".staging")
	if err := os.Remove(stage); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stage, nil, 0600); err != nil {
		t.Fatal(err)
	}
	cfg.Tags = []string{"新标签"}
	if ret := invokeTunnelHandler(t, SetTags(mgr), cfg); ret.Code == 200 {
		t.Fatal("写入失败应返回错误")
	}
	svc, _ := mgr.GetService(cfg.Name)
	if !slices.Equal(svc.Cfg().Tags, []string{"原标签"}) {
		t.Fatal("写入失败不应改变内存中的标签")
	}
}

func TestSetDisabledTogglesTunnelState(t *testing.T) {
	mgr := tun.NewManager(t.TempDir())
	inputAddr := reserveControllerTCPAddr(t)
	cfg := tun.Config{
		Name:   "toggle-handler",
		Input:  "tcp@" + inputAddr,
		Output: "tcp@127.0.0.1:1",
	}
	if err := mgr.AddService(cfg, true); err != nil {
		t.Fatalf("add service: %v", err)
	}
	defer closeControllerService(t, mgr, cfg.Name)

	ret := invokeRawTunnelHandler(t, SetDisabled(mgr), map[string]interface{}{
		"name":     cfg.Name,
		"disabled": true,
	})
	if ret.Code != 200 {
		t.Fatalf("disable ret code = %d, want 200", ret.Code)
	}

	svc, ok := mgr.GetService(cfg.Name)
	if !ok || !svc.Cfg().Disabled {
		t.Fatal("service should be disabled after handler call")
	}

	ret = invokeRawTunnelHandler(t, SetDisabled(mgr), map[string]interface{}{
		"name":     cfg.Name,
		"disabled": false,
	})
	if ret.Code != 200 {
		t.Fatalf("enable ret code = %d, want 200", ret.Code)
	}

	svc, ok = mgr.GetService(cfg.Name)
	if !ok || svc.Cfg().Disabled {
		t.Fatal("service should be enabled after handler call")
	}
}

func invokeTunnelHandler(t *testing.T, handler func(http.ResponseWriter, *http.Request), payload model.Tunnel) response.Ret {
	t.Helper()

	return invokeRawTunnelHandler(t, handler, payload)
}

func invokeRawTunnelHandler(t *testing.T, handler func(http.ResponseWriter, *http.Request), payload interface{}) response.Ret {
	t.Helper()

	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	req := httptest.NewRequest("POST", "/api/tunnel", bytes.NewReader(body))
	resp := httptest.NewRecorder()
	handler(resp, req)

	var ret response.Ret
	if err := json.Unmarshal(resp.Body.Bytes(), &ret); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return ret
}

func reserveControllerTCPAddr(t *testing.T) string {
	t.Helper()

	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve addr: %v", err)
	}
	addr := lis.Addr().String()
	if err := lis.Close(); err != nil {
		t.Fatalf("close reserved listener: %v", err)
	}
	return addr
}

func closeControllerService(t *testing.T, mgr *tun.Manager, name string) {
	t.Helper()

	svc, ok := mgr.GetService(name)
	if !ok {
		return
	}
	if err := svc.Close(); err != nil {
		t.Fatalf("close service %s: %v", name, err)
	}
}
