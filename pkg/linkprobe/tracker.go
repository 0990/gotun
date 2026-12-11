// Package linkprobe 统计沿业务路径发出的回声及分段、业务验证结果。
package linkprobe

import (
	"math"
	"slices"
	"sort"
	"sync"
	"time"
)

// StatsWindow 是实时指标和隧道列表探测图共用的统计时长。
const StatsWindow = 5 * time.Minute

type Sample struct {
	At                        time.Time
	RTT, Write                time.Duration
	Error                     string
	Timeout, Reordered, Large bool
	Datagram                  bool
	Late, Duplicate           int
	slow, severe              bool
}

type Stats struct {
	Sent        int    `json:"sent"`
	Lost        int    `json:"lost"`
	At          int64  `json:"at"`
	Since       int64  `json:"since"`
	Count       int    `json:"count"`
	Failed      int    `json:"failed"`
	Timeout     int    `json:"timeout"`
	Slow        int    `json:"slow"`
	Severe      int    `json:"severe"`
	Reordered   int    `json:"reordered"`
	Late        int    `json:"late"`
	Duplicate   int    `json:"duplicate"`
	Large       int    `json:"large"`
	LargeFailed int    `json:"large_failed"`
	Consecutive int    `json:"consecutive"`
	MaxFailures int    `json:"max_failures"`
	P50         int64  `json:"p50"`
	P95         int64  `json:"p95"`
	P99         int64  `json:"p99"`
	Max         int64  `json:"max"`
	WriteMax    int64  `json:"write_max"`
	Jitter      int64  `json:"jitter"`
	Stalls      int    `json:"stalls"`
	StallMS     int64  `json:"stall_ms"`
	MaxStallMS  int64  `json:"max_stall_ms"`
	PendingMS   int64  `json:"pending_ms,omitempty"`
	SlowMS      int64  `json:"slow_ms"`
	LastError   string `json:"last_error,omitempty"`
}

type Event struct {
	Start  int64 `json:"start"`
	End    int64 `json:"end"`
	Peak   int64 `json:"peak"`
	Failed int   `json:"failed"`
}

type Tracker struct {
	mu       sync.Mutex
	samples  []Sample
	baseline int64
	updated  time.Time
	pending  time.Time
	current  *Event
	events   []Event
	// 写入函数仅负责投递到有界队列。
	Save    func(step int, at time.Time, value any)
	buckets [2][]Sample
	// 按需查询的样本各自独立，查询间隔不计入卡顿。
	IndependentSamples bool
}

func (t *Tracker) Last() (Sample, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.samples) == 0 {
		return Sample{}, false
	}
	return t.samples[len(t.samples)-1], true
}
func (t *Tracker) Pending(start time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pending = start
}

func percentile(sorted []int64, p int) int64 {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[(len(sorted)*p+99)/100-1]
}

func recent(a []Sample, since time.Time) []Sample {
	return a[sort.Search(len(a), func(i int) bool { return !a[i].At.Before(since) }):]
}

func (t *Tracker) Add(s Sample) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s.At.IsZero() {
		s.At = time.Now()
	}
	if s.At.Sub(t.updated) >= 10*time.Second || (t.baseline == 0 && len(t.samples) > 0 && !t.samples[len(t.samples)-1].slow) {
		var v []int64
		for _, a := range recent(t.samples, s.At.Add(-10*time.Minute)) {
			if a.Error == "" && !a.slow {
				v = append(v, a.RTT.Milliseconds())
			}
		}
		slices.Sort(v)
		if len(v) > 0 {
			t.baseline = max(1, percentile(v, 50))
		}
		t.updated = s.At
	}
	ms := s.RTT.Milliseconds()
	s.slow = s.Error != "" || (t.baseline > 0 && ms >= max(3*t.baseline, t.baseline+200)) || ms >= max(5*t.baseline, 1000)
	s.severe = s.Error != "" || ms >= max(5*t.baseline, 1000)
	t.samples = append(recent(t.samples, s.At.Add(-30*time.Minute)), s)
	if s.slow {
		if t.current == nil {
			t.current = &Event{Start: s.At.Add(-s.RTT).UnixMilli()}
		}
		t.current.Peak = max(t.current.Peak, ms)
		if s.Error != "" {
			t.current.Failed++
		}
		t.current.End = s.At.UnixMilli()
		if t.IndependentSamples {
			t.finishEvent(s.At)
		}
	} else {
		t.finishEvent(s.At)
	}
	if t.Save != nil {
		for i, step := range []int{10, 60} {
			b := t.buckets[i]
			if len(b) > 0 && b[0].At.Unix()/int64(step) != s.At.Unix()/int64(step) {
				t.flush(i, step)
			}
			t.buckets[i] = append(t.buckets[i], s)
		}
	}
}

