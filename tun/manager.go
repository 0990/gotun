package tun

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/0990/gotun/pkg/probehistory"
	"github.com/0990/gotun/pkg/util"
	"github.com/sirupsen/logrus"
)

type Manager struct {
	linkReady   <-chan struct{}
	services    map[string]Service
	routes      map[string]*routeService
	lock        sync.RWMutex
	tunDir      string
	history     *probehistory.Store
	relayMu     sync.RWMutex
	relay       *relayConfig
	eventMu     sync.RWMutex
	eventSubs   map[uint64]chan ManagerEvent
	eventNextID uint64
}

func NewManager(tunDir string) *Manager {
	return &Manager{
		services: make(map[string]Service),
		routes:   make(map[string]*routeService),
		lock:     sync.RWMutex{},
		tunDir:   tunDir,
	}
}

// DelayLinkProbes 在首次启动前调用，等待本机隧道、路由和内置服务全部加载。
func (m *Manager) DelayLinkProbes() func() {
	ready := make(chan struct{})
	m.linkReady = ready
	return sync.OnceFunc(func() { close(ready) })
}

func (m *Manager) Run() error {
	if err := m.loadRelay(); err != nil {
		return err
	}
	cfgs, err := loadAllServiceFile(m.tunDir)
	if err != nil {
		return err
	}

	for _, v := range cfgs {
		err = m.AddService(v, false)
		if err != nil {
			return err
		}
	}

	// 加载并启动智能路由入口（在 tunnel 之后，保证 member 已注册）
	routeCfgs, err := loadAllRouteFile(m.tunDir)
	if err != nil {
		return err
	}
	for _, v := range routeCfgs {
		// 历史配置可能未声明模式，不能将其当作透明入口启动。
		if v.Mode == "" || v.Mode == "output" {
			logrus.WithField("route", v.Name).Warn("已跳过旧版智能路由出口配置")
			continue
		}
		if err := m.AddRoute(v, false); err != nil {
			// 单个入口加载失败不阻断整体启动（如 member 尚未就绪），仅记录
			logrus.WithError(err).WithField("route", v.Name).Error("load route failed")
		}
	}
	return nil
}

func (m *Manager) GetService(name string) (Service, bool) {
	m.lock.RLock()
	defer m.lock.RUnlock()

	s, ok := m.services[name]
	return s, ok
}

func (m *Manager) RemoveService(name string) error {
	var changed bool
	defer func() {
		if changed {
			m.emitEvent(ManagerEvent{Kind: ManagerEventTunnelChanged})
		}
	}()

	m.lock.Lock()
	defer m.lock.Unlock()

	err := tunnelFiles.Delete(m.tunDir, name)
	if err != nil {
		return err
	}

	s, ok := m.services[name]
	if !ok {
		return nil
	}
	err = s.Close()
	if err != nil {
		return err
	}
	delete(m.services, name)
	changed = true
	return nil
}

func (m *Manager) RemoveServiceByUUID(uuid string) error {
	s, ok := m.GetServiceByUUID(uuid)
	if !ok {
		return errors.New("uuid not exist")
	}

	return m.RemoveService(s.Cfg().Name)
}

func (m *Manager) GetServiceByUUID(uuid string) (Service, bool) {
	m.lock.RLock()
	defer m.lock.RUnlock()
	svc, _, ok := m.getServiceByUUIDLocked(uuid)
	return svc, ok
}

func (m *Manager) AddService(config Config, createFile bool) error {
	var changed bool
	defer func() {
		if changed {
			m.emitEvent(ManagerEvent{Kind: ManagerEventTunnelChanged})
		}
	}()

	m.lock.Lock()
	defer m.lock.Unlock()

	config = normalizeConfig(config)

	_, ok := m.services[config.Name]
	if ok {
		return errors.New("name already exist")
	}

	s, err := m.prepareManagedService(config)
	if err != nil {
		return err
	}
	if err := runPreparedService(s); err != nil {
		return err
	}

	if createFile {
		if err := tunnelFiles.Create(m.tunDir, config); err != nil {
			_ = s.Close()
			return err
		}
	}

	m.services[config.Name] = s
	changed = true
	return nil
}

