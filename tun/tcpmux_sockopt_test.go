package tun

import (
	"testing"
)

func TestResolveTCPMuxNotsentLowat(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want int
	}{
		{name: "空配置走默认128KiB", raw: "", want: defaultTCPMuxNotsentLowat},
		{name: "仅含head走默认128KiB", raw: `{"head":"abc"}`, want: defaultTCPMuxNotsentLowat},
		{name: "显式零值走默认128KiB", raw: `{"head":"abc","notsent_lowat":0}`, want: defaultTCPMuxNotsentLowat},
		{name: "自定义32KiB", raw: `{"notsent_lowat":32768}`, want: 32768},
		{name: "负数关闭", raw: `{"notsent_lowat":-1}`, want: 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inCfg, err := parseProtoConfig(tc.raw, InProtoTCPMux{})
			if err != nil {
				t.Fatalf("parse InProtoTCPMux: %v", err)
			}
			if got := resolveTCPMuxNotsentLowat(inCfg.NotsentLowat); got != tc.want {
				t.Fatalf("InProtoTCPMux lowat = %d, want %d", got, tc.want)
			}

			outCfg, err := parseProtoConfig(tc.raw, OutProtoTCPMux{})
			if err != nil {
				t.Fatalf("parse OutProtoTCPMux: %v", err)
			}
			if got := resolveTCPMuxNotsentLowat(outCfg.NotsentLowat); got != tc.want {
				t.Fatalf("OutProtoTCPMux lowat = %d, want %d", got, tc.want)
			}
		})
	}
}
