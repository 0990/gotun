package tun

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/0990/gotun/pkg/linkprobe"
	"github.com/0990/gotun/pkg/probehistory"
)

// 只读本机历史库，即使这条隧道也配置了上游，也不向下一跳继续查询。
func (m *Manager) LocalHopHistory(ctx context.Context, name string, until time.Time, window time.Duration) (probehistory.LinkHistory, error) {
	if m.history == nil {
		return probehistory.LinkHistory{}, errors.New("历史库未启用")
	}
	svc, ok := m.GetService(name)
	if !ok {
		return probehistory.LinkHistory{}, errors.New("隧道不存在")
	}
	return m.history.HopHistory(ctx, svc.Cfg().UUID, until, window)
}

// 历史与实时样本独立查询。沿用入口的起止时间，避免跨桶或把查询时刻当作探测时刻。
func (m *Manager) appendHopHistory(ctx context.Context, p LinkConfig, h *probehistory.LinkHistory) error {
	up := m.relayUpstream(p.RemoteNode)
	if up.Address == "" {
		return errors.New("请在 RELAY 中配置上游节点")
	}
	r, err := requestRelayHop(ctx, up, url.Values{
		"name":  {p.RemoteTunnel},
		"since": {strconv.FormatInt(h.Since, 10)},
		"until": {strconv.FormatInt(h.Until, 10)},
	})
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode == http.StatusBadRequest {
		return errors.New("上游拒绝历史区间，请检查节点时钟")
	}
	if r.StatusCode != http.StatusOK {
		return fmt.Errorf("上游历史查询返回 HTTP %d", r.StatusCode)
	}
	var remote probehistory.LinkHistory
	if err := json.NewDecoder(io.LimitReader(r.Body, 128<<10)).Decode(&remote); err != nil {
		return errors.New("上游历史响应无效")
	}
	if remote.Step == 0 {
		// 旧版上游忽略时间参数，仅返回最新样本。
		return errors.New("上游未返回单跳历史，请升级上游 gotun")
	}
	if remote.Since != h.Since || remote.Until != h.Until || remote.Step != h.Step || len(remote.Events) > 100 {
		return errors.New("上游历史区间或统计粒度不匹配")
	}
	first := h.Since / h.Step * h.Step
	last := first - h.Step
	for i := range remote.Trends {
		v := &remote.Trends[i]
		if v.Series != "hop" || v.At <= last || v.At > h.Until || v.At%h.Step != 0 ||
			v.Count <= 0 || v.Failed < 0 || v.Slow < 0 || v.Slow > v.Count-v.Failed || v.P95 < 0 || v.P95 > 60000 {
			return errors.New("上游单跳统计无效")
		}
		last = v.At
		v.Series = "remote"
	}
	for i := range remote.Events {
		v := &remote.Events[i]
		var event linkprobe.Event
		if v.Series != "hop" || v.Step != 0 || v.At < h.Since || v.At > h.Until ||
			json.Unmarshal(v.Data, &event) != nil || event.Start <= 0 || event.End < event.Start || event.End > v.At || event.Failed < 0 || event.Peak < 0 {
			return errors.New("上游单跳事件无效")
		}
		v.Series = "remote"
	}
	h.Trends = append(h.Trends, remote.Trends...)
	h.Events = append(h.Events, remote.Events...)
	slices.SortStableFunc(h.Events, func(a, b probehistory.LinkPoint) int { return cmp.Compare(b.At, a.At) })
	h.Events = h.Events[:min(len(h.Events), 100)]
	return nil
}