func (m *Manager) ReplaceServiceByUUID(config Config) error {
	var changed bool
	defer func() {
		if changed {
			m.emitEvent(ManagerEvent{Kind: ManagerEventTunnelChanged})
		}
	}()

	m.lock.Lock()
	defer m.lock.Unlock()

	oldService, oldName, ok := m.getServiceByUUIDLocked(config.UUID)
	if !ok {
		return errors.New("uuid not exist")
	}

	oldCfg := oldService.Cfg()
	// 旧客户端和普通配置表单未提交标签时，保留最新绑定。
	if config.Tags == nil {
		config.Tags = oldCfg.Tags
	}
	config = normalizeConfig(config)
	config.UUID = oldCfg.UUID
	config.CreatedAt = oldCfg.CreatedAt

	if config.Name != oldName {
		if _, nameExists := m.services[config.Name]; nameExists {
			return errors.New("name already exist")
		}
	}

	if err := m.replaceServiceLocked(oldName, oldService, oldCfg, config); err != nil {
		return err
	}
	changed = true
	return nil
}

func (m *Manager) replaceServiceLocked(oldName string, oldService Service, oldCfg, config Config) error {
	newService, err := m.prepareManagedService(config)
	if err != nil {
		return err
	}
	if err := oldService.Close(); err != nil {
		return err
	}
	if err := runPreparedService(newService); err != nil {
		return m.rollbackReplaceLocked(oldName, oldCfg, err)
	}

	if err := tunnelFiles.Replace(m.tunDir, oldCfg, config); err != nil {
		_ = newService.Close()
		return m.rollbackReplaceLocked(oldName, oldCfg, err)
	}

	delete(m.services, oldName)
	m.services[config.Name] = newService
	return nil
}

// SetServiceTags 仅更新标签，保留当前连接、探测和流量统计。
func (m *Manager) SetServiceTags(name, uuid string, tags []string) error {
	var changed bool
	defer func() {
		if changed {
			m.emitEvent(ManagerEvent{Kind: ManagerEventTunnelChanged})
		}
	}()

	m.lock.Lock()
	defer m.lock.Unlock()

	svc, ok := m.services[name]
	if !ok || svc.Cfg().UUID != uuid {
		return errors.New("隧道已变更，请刷新列表")
	}
	target, ok := svc.(interface{ setTags([]string) })
	if !ok {
		return errors.New("该服务不支持标签")
	}
	old := svc.Cfg()
	cfg := old
	cfg.Tags = normalizeTags(tags)
	if slices.Equal(cfg.Tags, old.Tags) {
		return nil
	}
	if err := tunnelFiles.Replace(m.tunDir, old, cfg); err != nil {
		return err
	}
	target.setTags(cfg.Tags)
	changed = true
	return nil
}

func (m *Manager) SetServiceDisabled(name string, disabled bool) error {
	var changed bool
	defer func() {
		if changed {
			m.emitEvent(ManagerEvent{Kind: ManagerEventTunnelChanged})
		}
	}()

	m.lock.Lock()
	defer m.lock.Unlock()

	current, ok := m.services[name]
	if !ok {
		return errors.New("tun not exist")
	}

	oldCfg := current.Cfg()
	if oldCfg.Disabled == disabled {
		return nil
	}

	newCfg := oldCfg
	newCfg.Disabled = disabled
	if err := m.replaceServiceLocked(name, current, oldCfg, newCfg); err != nil {
		return err
	}
	changed = true
	return nil
}

func (m *Manager) AllService() map[string]Service {
	m.lock.RLock()
	defer m.lock.RUnlock()

	out := make(map[string]Service, len(m.services))
	for name, svc := range m.services {
		out[name] = svc
	}
	return out
}

func (m *Manager) ServiceFile(name string) string {
	return tunnelFiles.Path(m.tunDir, name)
}

func (m *Manager) getServiceByUUIDLocked(uuid string) (Service, string, bool) {
	for name, v := range m.services {
		if v.Cfg().UUID == uuid {
			return v, name, true
		}
	}
	return nil, "", false
}

