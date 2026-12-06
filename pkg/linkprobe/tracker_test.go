package linkprobe

import (
	"context"
	"net"
	"testing"
	"time"
)

func TestWindowStatsExcludesUnfinishedBucket(t *testing.T) {
	until := time.Unix(1800000000, 0)
	since := until.Add(-5 * time.Minute)
	var tr Tracker
	tr.Add(Sample{At: since.Add(-time.Millisecond), Error: "窗口之前"})
	tr.Add(Sample{At: since, RTT: 100 * time.Millisecond})
	tr.Add(Sample{At: until.Add(-time.Millisecond), RTT: 162 * time.Millisecond})
	tr.Add(Sample{At: until, Error: "当前时段尚未结束"})
	if s := tr.WindowStats(since, until); s.Count != 2 || s.Failed != 0 || s.Stalls != 0 || s.P95 != 162 {
		t.Fatalf("列表指标应与时间图使用相同边界：%+v", s)
	}
}

func TestWindowStallsAndBuckets(t *testing.T) {
	now := time.Unix(1800000000, 0)
	steps := map[int]int{}
	tr := &Tracker{Save: func(step int, at time.Time, value any) { steps[step]++ }}
	for i := 0; i < 75; i++ {
		s := Sample{At: now.Add(time.Duration(i) * time.Second), RTT: 70 * time.Millisecond}
		if i == 64 {
			s.RTT = 420 * time.Millisecond
		}
		if i == 65 || i == 66 {
			s.Error = "超时"
			s.Timeout = true
			s.RTT = time.Second
		}
		tr.Add(s)
	}
	s := tr.Snapshot(now.Add(75 * time.Second))
	if s.Count != 75 || s.P50 != 70 || s.P99 != 420 || s.Slow != 1 || s.Timeout != 2 || s.MaxFailures != 2 || s.Stalls != 1 || s.MaxStallMS != 3420 || s.SlowMS != 270 {
		t.Fatalf("统计错误 %+v", s)
	}
	if len(tr.Events()) != 1 || tr.Events()[0].Failed != 2 {
		t.Fatal(tr.Events())
	}
	tr.Close()
	if steps[0] != 1 || steps[10] != 8 || steps[60] != 2 {
		t.Fatal(steps)
	}
	if tr.Snapshot(now.Add(10*time.Minute)).Count != 0 {
		t.Fatal("过期数据仍参与计算")
	}
}

func TestUDPSequenceAndLoss(t *testing.T) {
	srv, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tr := &Tracker{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		UDP(ctx, tr, Options{Interval: 20 * time.Millisecond, Timeout: 160 * time.Millisecond, Size: 64}, func(ctx context.Context) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "udp", srv.LocalAddr().String())
		})
	}()
	srv.SetDeadline(time.Now().Add(3 * time.Second))
	var first, late []byte
	for i := 1; i <= 20; i++ {
		b := make([]byte, 128)
		n, a, err := srv.ReadFrom(b)
		if err != nil {
			t.Fatal(err)
		}
		b = b[:n]
		switch i {
		case 1:
			first = b
		case 2:
			srv.WriteTo(b, a)
			srv.WriteTo(first, a)
			srv.WriteTo(b, a)
		case 3:
			late = b
		case 4: // 丢失
		case 15:
			srv.WriteTo(late, a)
			srv.WriteTo(b, a)
		default:
			srv.WriteTo(b, a)
		}
	}
	cancel()
	<-done
	s := tr.Snapshot(time.Now())
	if s.Sent < 16 || s.Failed != 2 || s.Lost != 2 || s.Duplicate != 1 || s.Late != 1 || s.Reordered != 1 || s.MaxFailures != 2 {
		t.Fatalf("序号结算异常 %+v", s)
	}
}

func TestTCPTimeoutAndCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tr := &Tracker{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		TCP(ctx, tr, Options{Interval: 10 * time.Millisecond, Timeout: 70 * time.Millisecond, Size: 32}, func(ctx context.Context) (net.Conn, error) {
			a, b := net.Pipe()
			go func() { defer b.Close(); var buf [32]byte; b.Read(buf[:]); b.Read(buf[:]) }()
			return a, nil
		})
	}()
	end := time.Now().Add(2 * time.Second)
	for tr.Snapshot(time.Now()).Timeout < 2 && time.Now().Before(end) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	if tr.Snapshot(time.Now()).Timeout < 2 {
		t.Fatal("未在超时后重连")
	}
}
