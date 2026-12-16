package handlers

import (
	"reflect"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

// TestChannelExits 守渠道列表出口列的口径: 它必须与转发实际选的出口一致, 否则列表会把走代理的渠道显示成直连,
// 或把防关联渠道的账号出口错报成渠道代理。另守两点: 出口里不能带代理凭据, 停用的 key 不参与。
func TestChannelExits(t *testing.T) {
	accounts := map[int]model.Account{
		1: {ID: 1, Name: "alpha", ProxyURL: "http://bob:pw@127.0.0.1:18080"},
		2: {ID: 2, Name: "beta", ProxyURL: "socks5://127.0.0.1:18081"},
		3: {ID: 3, Name: "gamma"},
		4: {ID: 4, Name: "delta", ProxyURL: "http://127.0.0.1:18082"},
	}
	key := func(account int, enabled bool) model.ChannelKey {
		return model.ChannelKey{ChannelKeyConfig: model.ChannelKeyConfig{Enabled: enabled, AccountID: account}}
	}
	channel := func(persona, isolation string, proxy bool, channelProxy string, keys ...model.ChannelKey) model.Channel {
		return model.Channel{ChannelConfig: model.ChannelConfig{Persona: persona, Isolation: isolation, Proxy: proxy, ChannelProxy: channelProxy}, Keys: keys}
	}
	const global = "http://127.0.0.1:18083"
	cases := []struct {
		name    string
		channel model.Channel
		global  string
		want    []model.ChannelExit
	}{
		{
			name: "防关联渠道只按账号出口, 不看渠道代理; 同出口去重, 停用 key 不算, 无出口账号与未绑定 key 记未配置",
			channel: channel(model.PersonaClaudeCode, model.IsolationStrict, true, "http://127.0.0.1:9999",
				key(1, true), key(1, true), key(2, true), key(3, true), key(4, false), key(0, true)),
			global: global,
			want: []model.ChannelExit{
				{Source: model.ChannelExitAccount, Endpoint: "http://127.0.0.1:18080", Account: "alpha"},
				{Source: model.ChannelExitAccount, Endpoint: "socks5://127.0.0.1:18081", Account: "beta"},
				{Source: model.ChannelExitUnset},
				{Source: model.ChannelExitUnset, Account: "gamma"},
			},
		},
		{
			name:    "标准档伪装关掉代理就是直连, 不因绑了账号改走账号出口",
			channel: channel(model.PersonaCodexCLI, model.IsolationStandard, false, "", key(1, true)),
			global:  global,
			want:    []model.ChannelExit{{Source: model.ChannelExitDirect}},
		},
		{
			name:    "标准档伪装走渠道代理, 端点去掉凭据",
			channel: channel(model.PersonaClaudeCode, model.IsolationStandard, true, "http://u:p@127.0.0.1:18083", key(1, true)),
			global:  global,
			want:    []model.ChannelExit{{Source: model.ChannelExitChannel, Endpoint: "http://127.0.0.1:18083"}},
		},
		{
			name:    "不伪装且未填渠道代理时走全局代理",
			channel: channel(model.PersonaNone, model.IsolationStandard, true, ""),
			global:  global,
			want:    []model.ChannelExit{{Source: model.ChannelExitGlobal, Endpoint: "http://127.0.0.1:18083"}},
		},
		{
			name:    "全局代理也为空时记未配置, 而不是直连",
			channel: channel(model.PersonaNone, model.IsolationStandard, true, ""),
			global:  "",
			want:    []model.ChannelExit{{Source: model.ChannelExitUnset}},
		},
		{
			name:    "旧行没有伪装与隔离字段时按标准档",
			channel: channel("", "", false, ""),
			global:  global,
			want:    []model.ChannelExit{{Source: model.ChannelExitDirect}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := channelExits(tc.channel, accounts, tc.global); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("channelExits() = %+v, want %+v", got, tc.want)
			}
		})
	}
}
