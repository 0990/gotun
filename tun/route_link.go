package tun

import (
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/0990/gotun/pkg/linkprobe"
	"github.com/sirupsen/logrus"
)

// 单独保存 TCP 实际首选变化，包含观察期间由原 HTTPS 规则触发的切换。
func (q *routeQualityMonitor) recordLinkSwitch(to, reason string, at time.Time) {
	e := RouteSwitchEvent{Time: at, From: q.current, To: to, Reason: reason}
	if err := q.mgr.history.RecordLink(q.cfg.UUID, "tcp", -2, at, e); err != nil {
		logrus.WithError(err).Warn("保存实际选路变化失败")
	}
}

// 选路只比较最近五分钟，缺样和过期不算故障。各项使用相同窗口，时长按覆盖比例折算。
type linkScore struct {
	Cost      float64 `json:"cost"`
	Count     int     `json:"count"`
	Failed    int     `json:"failed"`
	Stalls    int     `json:"stalls"`
	StallMS   int64   `json:"stall_ms"`
	P95       int64   `json:"p95"`
	BadHTTP   int     `json:"bad_http,omitempty"`
	HTTPCount int     `json:"http_count,omitempty"`
}
type linkDecision struct {
	Mode    string               `json:"mode"`
	From    string               `json:"from"`
	To      string               `json:"to"`
	Applied bool                 `json:"applied"`
	Reason  string               `json:"reason"`
	Scores  map[string]linkScore `json:"scores"`
}

func scoreLink(s linkprobe.Stats, now time.Time) (linkScore, bool) {
	span := s.At - s.Since
	if s.Count < 12 || span < 60000 || now.UnixMilli()-s.At > 25000 || s.At > now.UnixMilli() {
		return linkScore{}, false
	}
	cost := 100*float64(s.Failed)/float64(s.Count) + 50*min(1, float64(s.StallMS)/float64(span)) + min(10, float64(s.Stalls)) + min(10, float64(s.P95)/200)
	return linkScore{Cost: cost, Count: s.Count, Failed: s.Failed, Stalls: s.Stalls, StallMS: s.StallMS, P95: s.P95}, true
}

// 同一 UDP 监听可以被带密码与普通成员共同通告。只匹配经过真实 ASSOCIATE 的本地 UDP 隧道。
func (q *routeQualityMonitor) udpForLocked(member Service) *Server {
	if member == nil || q.mgr == nil {
		return nil
	}
	addr, a, err := routeQualityProxy(member.Cfg())
	if err != nil || a.UDPAdvertisedPort <= 0 {
		return nil
	}
	host := a.UDPAdvertisedIP
	if host == "" {
		host, _, _ = net.SplitHostPort(addr)
	}
	advertised := net.JoinHostPort(host, strconv.Itoa(a.UDPAdvertisedPort))
	var match *Server
	for _, svc := range q.mgr.services {
		s, ok := svc.(*Server)
		if !ok || s.links == nil || s.links.proto != UDP || !memberRunning(s) || !s.cfg.Probe.Enabled || s.cfg.Probe.SocksMember == "" {
			continue
		}
		if localUDPMatch(s.cfg.Input, advertised) {
			if match != nil {
				return nil
			}
			match = s
		}
	}
	return match
}