func (m *Manager) rollbackReplaceLocked(oldName string, oldCfg Config, cause error) error {
	oldService, rollbackErr := m.prepareManagedService(oldCfg)
	if rollbackErr != nil {
		delete(m.services, oldName)
		return fmt.Errorf("%w; rollback failed: %v", cause, rollbackErr)
	}
	if rollbackErr := runPreparedService(oldService); rollbackErr != nil {
		delete(m.services, oldName)
		return fmt.Errorf("%w; rollback failed: %v", cause, rollbackErr)
	}

	m.services[oldName] = oldService
	return cause
}

func (m *Manager) prepareManagedService(config Config) (Service, error) {
	if err := config.validateLink(); err != nil {
		return nil, err
	}
	if config.Disabled {
		return NewDisabledService(config), nil
	}
	s, err := NewService(config)
	if err == nil {
		m.attachProbeHistory(s)
		if server, ok := s.(*Server); ok {
			server.links = newLinkMonitor(m, server)
		}
	}
	return s, err
}

// runStartWaitTimeout 是等待 Service.Run 首次返回的时长。
// 部分实现的 Run 会阻塞在对端连接建立上（如 mux 模式的 Output.Run 会重试直到连上），
// 超时后直接视为已转入后台运行，与历史异步行为一致。
const runStartWaitTimeout = 2 * time.Second

// runPreparedService 启动服务并同步返回启动错误（如监听端口被占用）。
// Run 在超时未返回时仍在后台继续执行，之后的运行错误仅记录日志。
func runPreparedService(s Service) error {
	done := make(chan error, 1)
	go func() {
		err := s.Run()
		if err != nil {
			logrus.WithError(err).WithField("name", s.Cfg().Name).Error("runPreparedService")
		}
		done <- err
	}()

	select {
	case err := <-done:
		return err
	case <-time.After(runStartWaitTimeout):
		return nil
	}
}

func normalizeConfig(config Config) Config {
	config.Tags = normalizeTags(config.Tags)
	if config.CreatedAt.IsZero() {
		config.CreatedAt = time.Now()
	}
	if config.UUID == "" {
		config.UUID = util.NewUUID()
	}
	return config
}

func normalizeTags(tags []string) []string {
	var result []string
	seen := make(map[string]bool, len(tags))
	for _, tag := range tags {
		tag = strings.TrimSpace(tag)
		if tag != "" && !seen[tag] {
			result = append(result, tag)
			seen[tag] = true
		}
	}
	return result
}

// ---------------- 智能路由入口管理 ----------------

// validateRouteLocked 校验路由配置（含 member 存在性、协议一致性、监听冲突、名称唯一）
// excludeUUID 用于编辑时排除自身
func (m *Manager) validateRouteLocked(cfg *RouteConfig, excludeUUID string) error {
	if err := cfg.validateBasic(); err != nil {
		return err
	}

	// 名称唯一：不能与已有 route（除自身）或 tunnel 重名
	if r, ok := m.routes[cfg.Name]; ok && r.cfg.UUID != excludeUUID {
		return errors.New("name already exist（已存在同名智能路由）")
	}
	if _, ok := m.services[cfg.Name]; ok {
		return errors.New("name already exist（已存在同名 tunnel，避免混淆请改名）")
	}

	cfg.ProbeWarnings = nil
	seen := make(map[string]bool)
	// member 必须存在
	for _, member := range cfg.Members {
		if _, ok := m.services[member]; !ok {
			return fmt.Errorf("member 不存在:%s", member)
		}
		if cfg.ProbeMode == RouteProbeLegacyFrame && seen[member] {
			cfg.ProbeWarnings = append(cfg.ProbeWarnings, fmt.Sprintf("%s：完整链路探测不支持重复成员", member))
		}
		seen[member] = true
		if _, _, err := routeQualityProxy(m.services[member].Cfg()); err != nil && cfg.usesFullPathProbe() {
			return fmt.Errorf("member %s: %w", member, err)
		} else if err != nil {
			cfg.ProbeWarnings = append(cfg.ProbeWarnings, fmt.Sprintf("%s：%s", member, err))
		}
	}

	// 所有成员的入口协议需一致。
	var want protocol = -1
	for i, member := range cfg.Members {
		svc := m.services[member]
		p, err := memberInputProto(svc)
		if err != nil {
			return fmt.Errorf("member %s 的 input 无法解析:%v", member, err)
		}
		if i == 0 {
			want = p
			continue
		}
		if p != want {
			return fmt.Errorf("入口模式要求所有 member 的 input 协议一致:%s 为 %s，与首个 member 的 %s 不一致", member, p.String(), want.String())
		}
	}

	// 监听地址冲突：与现有 route 的监听比对
	for name, r := range m.routes {
		if r.cfg.UUID == excludeUUID {
			continue
		}
		if r.cfg.Listen == cfg.Listen {
			return fmt.Errorf("监听地址已被智能路由 %s 占用:%s", name, cfg.Listen)
		}
	}
	return nil
}

