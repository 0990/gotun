package tun

import (
	"io"
	"math"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

// 只暂停一个服务端连接的下行，数据帧和 Ping 回包一起等待。无需修改系统网络。
type muxLabDownlink struct {
	net.Conn
	paused atomic.Bool
	resume chan struct{}
}

func (c *muxLabDownlink) Write(b []byte) (int, error) {
	if c.paused.Load() {
		<-c.resume
	}
	return c.Conn.Write(b)
}

func servePingLab(s *yamux.Stream) {
	defer s.Close()
	var cmd [1]byte
	if _, err := io.ReadFull(s, cmd[:]); err != nil {
		return
	}
	if cmd[0] == 0 {
		time.Sleep(40 * time.Millisecond)
		_, _ = s.Write(make([]byte, 16<<10))
		return
	}
	block := make([]byte, 32<<10)
	start := time.Now()
	for i := 1; ; i++ {
		if _, err := s.Write(block); err != nil {
			return
		}
		time.Sleep(time.Until(start.Add(time.Duration(i) * time.Second / 96)))
	}
}

// 可独立拷贝本文件到旧版，对比相同动态池、负载与故障下的短请求和下载吞吐。
func TestTCPMuxPingLab(t *testing.T) {
	mode := os.Getenv("GOTUN_PING_LAB")
	if mode != "stall" && mode != "clean" {
		t.Skip("设置 GOTUN_PING_LAB=stall 或 clean 运行")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	target := make(chan *muxLabDownlink, 1)
	release := make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	var servers sync.WaitGroup
	servers.Go(func() {
		for i := 0; ; i++ {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			if i == 1 {
				link := &muxLabDownlink{Conn: conn, resume: release}
				conn = link
				target <- link
			}
			servers.Go(func() {
				defer conn.Close()
				y, err := yamux.Server(conn, newYamuxConfig())
				if err != nil {
					t.Error(err)
					return
				}
				defer y.Close()
				for {
					s, err := y.AcceptStream()
					if err != nil {
						return
					}
					servers.Go(func() { servePingLab(s) })
				}
			})
		}
	})
	defer func() {
		resume()
		_ = ln.Close()
		servers.Wait()
	}()
	out, err := NewOutput("lab", "tcp_mux@"+ln.Addr().String(), "", `{"mux_min_conn":3,"mux_max_conn":6}`, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	if err := out.Run(); err != nil {
		t.Fatal(err)
	}
	link := <-target
	download, err := out.GetStream()
	if err != nil {
		t.Fatal(err)
	}
	defer download.Close()
	if _, err := download.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	warm := 3250 * time.Millisecond
	if raw := os.Getenv("GOTUN_PING_WARM"); raw != "" {
		warm, err = time.ParseDuration(raw)
		if err != nil || warm < 3*time.Second || warm > 4*time.Second {
			t.Fatal("预热时长应在 3 到 4 秒之间")
		}
	}
	const pause = 6 * time.Second
	const recovery = 5 * time.Second
	total := warm + pause + recovery
	start := time.Now()
	_ = download.SetReadDeadline(start.Add(total))
	received := make(chan int64, 1)
	go func() {
		n, _ := io.Copy(io.Discard, download)
		received <- n
	}()
	type result struct {
		duration         time.Duration
		failed, affected bool
	}
	var wg sync.WaitGroup
	const batchInterval = 500 * time.Millisecond
	const stallBatches = int(pause / batchInterval)
	var rows [int((pause + recovery) / batchInterval)][4]result
	time.Sleep(time.Until(start.Add(warm)))
	link.paused.Store(mode == "stall")
	for i := range rows {
		if i == stallBatches {
			resume()
		}
		for j := range rows[i] {
			wg.Go(func() {
				then := time.Now()
				r := &rows[i][j]
				s, err := out.GetStream()
				if err == nil {
					defer s.Close()
					r.affected = s.LocalAddr().String() == link.RemoteAddr().String()
					_ = s.SetReadDeadline(then.Add(time.Second))
					if _, err = s.Write([]byte{0}); err == nil {
						_, err = io.ReadFull(s, make([]byte, 16<<10))
					}
				}
				r.failed = err != nil
				r.duration = time.Since(then)
			})
		}
		time.Sleep(time.Until(start.Add(warm + time.Duration(i+1)*batchInterval)))
	}
	wg.Wait()
	n := <-received
	if n < (2<<20)*int64(total/time.Second) {
		t.Fatal("背景下载意外中断", n)
	}
	var times []time.Duration
	var sum time.Duration
	failed, affected, late := 0, 0, 0
	reused, postFailed := 0, 0
	for i, batch := range rows {
		for _, r := range batch {
			if i >= stallBatches {
				if r.affected {
					reused++
				}
				if r.failed {
					postFailed++
				}
				continue
			}
			if r.affected {
				affected++
				if time.Duration(i)*batchInterval >= 2*time.Second {
					late++
				}
			}
			if r.failed {
				failed++
			}
			times = append(times, r.duration)
			sum += r.duration
		}
	}
	slices.Sort(times)
	t.Logf("模式=%s 预热=%v 请求=%d 失败=%d 第二条连接命中=%d 后4秒命中=%d 解除后命中=%d 解除后失败=%d 平均(含失败)=%v P95(含失败)=%v 下载=%.3f MiB/s",
		mode, warm, len(times), failed, affected, late, reused, postFailed, sum/time.Duration(len(times)),
		times[int(math.Ceil(.95*float64(len(times))))-1], float64(n)/(1<<20)/total.Seconds())
}
