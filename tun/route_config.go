package tun

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

// ROUTE_CONFIG_SUFFIX 智能路由入口的持久化文件后缀（与 .tun 区分，互不影响）
const ROUTE_CONFIG_SUFFIX = ".route"

// 智能路由模式
const (
	RouteModeInput = "input" // listen -> member 的 input（透明转发到 member 的入口监听地址）

	RouteProbeFullPath    = "full_path"
	RouteProbeLegacyFrame = "legacy_frame" // 仅用于不兼容的旧入口
)

// RouteConfig 智能路由入口配置
// Members 数组顺序即优先级，索引 0 最高
type RouteConfig struct {
	UUID          string             `json:"uuid"`
	Name          string             `json:"name"`
	Disabled      bool               `json:"disabled"`
	Mode          string             `json:"mode"`
	Listen        string             `json:"listen"`  // 透明转发，监听 host:port
	Members       []string           `json:"members"` // member tunnel 名称，按优先级排序
	Policy        string             `json:"policy"`  // priority 按优先级故障转移；quality 按完整链路质量择优
	Quality       RouteQualityConfig `json:"quality"`
	ProbeMode     string             `json:"probe_mode,omitempty"`
	ProbeWarnings []string           `json:"-"` // 旧入口不能启用完整链路探测的原因，加载时生成
	CreatedAt     time.Time          `json:"create_at"`
}

// normalize 填充默认值并规范化
func (r *RouteConfig) normalize() {
	if r.Policy == "" {
		r.Policy = "priority"
	}
	if r.ProbeMode == "" {
		r.ProbeMode = RouteProbeFullPath
	}
	if r.usesFullPathProbe() {
		r.Quality.normalize()
	}
}

func (r RouteConfig) usesFullPathProbe() bool {
	return r.ProbeMode == RouteProbeFullPath
}

// validateBasic 做与 manager 无关的基础校验（名称/模式/监听/member/策略）
func (r *RouteConfig) validateBasic() error {
	r.normalize()

	if strings.TrimSpace(r.Name) == "" {
		return errors.New("名称不能为空")
	}
	if r.Mode != RouteModeInput {
		return fmt.Errorf("智能路由仅支持入口模式 input，收到 %q", r.Mode)
	}
	if r.Policy != "priority" && r.Policy != "quality" {
		return fmt.Errorf("未知策略:%s（仅支持 priority|quality）", r.Policy)
	}
	if r.Policy == "quality" && !r.usesFullPathProbe() {
		return errors.New("质量策略必须使用完整链路探测")
	}
	if !r.usesFullPathProbe() && r.ProbeMode != RouteProbeLegacyFrame {
		return errors.New("探测模式无效")
	}
	if r.Quality.LinkMode != "" && r.Policy != "quality" {
		return errors.New("链路评估仅支持质量优先入口")
	}
	if r.usesFullPathProbe() {
		if err := r.Quality.validate(); err != nil {
			return err
		}
	}
	if len(r.Members) == 0 {
		return errors.New("member 不能为空")
	}
	seen := make(map[string]bool)
	for _, m := range r.Members {
		if strings.TrimSpace(m) == "" {
			return errors.New("member 名称不能为空")
		}
		if r.usesFullPathProbe() && seen[m] {
			return fmt.Errorf("完整链路探测的 member 不能重复:%s", m)
		}
		seen[m] = true
	}

	if strings.Contains(r.Listen, "@") {
		return errors.New("入口模式监听地址为裸 host:port，不要带协议(如 0.0.0.0:1000)")
	}
	if _, _, err := net.SplitHostPort(r.Listen); err != nil {
		return fmt.Errorf("入口模式监听地址需为 host:port:%v", err)
	}
	return nil
}

// memberInputProto 返回某 member 的 input 协议（用于入口模式协议一致性校验）
func memberInputProto(svc Service) (protocol, error) {
	proto, _, err := parseProtocol(svc.Cfg().Input)
	return proto, err
}
