package tun

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/0990/gotun/core"
	"github.com/0990/gotun/pkg/stats"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/sys/unix"
)

type muxLabSlot struct {
	Slot                       int
	Requests, Failed, Timeouts int
	P50ms, P95ms               float64
	DownloadBytes              int64
	Samples                    int
	MaxRTTms                   float64
	MaxQueued                  uint32
	RetransBytes               uint64
	latencies                  []float64
	lastSample                 time.Time
	lastRetrans                uint64
}

func labCPU(t *testing.T) float64 {
	t.Helper()
	var r unix.Rusage
	if err := unix.Getrusage(unix.RUSAGE_SELF, &r); err != nil {
		t.Fatal(err)
	}
	return float64(r.Utime.Nano()+r.Stime.Nano()) / 1e9
}

// 通过 scripts/tcpmux-lab.sh 显式运行，避免日常测试占用压测端口。
func TestTCPMuxLab(t *testing.T) {
	if os.Getenv("GOTUN_LAB") != "1" {
		t.Skip("跳过独立压测")
	}
	duration, err := time.ParseDuration(os.Getenv("LAB_DURATION"))
	if err != nil || duration < time.Second {
		t.Fatal("时长至少 1 秒")
	}
	timeout, err := time.ParseDuration(cmp.Or(os.Getenv("LAB_TIMEOUT"), "2s"))
	if err != nil || timeout <= 0 {
		t.Fatal("小请求读超时必须大于 0")
	}
	downloads, err := strconv.Atoi(os.Getenv("LAB_DOWNLOADS"))
	if err != nil || downloads < 0 || downloads > 10 {
		t.Fatal("下载数应为 0 到 10")
	}
	enabled := os.Getenv("LAB_METRICS") == "on"
	var monitor *muxMonitor
	reg := prometheus.NewRegistry()
	if enabled {
		t.Cleanup(StartTCPMuxMetrics(reg, 10))
		monitor = currentMuxMonitor.Load()
	}
	// 两组使用相同的 HTTP 抓取频率，关闭组仅保留基础指标。
	var server *httptest.Server
	var interval time.Duration
	if raw := os.Getenv("LAB_SCRAPE_INTERVAL"); raw != "" {
		interval, err = time.ParseDuration(raw)
		if err != nil || interval <= 0 || interval >= duration {
			t.Fatal("抓取周期必须为正且小于压测时长")
		}
		reg.MustRegister(prometheus.NewGoCollector(), prometheus.NewProcessCollector(prometheus.ProcessCollectorOpts{}))
		server = httptest.NewServer(promhttp.HandlerFor(reg, promhttp.HandlerOpts{}))
		defer server.Close()
	}
	rate, err := strconv.Atoi(os.Getenv("LAB_MIBPS"))
	if err != nil || rate < 0 || rate > 10000 {
		t.Fatal("单流发送上限应为 0 到 10000 MiB/s")
	}
	var sent atomic.Int64
	handler := func(s core.IStream) {
		defer s.Close()
		var code [1]byte
		if _, err := io.ReadFull(s, code[:]); err != nil {
			return
		}
		if code[0] == 0 {
			_, _ = s.Write(code[:])
			return
		}
		block := make([]byte, 32*1024)
		origin := time.Now()
		var written int64
		for {
			n, err := s.Write(block)
			sent.Add(int64(n))
			if rate > 0 {
				written += int64(n)
				time.Sleep(time.Until(origin.Add(time.Duration(float64(written) * 1e9 / float64(rate<<20)))))
			}
			if err != nil {
				return
			}
		}
	}
	first := muxTestInput(t, "127.0.0.1:19876", handler)
	rest := muxTestInput(t, "127.0.0.1:19877", handler)
	o := muxTestOutput(t, rest, 10)
	// 第一次拨号使用专用监听端口，隔离脚本只给这一条连接施加故障。
	var initial atomic.Bool
	o.makeStreamMaker = func(ctx context.Context, addr, cfg string, r, w stats.Counter) (core.IStreamMaker, error) {
		if initial.CompareAndSwap(false, true) {
			addr = first.listener.(net.Listener).Addr().String()
		}
		return dialTCPYamuxBuilder(ctx, addr, cfg, r, w)
	}
	if err := o.Run(); err != nil {
		t.Fatal(err)
	}
	slots := make([]muxLabSlot, 10)
	type pair struct{ client, server string }
	peers := map[pair]int{}
	for i, w := range o.makerPools {
		maker, _ := w.GetMaker()
		c := maker.(*TCPYamuxSession).conn
		peers[pair{c.LocalAddr().String(), c.RemoteAddr().String()}] = i
		slots[i].Slot = i
	}
	if enabled {
		deadline := time.Now().Add(2 * time.Second)
		for len(monitor.snapshot()) < 20 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if len(monitor.snapshot()) != 20 {
			t.Fatal("两端连接未就绪")
		}
		for _, s := range monitor.snapshot() {
			s.sample()
		}
	}
	collect := func() {
		if !enabled {
			return
		}
		for _, s := range monitor.snapshot() {
			if s.keys[0].side != "accept" {
				continue
			}
			idx, ok := peers[pair{s.conn.RemoteAddr().String(), s.conn.LocalAddr().String()}]
			if !ok {
				t.Fatal("接收端找不到对应的本地 TCP 连接")
			}
			row := &slots[idx]
			s.mu.Lock()
			if s.valid && s.lastOK.After(row.lastSample) {
				row.Samples++
				row.lastSample = s.lastOK
				row.MaxRTTms = max(row.MaxRTTms, s.info.rtt*1000)
				row.MaxQueued = max(row.MaxQueued, s.info.notsent)
				if row.Samples > 1 && s.info.retrans >= row.lastRetrans {
					row.RetransBytes += s.info.retrans - row.lastRetrans
				}
				row.lastRetrans = s.info.retrans
			}
			s.mu.Unlock()
		}
	}
	collect()
	var wg sync.WaitGroup
	var mu sync.Mutex
	var received [10]atomic.Int64
	cpu := labCPU(t)
	start := time.Now()
	end := start.Add(duration)
	var scrapes int
	if server != nil {
		wg.Go(func() {
			for next := start.Add(interval); next.Before(end); next = next.Add(interval) {
				time.Sleep(time.Until(next))
				resp, err := server.Client().Get(server.URL + "/metrics")
				if err != nil {
					t.Errorf("抓取失败: %v", err)
					return
				}
				n, err := io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if err != nil || n == 0 || resp.StatusCode != 200 {
					t.Errorf("抓取异常: %d, %d 字节, %v", resp.StatusCode, n, err)
					return
				}
				scrapes++
			}
		})
	}
	for i := range downloads {
		s, err := o.GetStream()
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		wg.Go(func() {
			defer s.Close()
			_ = s.SetReadDeadline(end)
			buf := make([]byte, 64*1024)
			for time.Now().Before(end) {
				n, err := s.Read(buf)
				received[i].Add(int64(n))
				if err != nil {
					if time.Now().Before(end) {
						t.Error(err)
					}
					return
				}
			}
		})
	}
	tick := time.Tick(200 * time.Millisecond)
	for now := range tick {
		if !now.Before(end) {
			break
		}
		collect()
		if os.Getenv("LAB_SHORT") == "off" {
			continue
		}
		wg.Go(func() {
			then := time.Now()
			s, err := o.GetStream()
			if err != nil {
				t.Error(err)
				return
			}
			defer s.Close()
			i, ok := peers[pair{s.LocalAddr().String(), s.RemoteAddr().String()}]
			if !ok {
				t.Error("小请求无法匹配连接")
				return
			}
			_ = s.SetReadDeadline(then.Add(timeout))
			if _, err = s.Write([]byte{0}); err == nil {
				_, err = io.ReadFull(s, make([]byte, 1))
			}
			elapsed := float64(time.Since(then)) / 1e6
			mu.Lock()
			defer mu.Unlock()
			row := &slots[i]
			row.Requests++
			if err != nil {
				row.Failed++
				if e, ok := errors.AsType[net.Error](err); ok && e.Timeout() {
					row.Timeouts++
				}
				return
			}
			row.latencies = append(row.latencies, elapsed)
		})
	}
	wg.Wait()
	elapsed := time.Since(start).Seconds()
	cpuPct := 100 * (labCPU(t) - cpu) / elapsed
	if enabled {
		for _, s := range monitor.snapshot() {
			s.sample()
		}
		collect()
	}
	var total int64
	for i := range slots {
		row := &slots[i]
		row.DownloadBytes = received[i].Load()
		total += row.DownloadBytes
		if enabled && row.Samples < 2 {
			t.Fatalf("槽 %d 缺少内核样本", i)
		}
		if n := len(row.latencies); n > 0 {
			slices.Sort(row.latencies)
			row.P50ms = row.latencies[(n-1)/2]
			row.P95ms = row.latencies[(95*n-1)/100]
		}
	}
	if total > sent.Load() || (downloads > 0 && total == 0) {
		t.Fatal("下载字节数异常")
	}
	if enabled {
		for _, s := range monitor.snapshot() {
			for i := range muxPurposes {
				if s.active[i].Load() != 0 || s.pending[i].Load() != 0 {
					t.Fatal("流计数未归零")
				}
			}
		}
	}
	data, err := json.Marshal(map[string]any{
		"scrape_interval_s": interval.Seconds(), "scrapes": scrapes,
		"metrics": enabled, "duration_s": duration.Seconds(), "downloads": downloads,
		"mode": os.Getenv("LAB_MODE"), "rate_limit_mibps": rate, "timeout_s": timeout.Seconds(),
		"MiBps": float64(total) / (1 << 20) / duration.Seconds(), "cpu_pct": cpuPct, "slots": slots,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("GOTUN_RESULT %s", data)
}
