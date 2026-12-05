package tun

import (
	"encoding/json"
	"errors"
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
