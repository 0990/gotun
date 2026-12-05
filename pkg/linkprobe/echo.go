package linkprobe

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"time"
)

type Dial func(context.Context) (net.Conn, error)

type Options struct {
	Interval, Timeout, Rotate time.Duration
	Size                      int
}

func result(at time.Time, err error) Sample {
	now := time.Now()
	s := Sample{At: now, RTT: now.Sub(at)}
	if err != nil {
		s.Error = err.Error()
		var e net.Error
		s.Timeout = errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &e) && e.Timeout())
	}
	return s
}

// Periodic 每次独立计时，请求的上下文同时约束拨号、协商和收发。
func Periodic(ctx context.Context, t *Tracker, interval, timeout time.Duration, fn func(context.Context) error) {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for ctx.Err() == nil {
		start := time.Now()
		t.Pending(start)
		c, cancel := context.WithTimeout(ctx, timeout)
		err := fn(c)
		cancel()
		t.Pending(time.Time{})
		if ctx.Err() != nil {
			return
		}
		t.Add(result(start, err))
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func packet(seed [16]byte, seq uint64, size int) []byte {
	b := make([]byte, size)
	copy(b, seed[:])
	binary.BigEndian.PutUint64(b[16:24], seq)
	return b
}

// TCP 在固定连接上测量回声，首包另起一个低频任务，避免把开流成本混入每个样本。
func TCP(ctx context.Context, t *Tracker, o Options, dial Dial) {
	var seed [16]byte
	rand.Read(seed[:])
	tick := time.NewTicker(o.Interval)
	defer tick.Stop()
	var conn net.Conn
	var opened time.Time
	closeConn := func() {
		if conn != nil {
			conn.Close()
			conn = nil
		}
	}
	defer closeConn()
	for seq := uint64(1); ctx.Err() == nil; seq++ {
		if o.Rotate > 0 && time.Since(opened) >= o.Rotate {
			closeConn()
		}
		start := time.Now()
		t.Pending(start)
		deadline := start.Add(o.Timeout)
		var err error
		if conn == nil {
			c, cancel := context.WithDeadline(ctx, deadline)
			conn, err = dial(c)
			cancel()
			opened = time.Now()
		}
		var write time.Duration
		if err == nil {
			active := conn
			stop := context.AfterFunc(ctx, func() { active.Close() })
			err = conn.SetDeadline(deadline)
			want := packet(seed, seq, o.Size)
			if err == nil {
				before := time.Now()
				var n int
				n, err = conn.Write(want)
				write = time.Since(before)
				if err == nil && n != len(want) {
					err = io.ErrShortWrite
				}
			}
			if err == nil {
				got := make([]byte, len(want))
				_, err = io.ReadFull(conn, got)
				if err == nil && !bytes.Equal(got, want) {
					err = errors.New("回声内容不匹配")
				}
			}
			stop()
		}
		t.Pending(time.Time{})
		if ctx.Err() != nil {
			return
		}
		s := result(start, err)
		s.Write = write
		t.Add(s)
		if err != nil || o.Rotate < 0 {
			closeConn()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

type reply struct {
	data []byte
	at   time.Time
	err  error
}
type outstanding struct {
	seq    uint64
	start  time.Time
	data   []byte
	sample Sample
}

// UDP 每次会话只有一个读协程。发送按固定节奏进行，按发送序号结算，避免把乱序当作连续丢包。
func UDP(ctx context.Context, t *Tracker, o Options, dial Dial) {
	for ctx.Err() == nil {
		start := time.Now()
		c, cancel := context.WithTimeout(ctx, o.Timeout)
		conn, err := dial(c)
		cancel()
		if err == nil {
			err = udpSession(ctx, t, o, conn)
			conn.Close()
		}
		t.Pending(time.Time{})
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			t.Add(result(maxTime(start, time.Now().Add(-o.Timeout)), err))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(o.Interval):
		}
	}
}
func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func udpSession(ctx context.Context, t *Tracker, o Options, conn net.Conn) error {
	var seed [16]byte
	rand.Read(seed[:])
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	replies := make(chan reply, 64)
	go func() {
		for {
			b := make([]byte, 2048)
			n, err := conn.Read(b)
			select {
			case replies <- reply{b[:n], time.Now(), err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	tick := time.NewTicker(o.Interval)
	defer tick.Stop()
	timer := time.NewTimer(0)
	defer timer.Stop()
	pending := make(map[uint64]*outstanding)
	// 仅保留最近一段序号，过旧的报文直接丢弃。
	expired := make(map[uint64]bool)
	var first, seq, highest uint64
	var late, duplicate int
	first = 1
	send := func() error {
		seq++
		size := o.Size
		if seq%60 == 0 {
			size = 1200
		}
		p := &outstanding{seq: seq, start: time.Now(), data: packet(seed, seq, size)}
		if err := conn.SetWriteDeadline(p.start.Add(o.Timeout)); err != nil {
			return err
		}
		n, err := conn.Write(p.data)
		if err != nil {
			return err
		}
		if n != size {
			return io.ErrShortWrite
		}
		p.sample.Write = time.Since(p.start)
		pending[seq] = p
		return nil
	}
	if err := send(); err != nil {
		return err
	}
	for {
		for first <= seq {
			p := pending[first]
			if p.sample.At.IsZero() && time.Since(p.start) < o.Timeout {
				break
			}
			if p.sample.At.IsZero() {
				p.sample.Timeout = true
				p.sample.RTT = o.Timeout
				p.sample.Error = "UDP 回声超时"
				expired[first] = true
			}
			p.sample.At = time.Now()
			p.sample.Datagram = true
			p.sample.Large = len(p.data) >= 1200
			p.sample.Duplicate = duplicate
			p.sample.Late = late
			duplicate, late = 0, 0
			t.Add(p.sample)
			delete(pending, first)
			if first > 512 {
				delete(expired, first-512)
			}
			first++
		}
		var timeout <-chan time.Time
		if p := pending[first]; p != nil {
			t.Pending(p.start)
			timer.Reset(time.Until(p.start.Add(o.Timeout)))
			timeout = timer.C
		} else {
			t.Pending(time.Time{})
		}
		select {
		case <-ctx.Done():
			return nil
		case <-timeout:
		case <-tick.C:
			if err := send(); err != nil {
				return err
			}
		case r := <-replies:
			if r.err != nil {
				return r.err
			}
			if len(r.data) < 24 || !bytes.Equal(r.data[:16], seed[:]) {
				continue
			}
			id := binary.BigEndian.Uint64(r.data[16:24])
			if id == 0 || id > seq || seq-id > 512 {
				continue
			}
			p := pending[id]
			if p == nil {
				if expired[id] {
					late++
				} else {
					duplicate++
				}
				continue
			}
			if !bytes.Equal(r.data, p.data) {
				continue
			}
			if !p.sample.At.IsZero() {
				duplicate++
				continue
			}
			d := r.at.Sub(p.start)
			if d >= o.Timeout {
				late++
				continue
			}
			p.sample.RTT = d
			p.sample.At = r.at
			p.sample.Reordered = id < highest
			highest = max(highest, id)
		}
	}
}
