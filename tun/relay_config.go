package tun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"

	"github.com/0990/gotun/internal/configfile"
)

const relayFileName = "relay"

var relayFiles = configfile.Store[relayConfig]{Suffix: ".relay", Name: func(relayConfig) string { return relayFileName }}

type relayUpstream struct {
	Address string `json:"address"`
	Token   string `json:"token"`
}

type relayConfig struct {
	LocalToken string                   `json:"local_token,omitempty"`
	Upstreams  map[string]relayUpstream `json:"upstreams"`
}

type RelaySettings struct {
	LocalTokenSet bool                `json:"local_token_set"`
	Upstreams     []RelayUpstreamView `json:"upstreams"`
}

type RelayUpstreamView struct {
	Alias   string `json:"alias"`
	Address string `json:"address"`
}

type RelayUpdate struct {
	LocalToken *string               `json:"local_token"`
	Upstreams  []RelayUpstreamUpdate `json:"upstreams"`
}

type RelayUpstreamUpdate struct {
	RelayUpstreamView
	Token string `json:"token"`
}

func (up RelayUpstreamUpdate) resolve(saved relayUpstream) relayUpstream {
	address := strings.TrimSpace(up.Address)
	token := up.Token
	if token == "" && saved.Address == address {
		token = saved.Token
	}
	return relayUpstream{Address: address, Token: token}
}

func validRelayToken(token string) bool {
	return len(token) >= 24 && strings.IndexFunc(token, func(r rune) bool { return r < '!' || r > '~' }) == -1
}

func (c relayConfig) validate() error {
	if c.LocalToken != "" && !validRelayToken(c.LocalToken) {
		return errors.New("本机令牌需至少 24 个字符，只能使用可见的 ASCII 字符")
	}
	for alias, up := range c.Upstreams {
		if !nodeAlias.MatchString(alias) {
			return errors.New("上游别名需为 1 至 40 个大写字母、数字或下划线")
		}
		if _, err := relayURL(up.Address); err != nil {
			return fmt.Errorf("上游 %s：%w", alias, err)
		}
		if !validRelayToken(up.Token) {
			return fmt.Errorf("上游 %s 的令牌需至少 24 个字符，只能使用可见的 ASCII 字符", alias)
		}
	}
	return nil
}

func (m *Manager) loadRelay() error {
	data, err := os.ReadFile(relayFiles.Path(m.tunDir, relayFileName))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取 Relay 配置失败：%w", err)
	}
	var cfg relayConfig
	if json.Unmarshal(data, &cfg) != nil {
		return errors.New("Relay 配置的 JSON 格式无效")
	}
	if err := cfg.validate(); err != nil {
		return fmt.Errorf("Relay 配置无效：%w", err)
	}
	m.relayMu.Lock()
	m.relay = &cfg
	m.relayMu.Unlock()
	return nil
}

// 旧版环境变量可在第一次保存时由后台接管。
func (m *Manager) currentRelayLocked() relayConfig {
	if m.relay != nil {
		return *m.relay
	}
	token := os.Getenv("GOTUN_HOP_TOKEN")
	cfg := relayConfig{Upstreams: make(map[string]relayUpstream)}
	if !validRelayToken(token) {
		return cfg
	}
	cfg.LocalToken = token
	for _, entry := range os.Environ() {
		key, address, _ := strings.Cut(entry, "=")
		alias, ok := strings.CutPrefix(key, "GOTUN_HOP_")
		if !ok || alias == "TOKEN" || !nodeAlias.MatchString(alias) {
			continue
		}
		if _, err := relayURL(address); err == nil {
			cfg.Upstreams[alias] = relayUpstream{Address: address, Token: token}
		}
	}
	return cfg
}

func (m *Manager) RelaySettings() RelaySettings {
	m.relayMu.RLock()
	defer m.relayMu.RUnlock()
	cfg := m.currentRelayLocked()
	settings := RelaySettings{LocalTokenSet: cfg.LocalToken != "", Upstreams: make([]RelayUpstreamView, 0, len(cfg.Upstreams))}
	for _, alias := range slices.Sorted(maps.Keys(cfg.Upstreams)) {
		settings.Upstreams = append(settings.Upstreams, RelayUpstreamView{Alias: alias, Address: cfg.Upstreams[alias].Address})
	}
	return settings
}

func (m *Manager) SaveRelay(update RelayUpdate) error {
	m.relayMu.Lock()
	defer m.relayMu.Unlock()
	if update.Upstreams == nil {
		return errors.New("请提供完整的上游列表")
	}
	old := m.currentRelayLocked()
	cfg := relayConfig{LocalToken: old.LocalToken, Upstreams: make(map[string]relayUpstream, len(update.Upstreams))}
	if update.LocalToken != nil {
		cfg.LocalToken = *update.LocalToken
	}
	for _, up := range update.Upstreams {
		alias := strings.TrimSpace(up.Alias)
		if _, exists := cfg.Upstreams[alias]; exists {
			return errors.New("上游别名重复")
		}
		cfg.Upstreams[alias] = up.resolve(old.Upstreams[alias])
	}
	if err := cfg.validate(); err != nil {
		return err
	}
	if err := relayFiles.Replace(m.tunDir, old, cfg); err != nil {
		return fmt.Errorf("保存 Relay 配置失败：%w", err)
	}
	m.relay = &cfg
	return nil
}

func (m *Manager) TestRelayUpstream(ctx context.Context, up RelayUpstreamUpdate) error {
	var saved relayUpstream
	if up.Token == "" {
		m.relayMu.RLock()
		saved = m.currentRelayLocked().Upstreams[strings.TrimSpace(up.Alias)]
		m.relayMu.RUnlock()
	}
	target := up.resolve(saved)
	if !validRelayToken(target.Token) {
		return errors.New("请填写至少 24 个可见 ASCII 字符的上游令牌")
	}
	r, err := requestRelayHop(ctx, target, url.Values{"check": {"1"}})
	if err != nil {
		return err
	}
	defer r.Body.Close()
	switch r.StatusCode {
	case http.StatusNoContent:
		if r.Header.Get(RelayCheckHeader) == "1" {
			return nil
		}
		return errors.New("上游未返回有效的 RELAY 测试响应")
	case http.StatusNotFound, http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("上游未通过 RELAY 验证（HTTP %d），请检查管理地址、令牌和上游版本", r.StatusCode)
	default:
		return fmt.Errorf("上游测试返回 HTTP %d", r.StatusCode)
	}
}

func (m *Manager) LocalRelayToken() string {
	m.relayMu.RLock()
	defer m.relayMu.RUnlock()
	if m.relay != nil {
		return m.relay.LocalToken
	}
	return os.Getenv("GOTUN_HOP_TOKEN")
}

func (m *Manager) relayUpstream(alias string) relayUpstream {
	m.relayMu.RLock()
	defer m.relayMu.RUnlock()
	if m.relay != nil {
		return m.relay.Upstreams[alias]
	}
	return relayUpstream{Address: os.Getenv("GOTUN_HOP_" + alias), Token: os.Getenv("GOTUN_HOP_TOKEN")}
}
