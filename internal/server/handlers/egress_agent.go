package handlers

import (
	"net/http"
	"strings"
	"sync"

	"github.com/bestruirui/octopus/internal/egress/claude"
	"github.com/bestruirui/octopus/internal/egress/codex"
	"github.com/bestruirui/octopus/internal/egress/profiles"
	"github.com/bestruirui/octopus/internal/model"
)

// User-Agent 来源: 出口页据此说清上游实际看到的是哪一个 UA。
const (
	egressAgentProfile = "profile" // 伪装模板抓包里的值, 伪装传输原样发出, 渠道自定义 Header 不参与
	egressAgentCustom  = "custom"  // 不伪装渠道的自定义 Header 设定的值
	egressAgentRemoved = "removed" // 不伪装渠道的自定义 Header 删掉了 User-Agent, 不发送
	egressAgentClient  = "client"  // 不伪装渠道原样转发客户端的 UA; 测活时是 Octopus/1.0
)

// egressAgentCache 按模板缓存抓包里的 User-Agent: 状态页每 5 秒轮询一次, 抓包文件不必每次重读。
// 键含抓包路径与覆盖项, 模板改了自然换键; 读失败不缓存, 文件补上后下一次轮询就能读到。
var egressAgentCache = struct {
	sync.Mutex
	byKey map[string]string
}{byKey: make(map[string]string)}

// egressProfileUserAgent 给出伪装模板实际发出的 User-Agent, 与传输构造时读的是同一份抓包:
// Claude 按抓包请求头原样重放, Codex 取 static_headers(含覆盖项)。
func egressProfileUserAgent(entry profiles.Entry) string {
	key := entry.Family + "\x00" + entry.Capture + "\x00" + string(entry.Overrides)
	egressAgentCache.Lock()
	agent, ok := egressAgentCache.byKey[key]
	egressAgentCache.Unlock()
	if ok {
		return agent
	}
	switch entry.Family {
	case profiles.FamilyClaudeCode:
		profile, err := claude.LoadProfile(entry.Capture)
		if err != nil {
			return ""
		}
		for _, header := range profile.HeaderOrder {
			if strings.EqualFold(header.Name, "User-Agent") {
				agent = header.Value
				break
			}
		}
	case profiles.FamilyCodexCLI:
		profile, err := codex.LoadProfile(entry.Capture, entry.Overrides)
		if err != nil {
			return ""
		}
		for name, value := range profile.StaticHeaders {
			if strings.EqualFold(name, "User-Agent") {
				agent = value
				break
			}
		}
	default:
		return ""
	}
	egressAgentCache.Lock()
	egressAgentCache.byKey[key] = agent
	egressAgentCache.Unlock()
	return agent
}

// egressChannelAgent 给出一条渠道发给上游的 User-Agent 与来源, 规则与转发路径一致:
// 伪装渠道用模板抓包值; 不伪装渠道按自定义 Header 的顺序取最后一条生效的 User-Agent 操作
// (delete 删除, 空值 set 跳过, 同 model.ApplyCustomHeaders), 没有就原样转发客户端的 UA。
func egressChannelAgent(channel model.Channel) (string, string) {
	persona, _ := normalizedPersonaIsolation(channel)
	if persona != model.PersonaNone {
		entry, err := egressPersonaProfile(persona, channel.PersonaProfile)
		if err != nil {
			return "", egressAgentProfile
		}
		return egressProfileUserAgent(entry), egressAgentProfile
	}
	agent, source := "", egressAgentClient
	for _, header := range channel.CustomHeader {
		if http.CanonicalHeaderKey(strings.TrimSpace(header.HeaderKey)) != "User-Agent" {
			continue
		}
		if header.Op == model.CustomHeaderOpDelete {
			agent, source = "", egressAgentRemoved
			continue
		}
		if header.HeaderValue == "" {
			continue
		}
		agent, source = header.HeaderValue, egressAgentCustom
	}
	return agent, source
}