// AddRoute 新增智能路由入口
func (m *Manager) AddRoute(cfg RouteConfig, createFile bool) error {
	var changed bool
	defer func() {
		if changed {
			m.emitEvent(ManagerEvent{Kind: ManagerEventRouteChanged})
		}
	}()

	m.lock.Lock()
	defer m.lock.Unlock()

	// 只有旧配置加载可回退到单跳；显式 full_path 配置不能静默降级。
	if !createFile && (cfg.Policy == "" || cfg.Policy == "priority") && (cfg.ProbeMode == "" || cfg.ProbeMode == RouteProbeLegacyFrame) {
		cfg.ProbeMode = RouteProbeFullPath
		seen := make(map[string]bool)
		for _, name := range cfg.Members {
			if seen[name] {
				cfg.ProbeMode = RouteProbeLegacyFrame
				break
			}
			seen[name] = true
			if svc, ok := m.services[name]; ok {
				if _, _, err := routeQualityProxy(svc.Cfg()); err != nil {
					cfg.ProbeMode = RouteProbeLegacyFrame
					break
				}
			}
		}
	}
	if createFile && cfg.ProbeMode == RouteProbeLegacyFrame {
		return errors.New("新建入口必须使用完整链路探测")
	}

	if cfg.UUID == "" {
		cfg.UUID = util.NewUUID()
	}
	if cfg.CreatedAt.IsZero() {
		cfg.CreatedAt = time.Now()
	}

	if err := m.validateRouteLocked(&cfg, ""); err != nil {
		return err
	}
	if len(cfg.ProbeWarnings) > 0 {
		logrus.WithField("route", cfg.Name).WithField("members", cfg.ProbeWarnings).Warn("旧入口继续使用单跳探测，请调整成员后保存以启用完整链路探测")
	}

	svc, err := newRouteService(cfg, m)
	if err != nil {
		return err
	}
	if err := runPreparedService(svc); err != nil {
		return err
	}

	if createFile {
		if err := createRouteFile(m.tunDir, cfg); err != nil {
			_ = svc.Close()
			return err
		}
	}

	m.routes[cfg.Name] = svc
	changed = true
	return nil
}

// ReplaceRouteByUUID 按 UUID 替换智能路由入口（带回滚）
func (m *Manager) ReplaceRouteByUUID(cfg RouteConfig) error {
	var changed bool
	defer func() {
		if changed {
			m.emitEvent(ManagerEvent{Kind: ManagerEventRouteChanged})
		}
	}()

	m.lock.Lock()
	defer m.lock.Unlock()

	oldSvc, oldName, ok := m.getRouteByUUIDLocked(cfg.UUID)
	if !ok {
		return errors.New("uuid not exist")
	}
	oldCfg := oldSvc.cfg

	cfg.UUID = oldCfg.UUID
	cfg.CreatedAt = oldCfg.CreatedAt
	// 编辑入口时统一升级；兼容模式只用于加载和启停旧配置。
	cfg.ProbeMode = RouteProbeFullPath

	if err := m.replaceRouteLocked(oldName, oldSvc, cfg); err != nil {
		return err
	}
	changed = true
	return nil
}

