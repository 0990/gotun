package model

import "github.com/0990/gotun/tun"

// Route 智能路由入口（管理 API DTO）
type Route struct {
	UUID          string                            `json:"uuid"`
	Name          string                            `json:"name"`
	Disabled      bool                              `json:"disabled"`
	Mode          string                            `json:"mode"`
	Listen        string                            `json:"listen"`
	Members       []string                          `json:"members"`
	Policy        string                            `json:"policy"`
	Quality       tun.RouteQualityConfig            `json:"quality"`
	MemberQuality map[string]tun.RouteMemberQuality `json:"member_quality,omitempty"`
	ProbeMode     string                            `json:"probe_mode,omitempty"`
	ProbeWarnings []string                          `json:"probe_warnings,omitempty"`

	// 运行态（仅 List 返回）
	Status          string            `json:"status"`           // running/init/... 或 disabled
	PreferredMember string            `json:"preferred_member"` // 当前首选 member
	MemberHealth    map[string]string `json:"member_health"`    // member 名称 -> 健康状态(up/degraded/down/disabled/unknown)
	QualitySummary  QualitySummary    `json:"quality_summary"`  // 入口整体健康（=首选 member）
	CreatedAt       string            `json:"created_at"`
	MemberNoHealth  []string          `json:"member_no_health"` // 无健康数据(未开帧头探测)的 member，供 UI 提示
}

// RouteSwitchEvent 一次首选 member 切换记录（管理 API DTO）
type RouteSwitchEvent struct {
	Time   string `json:"time"`
	From   string `json:"from"` // 原首选 member，空串表示此前无可用 member
	To     string `json:"to"`   // 新首选 member，空串表示全部 member 不可用
	Reason string `json:"reason,omitempty"`
}