func (t *Tracker) finishEvent(at time.Time) {
	if t.current == nil {
		return
	}
	e := *t.current
	e.End = max(e.End, at.UnixMilli())
	t.events = append(t.events, e)
	if len(t.events) > 100 {
		t.events = t.events[1:]
	}
	if t.Save != nil {
		t.Save(0, at, e)
	}
	t.current = nil
}

func (t *Tracker) flush(i, step int) {
	b := t.buckets[i]
	if len(b) == 0 {
		return
	}
	t.Save(step, b[0].At, t.summarize(b))
	t.buckets[i] = nil
}

// FlushBefore 写出已结束的统计桶，适用于没有后续样本触发写入的序列。
func (t *Tracker) FlushBefore(at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i, step := range []int{10, 60} {
		b := t.buckets[i]
		if len(b) > 0 && b[0].At.Unix()/int64(step) < at.Unix()/int64(step) {
			t.flush(i, step)
		}
	}
}

func (t *Tracker) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.current != nil {
		t.finishEvent(time.UnixMilli(t.current.End))
	}
	t.flush(0, 10)
	t.flush(1, 60)
}

// WindowStats 只汇总 [since, until) 内已完成的样本，供列表与落盘的时间格对齐。
func (t *Tracker) WindowStats(since, until time.Time) Stats {
	t.mu.Lock()
	defer t.mu.Unlock()
	samples := recent(t.samples, since)
	end := sort.Search(len(samples), func(i int) bool { return !samples[i].At.Before(until) })
	return t.summarize(samples[:end])
}

func (t *Tracker) Snapshot(now time.Time) Stats {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.summarize(recent(t.samples, now.Add(-StatsWindow)))
	s.SlowMS = max(3*t.baseline, t.baseline+200)
	if !t.pending.IsZero() {
		s.PendingMS = max(0, now.Sub(t.pending).Milliseconds())
	}
	return s
}

func (t *Tracker) Events() []Event {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := slices.Clone(t.events)
	if t.current != nil {
		out = append(out, *t.current)
	}
	slices.Reverse(out)
	return out
}

func (t *Tracker) summarize(samples []Sample) Stats {
	var s Stats
	if len(samples) == 0 {
		return s
	}
	s.Since = samples[0].At.UnixMilli()
	var prev int64
	var start int64
	var times []int64
	for _, a := range samples {
		s.At = a.At.UnixMilli()
		s.Count++
		s.LastError = a.Error
		s.WriteMax = max(s.WriteMax, a.Write.Milliseconds())
		s.Late += a.Late
		s.Duplicate += a.Duplicate
		if a.Datagram {
			s.Sent++
			if a.Timeout {
				s.Lost++
			}
		}
		if a.Reordered {
			s.Reordered++
		}
		if a.Large {
			s.Large++
			if a.Error != "" {
				s.LargeFailed++
			}
		}
		if a.Timeout {
			s.Timeout++
		}
		ms := a.RTT.Milliseconds()
		if a.Error != "" {
			s.Failed++
			s.Consecutive++
			s.MaxFailures = max(s.MaxFailures, s.Consecutive)
		} else {
			s.Consecutive = 0
			if len(times) > 0 {
				s.Jitter += int64(math.Abs(float64(ms - prev)))
			}
			times = append(times, ms)
			prev = ms
			s.Max = max(s.Max, ms)
		}
		if a.severe {
			s.Severe++
		}
		if a.slow {
			if a.Error == "" {
				s.Slow++
			}
			if start == 0 {
				start = s.At - ms
				s.Stalls++
			}
		}
		if start != 0 && (t.IndependentSamples || !a.slow || s.Count == len(samples)) {
			d := max(0, s.At-start)
			s.StallMS += d
			s.MaxStallMS = max(s.MaxStallMS, d)
			start = 0
		}
	}
	slices.Sort(times)
	s.P50 = percentile(times, 50)
	s.P95 = percentile(times, 95)
	s.P99 = percentile(times, 99)
	s.Jitter /= int64(max(1, len(times)-1))
	return s
}
