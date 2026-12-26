package tunnel

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/0990/gotun/tun"
)

type parsedSSEEvent struct {
	name string
	data string
}

func readSSEEvent(t *testing.T, reader *bufio.Reader) parsedSSEEvent {
	t.Helper()
	var ev parsedSSEEvent
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("读取 SSE 流失败: %v", err)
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

func TestTunnelStreamSnapshotAndChanges(t *testing.T) {
	mgr := tun.NewManager(t.TempDir())
	if err := mgr.OpenProbeHistory(); err != nil {
		t.Fatalf("open probe history: %v", err)
	}
	t.Cleanup(func() { _ = mgr.CloseProbeHistory() })

	cfg := tun.Config{
		Name:     "sse-tun-1",
		Disabled: true,
		Input:    "tcp@" + reserveControllerTCPAddr(t),
		Output:   "tcp@127.0.0.1:1",
	}
	if err := mgr.AddService(cfg, true); err != nil {
		t.Fatalf("add service: %v", err)
	}
	t.Cleanup(func() { closeControllerService(t, mgr, cfg.Name) })

	srv := httptest.NewServer(newStreamHandler(mgr, "v-test", 50*time.Millisecond, 500*time.Millisecond, time.Minute))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("connect stream: %v", err)
	}
	defer resp.Body.Close()

	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}
	if buf := resp.Header.Get("X-Accel-Buffering"); buf != "no" {
		t.Fatalf("X-Accel-Buffering = %q, want no", buf)
	}

	reader := bufio.NewReader(resp.Body)
	first := readSSEEvent(t, reader)
	if first.name != "snapshot" {
		t.Fatalf("首帧事件 = %q, want snapshot", first.name)
	}
	var snap tunnelSnapshotPayload
	if err := json.Unmarshal([]byte(first.data), &snap); err != nil {
		t.Fatalf("解析 snapshot 失败: %v", err)
	}
	if snap.Version != "v-test" || snap.Tunnels.Pagination.TotalNums != 1 {
		t.Fatalf("snapshot 数据异常: version=%q total=%d", snap.Version, snap.Tunnels.Pagination.TotalNums)
	}

	// 变更隧道配置，验证 SSE 推送 tunnels 事件。
	if err := mgr.SetServiceDisabled(cfg.Name, false); err != nil {
		t.Fatalf("enable service: %v", err)
	}

	for {
		ev := readSSEEvent(t, reader)
		if ev.name != "tunnels" {
			continue
		}
		var payload struct {
			List []struct {
				Name     string `json:"name"`
				Disabled bool   `json:"disabled"`
			} `json:"list"`
		}
		if err := json.Unmarshal([]byte(ev.data), &payload); err != nil {
			t.Fatalf("解析 tunnels 事件失败: %v", err)
		}
		if len(payload.List) == 1 && payload.List[0].Name == cfg.Name && !payload.List[0].Disabled {
			break
		}
	}
}

func TestTCPMuxConnectionsStream(t *testing.T) {
	mgr := tun.NewManager(t.TempDir())
	addr := reserveControllerTCPAddr(t)
	cfg := tun.Config{Name: "mux-stream", Input: "tcp_mux@" + addr, Output: "tcp@127.0.0.1:1"}
	if err := mgr.AddService(cfg, false); err != nil {
		t.Fatal(err)
	}
	defer closeControllerService(t, mgr, cfg.Name)
	srv := httptest.NewServer(newStreamHandler(mgr, "test", 20*time.Millisecond, time.Second, time.Minute))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	reader := bufio.NewReader(res.Body)
	check := func(event string, want int) {
		t.Helper()
		for {
			ev := readSSEEvent(t, reader)
			if ev.name != event {
				continue
			}
			raw := []byte(ev.data)
			if event == "snapshot" {
				var initial struct {
					Tunnels json.RawMessage `json:"tunnels"`
				}
				if err := json.Unmarshal(raw, &initial); err != nil {
					t.Fatal(err)
				}
				raw = initial.Tunnels
			}
			var payload struct {
				List []struct {
					In  *tun.TCPMuxStatus `json:"in_tcpmux"`
					Out *tun.TCPMuxStatus `json:"out_tcpmux"`
				} `json:"list"`
			}
			if err := json.Unmarshal(raw, &payload); err != nil {
				t.Fatal(err)
			}
			if len(payload.List) != 1 || payload.List[0].In == nil || payload.List[0].In.Current != want || payload.List[0].In.Pool != nil || payload.List[0].Out != nil {
				t.Fatalf("%s 中 TCPMux 接收数应为 %d，且无拨出池", event, want)
			}
			return
		}
	}
	check("snapshot", 0)
	// 只建立底层连接，不打开逻辑流，也不修改隧道配置。
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	check("tunnels", 1)
	if rows := listRecords(mgr); rows[0].InTCPMux.Current != 1 {
		t.Fatal("普通列表与推送结果不一致")
	}
	_ = conn.Close()
	check("tunnels", 0)
}