// 调用时持有管理器读锁和选路锁。观察模式只记录建议，旧的 HTTPS 策略仍会运行。
func (q *routeQualityMonitor) evaluateLink(available []string, now time.Time, udp, common bool) bool {
	cfg := q.cfg.Quality
	from, since, series := q.current, q.lastSwitch, "tcp"
	if udp {
		series = "udp"
		if containsMember(available, q.udpCurrent) {
			from, since = q.udpCurrent, q.udpSince
		}
	}
	d := linkDecision{Mode: cfg.LinkMode, From: from, To: from, Scores: map[string]linkScore{}, Reason: "等待新鲜样本，沿用原策略"}
	paths := map[string]*Server{}
	eligible := map[string]bool{}
	for _, name := range available {
		state := q.states[name]
		s, _ := state.service.(*Server)
		if udp {
			current := q.states[q.current]
			if current == nil || current.service == nil || state.service == nil {
				continue
			}
			_, ca, ce := routeQualityProxy(current.service.Cfg())
			_, ua, ue := routeQualityProxy(state.service.Cfg())
			if ce != nil || ue != nil || ca.UserName != ua.UserName || ca.Password != ua.Password {
				continue
			}
			s = q.udpForLocked(state.service)
		}
		if s == nil || s.links == nil || s.links.series["echo"] == nil {
			continue
		}
		stats := s.links.series["echo"].Snapshot(now)
		score, ready := scoreLink(stats, now)
		if !ready {
			continue
		}
		if !udp {
			score.BadHTTP = state.BadSamples
			score.HTTPCount = state.Samples
			score.Cost += 30 * float64(state.BadSamples) / float64(max(1, state.Samples))
		}
		d.Scores[name] = score
		paths[name] = s
		eligible[name] = stats.Consecutive == 0 && stats.Failed*10 < stats.Count && (udp || state.ConsecutiveNormal >= cfg.RecoverySuccesses)
	}
	defer func() {
		if q.mgr != nil && q.mgr.history != nil {
			if err := q.mgr.history.RecordLink(q.cfg.UUID, series, -1, now, d); err != nil {
				logrus.WithError(err).Warn("保存选路评估失败")
			}
		}
	}()
	if common {
		d.Reason = "HTTPS 共同失败，保留现有选择"
		return false
	}
	base, ok := d.Scores[from]
	if !ok || len(d.Scores) < 2 {
		if udp {
			q.udpCurrent = ""
			q.udpPath = nil
			q.udpSource = nil
		}
		return false
	}
	best := from
	for _, name := range available {
		if eligible[name] && d.Scores[name].Cost < d.Scores[best].Cost {
			best = name
		}
	}
	d.Reason = "质量差距不足 5 分或没有健康备用"
	if best != from && base.Cost-d.Scores[best].Cost >= 5 {
		if now.Sub(since) < time.Duration(*cfg.SwitchCooldownSec)*time.Second {
			d.Reason = "切换冷却中"
		} else {
			d.To = best
			d.Reason = fmt.Sprintf("链路质量改善 %.1f → %.1f 分，失败 %d → %d 次，卡顿 %d → %d 次", base.Cost, d.Scores[best].Cost, base.Failed, d.Scores[best].Failed, base.Stalls, d.Scores[best].Stalls)
			if cfg.LinkMode == "auto" {
				d.Applied = true
				if udp {
					q.udpSince = now
				} else {
					q.chooseLocked(best, d.Reason, now)
				}
			}
		}
	}
	if udp && cfg.LinkMode == "auto" {
		if q.udpCurrent == "" && !d.Applied {
			q.udpSince = since
		}
		q.udpCurrent = d.To
		q.udpAt = now
		q.udpSource = q.states[d.To].service
		q.udpPath = paths[d.To]
	}
	return cfg.LinkMode == "auto"
}

// 仅为新 SOCKS5 会话覆盖 UDP 通告。TCP 认证、转发出口及存量连接均沿用原成员。
func (q *routeQualityMonitor) forwardWithUDP(src net.Conn, member Service) bool {
	q.mu.Lock()
	name, selected, path, at := q.udpCurrent, q.udpSource, q.udpPath, q.udpAt
	q.mu.Unlock()
	if name == "" || name == member.Cfg().Name || time.Since(at) > time.Duration(q.cfg.Quality.IntervalSec+10)*time.Second {
		return false
	}
	s, ok := member.(*Server)
	if !ok {
		return false
	}
	in, ok := s.input.(*inputSocks5X)
	if !ok {
		return false
	}
	q.mgr.lock.RLock()
	valid := selected != nil && path != nil && q.mgr.services[name] == selected && memberRunning(selected) && q.mgr.services[path.Cfg().Name] == path && memberRunning(path)
	q.mgr.lock.RUnlock()
	if !valid {
		return false
	}
	udpSvc, ok := path.(*Server)
	if !ok || udpSvc.links == nil {
		return false
	}
	latest, ok := udpSvc.links.series["echo"].Last()
	if !ok || time.Since(latest.At) > 25*time.Second {
		return false
	}
	_, a, err := routeQualityProxy(selected.Cfg())
	if err != nil || a.UDPAdvertisedPort <= 0 {
		return false
	}
	cfg := in.cfg
	if cfg.UserName != a.UserName || cfg.Password != a.Password {
		return false
	}
	cfg.UDPAdvertisedIP = a.UDPAdvertisedIP
	cfg.UDPAdvertisedPort = a.UDPAdvertisedPort
	conn := &StatsConn{Conn: src, readCounter: in.readCounter, writeCounter: in.writeCounter}
	s.handleInputStream(&Socks5XConn{Conn: conn, cfg: cfg})
	return true
}
