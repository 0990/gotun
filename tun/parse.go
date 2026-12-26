package tun

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// 解析 tcp@0.0.0.0:80，拒绝多余的分隔符。
func parseProtocol(s string) (protocol, string, error) {
	name, addr, ok := strings.Cut(s, "@")
	if !ok || strings.Contains(addr, "@") {
		return 0, "", errors.New("invalid listen protocol")
	}
	proto, err := toProtocol(name)
	if err != nil {
		return 0, "", err
	}
	return proto, addr, nil
}

func parseExtend(s string) (Extend, error) {
	var extend Extend
	err := json.Unmarshal([]byte(s), &extend)
	if err != nil {
		return Extend{}, nil
	}
	return extend, nil
}

// TCPMux 拨出端单独解析，区分省略字段和显式的非法值，避免错误配置静默回退。
func parseTCPMuxExtend(raw string) (Extend, error) {
	ext := Extend{MuxMinConn: 2, MuxMaxConn: 50}
	if strings.TrimSpace(raw) == "" {
		return ext, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &fields); err != nil || fields == nil {
		return Extend{}, errors.New("TCPMux 扩展配置必须为 JSON 对象")
	}
	if err := json.Unmarshal([]byte(raw), &ext); err != nil {
		return Extend{}, fmt.Errorf("TCPMux 扩展配置无效: %w", err)
	}
	for _, key := range []string{"mux_min_conn", "mux_max_conn", "mux_conn"} {
		if string(fields[key]) == "null" {
			return Extend{}, fmt.Errorf("%s 不能为空", key)
		}
	}
	if fields["mux_min_conn"] == nil && fields["mux_max_conn"] == nil && fields["mux_conn"] != nil {
		ext.MuxMinConn, ext.MuxMaxConn = ext.MuxConn, ext.MuxConn
	}
	ext.MuxConn = 0
	if ext.MuxMinConn < 1 || ext.MuxMaxConn < ext.MuxMinConn {
		return Extend{}, errors.New("TCPMux 连接数必须满足 1 ≤ mux_min_conn ≤ mux_max_conn")
	}
	return ext, nil
}
