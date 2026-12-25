package tun

import (
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/0990/gotun/pkg/stats"
)

// 统计流量的包装器
type StatsConn struct {
	net.Conn

	readBytes   uint64
	writeBytes  uint64
	lastReadNS  atomic.Int64
	lastWriteNS atomic.Int64

	errMu         sync.Mutex
	lastReadErr   error
	lastWriteErr  error
	readCounter   stats.Counter
	writeCounter  stats.Counter
}

func (c *StatsConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		atomic.AddUint64(&c.readBytes, uint64(n))
		c.lastReadNS.Store(time.Now().UnixNano())
		if c.readCounter != nil {
			c.readCounter.Add(int64(n))
		}
	}
	if err != nil {
		c.errMu.Lock()
		c.lastReadErr = err
		c.errMu.Unlock()
	}
	return n, err
}

func (c *StatsConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if n > 0 {
		atomic.AddUint64(&c.writeBytes, uint64(n))
		c.lastWriteNS.Store(time.Now().UnixNano())
		if c.writeCounter != nil {
			c.writeCounter.Add(int64(n))
		}
	}
	if err != nil {
		c.errMu.Lock()
		c.lastWriteErr = err
		c.errMu.Unlock()
	}
	return n, err
}

// 获取总读写字节数
func (c *StatsConn) BytesRead() uint64 {
	return atomic.LoadUint64(&c.readBytes)
}

func (c *StatsConn) BytesWritten() uint64 {
	return atomic.LoadUint64(&c.writeBytes)
}

// LastReadTime 返回最近一次成功读取数据的时间，尚未读到数据时返回零值。
func (c *StatsConn) LastReadTime() time.Time {
	if ns := c.lastReadNS.Load(); ns > 0 {
		return time.Unix(0, ns)
	}
	return time.Time{}
}

// LastWriteTime 返回最近一次成功写入数据的时间，尚未写入数据时返回零值。
func (c *StatsConn) LastWriteTime() time.Time {
	if ns := c.lastWriteNS.Load(); ns > 0 {
		return time.Unix(0, ns)
	}
	return time.Time{}
}

// LastIOErrors 返回最近一次底层读、写错误。
func (c *StatsConn) LastIOErrors() (readErr, writeErr error) {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	return c.lastReadErr, c.lastWriteErr
}