func (m *Manager) replaceRouteLocked(oldName string, oldSvc *routeService, cfg RouteConfig) error {
	oldCfg := oldSvc.cfg
	if err := m.validateRouteLocked(&cfg, cfg.UUID); err != nil {
		return err
	}
	newSvc, err := newRouteService(cfg, m)
	if err != nil {
		return err
	}

	if err := oldSvc.Close(); err != nil {
		return err
	}
	if err := runPreparedService(newSvc); err != nil {
		return m.rollbackRouteLocked(oldName, oldCfg, err)
	}

	if err := routeFiles.Replace(m.tunDir, oldCfg, cfg); err != nil {
		_ = newSvc.Close()
		return m.rollbackRouteLocked(oldName, oldCfg, err)
	}

	delete(m.routes, oldName)
	m.routes[cfg.Name] = newSvc
	return nil
}

// SetRouteDisabled 启用/禁用智能路由入口
func (m *Manager) SetRouteDisabled(name string, disabled bool) error {
	var changed bool
	defer func() {
		if changed {
			m.emitEvent(ManagerEvent{Kind: ManagerEventRouteChanged})
		}
	}()

	m.lock.Lock()
	defer m.lock.Unlock()

	current, ok := m.routes[name]
	if !ok {
		return errors.New("route not exist")
	}

	oldCfg := current.cfg
	if oldCfg.Disabled == disabled {
		return nil
	}

	newCfg := oldCfg
	newCfg.Disabled = disabled

	if err := m.replaceRouteLocked(name, current, newCfg); err != nil {
		return err
	}
	changed = true
	return nil
}

// RemoveRoute 删除智能路由入口
func (m *Manager) RemoveRoute(name string) error {
	if err := routeFiles.Delete(m.tunDir, name); err != nil {
		return err
	}

	var changed bool
	defer func() {
		if changed {
			m.emitEvent(ManagerEvent{Kind: ManagerEventRouteChanged})
		}
	}()

	m.lock.Lock()
	defer m.lock.Unlock()

	svc, ok := m.routes[name]
	if !ok {
		return nil
	}
	if err := svc.Close(); err != nil {
		return err
	}
	delete(m.routes, name)
	changed = true
	return nil
}

// RemoveRouteByUUID 按 UUID 删除智能路由入口
func (m *Manager) RemoveRouteByUUID(uuid string) error {
	svc, ok := m.GetRouteByUUID(uuid)
	if !ok {
		return errors.New("uuid not exist")
	}
	return m.RemoveRoute(svc.cfg.Name)
}

// GetRoute 按名称取智能路由入口
func (m *Manager) GetRoute(name string) (*routeService, bool) {
	m.lock.RLock()
	defer m.lock.RUnlock()
	svc, ok := m.routes[name]
	return svc, ok
}

// GetRouteByUUID 按 UUID 取智能路由入口
func (m *Manager) GetRouteByUUID(uuid string) (*routeService, bool) {
	m.lock.RLock()
	defer m.lock.RUnlock()
	svc, _, ok := m.getRouteByUUIDLocked(uuid)
	return svc, ok
}

func (m *Manager) getRouteByUUIDLocked(uuid string) (*routeService, string, bool) {
	for name, v := range m.routes {
		if v.cfg.UUID == uuid {
			return v, name, true
		}
	}
	return nil, "", false
}

// RouteService 是智能路由入口对外暴露的只读视图（供管理 API 使用）
type RouteService interface {
	Service
	RouteCfg() RouteConfig
	PreferredMember() string
	MemberHealth() map[string]string
	SwitchEvents() []RouteSwitchEvent
}

// AllRoute 返回全部智能路由入口
func (m *Manager) AllRoute() []RouteService {
	m.lock.RLock()
	defer m.lock.RUnlock()

	out := []RouteService{}
	for _, v := range m.routes {
		out = append(out, v)
	}
	return out
}

// rollbackRouteLocked 路由替换失败时回滚到旧配置
func (m *Manager) rollbackRouteLocked(oldName string, oldCfg RouteConfig, cause error) error {
	oldSvc, rollbackErr := newRouteService(oldCfg, m)
	if rollbackErr != nil {
		delete(m.routes, oldName)
		return fmt.Errorf("%w; rollback failed: %v", cause, rollbackErr)
	}
	if rollbackErr := runPreparedService(oldSvc); rollbackErr != nil {
		delete(m.routes, oldName)
		return fmt.Errorf("%w; rollback failed: %v", cause, rollbackErr)
	}
	m.routes[oldName] = oldSvc
	return cause
}
