package handlers

import (
	"sort"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
)

// fillChannelExits 给全时段渠道列表补上每渠道的出口摘要。读的都是转发路径所用的缓存与设置, 不发任何网络请求。
func fillChannelExits(stats []model.ChannelStats) error {
	globalProxy, err := op.SettingGetString(model.SettingKeyProxyURL)
	if err != nil {
		return err
	}
	accounts := make(map[int]model.Account)
	for _, account := range op.AccountList() {
		accounts[account.ID] = account
	}
	channels := make(map[int]model.Channel)
	for _, channel := range op.ChannelList() {
		channels[channel.ID] = channel
	}
	for i := range stats {
		if channel, ok := channels[stats[i].ChannelID]; ok {
			stats[i].Exits = channelExits(channel, accounts, globalProxy)
		}
	}
	return nil
}

// channelExits 按转发选客户端的同一口径(relay 的 resolveUpstreamClient 与 egressProxy)推出渠道当前会走的出口:
// 防关联隔离渠道只走各 key 所绑账号的出口, 不回落; 其余渠道(含标准档伪装)按渠道开关走直连, 渠道专用代理或全局代理。
// 只看启用的 key; 同一出口去重, 结果按来源, 端点与账号排序。
func channelExits(channel model.Channel, accounts map[int]model.Account, globalProxy string) []model.ChannelExit {
	if _, isolation := normalizedPersonaIsolation(channel); isolation != model.IsolationStrict {
		return []model.ChannelExit{sharedChannelExit(channel, globalProxy)}
	}
	seen := make(map[model.ChannelExit]struct{})
	exits := make([]model.ChannelExit, 0, len(channel.Keys))
	for _, key := range channel.Keys {
		if !key.Enabled {
			continue
		}
		exit := model.ChannelExit{Source: model.ChannelExitUnset}
		if account, ok := accounts[key.AccountID]; ok {
			exit = proxyExit(model.ChannelExitAccount, account.ProxyURL)
			exit.Account = account.Name
		}
		if _, dup := seen[exit]; dup {
			continue
		}
		seen[exit] = struct{}{}
		exits = append(exits, exit)
	}
	sort.Slice(exits, func(i, j int) bool {
		a, b := exits[i], exits[j]
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		if a.Endpoint != b.Endpoint {
			return a.Endpoint < b.Endpoint
		}
		return a.Account < b.Account
	})
	return exits
}

// sharedChannelExit 是非防关联渠道的唯一出口: 所有 key 共用渠道这一份代理配置。
func sharedChannelExit(channel model.Channel, globalProxy string) model.ChannelExit {
	switch {
	case !channel.Proxy:
		return model.ChannelExit{Source: model.ChannelExitDirect}
	case channel.ChannelProxy != "":
		return proxyExit(model.ChannelExitChannel, channel.ChannelProxy)
	default:
		return proxyExit(model.ChannelExitGlobal, globalProxy)
	}
}

// proxyExit 把代理地址化成去凭据的端点; 地址为空或解析不出主机时转发会在本地报错, 记为 unset。
func proxyExit(source, proxyURL string) model.ChannelExit {
	endpoint := egressProxyEndpoint(proxyURL)
	if endpoint == "" {
		return model.ChannelExit{Source: model.ChannelExitUnset}
	}
	return model.ChannelExit{Source: source, Endpoint: endpoint}
}
