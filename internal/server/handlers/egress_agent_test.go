package handlers

import (
	"testing"

	"github.com/bestruirui/octopus/internal/model"
)

// TestEgressChannelAgent 守出口页 UA 列与转发路径的口径一致: 不伪装渠道按自定义 Header 顺序取最后一条生效的
// User-Agent 操作(delete 删除, 空值 set 不算), 没有就透传客户端; 伪装渠道一律记为模板来源, 自定义 Header 不参与。
// 两边口径一旦分叉, 页面会把实际不发或被改写的 UA 报成透传。
func TestEgressChannelAgent(t *testing.T) {
	set := func(key, value string) model.CustomHeader {
		return model.CustomHeader{HeaderKey: key, HeaderValue: value}
	}
	del := func(key string) model.CustomHeader {
		return model.CustomHeader{Op: model.CustomHeaderOpDelete, HeaderKey: key}
	}
	cases := []struct {
		name       string
		persona    string
		headers    []model.CustomHeader
		wantAgent  string
		wantSource string
	}{
		{"无自定义透传客户端", model.PersonaNone, nil, "", egressAgentClient},
		{"只改别的头仍透传", model.PersonaNone, []model.CustomHeader{set("X-Title", "omp")}, "", egressAgentClient},
		{"自定义设定, 键名大小写与空白不敏感", model.PersonaNone, []model.CustomHeader{set(" user-agent ", "claude-cli/2.1.278 (external, cli)")}, "claude-cli/2.1.278 (external, cli)", egressAgentCustom},
		{"删除即不发送", model.PersonaNone, []model.CustomHeader{del("User-Agent")}, "", egressAgentRemoved},
		{"后面的设定覆盖前面的删除", model.PersonaNone, []model.CustomHeader{del("User-Agent"), set("User-Agent", "a/1")}, "a/1", egressAgentCustom},
		{"后面的删除覆盖前面的设定", model.PersonaNone, []model.CustomHeader{set("User-Agent", "a/1"), del("User-Agent")}, "", egressAgentRemoved},
		{"空值设定不算, 前一条仍生效", model.PersonaNone, []model.CustomHeader{set("User-Agent", "a/1"), set("User-Agent", "")}, "a/1", egressAgentCustom},
		{"旧数据 persona 为空按不伪装", "", []model.CustomHeader{set("User-Agent", "a/1")}, "a/1", egressAgentCustom},
		{"伪装渠道不看自定义 Header", model.PersonaClaudeCode, []model.CustomHeader{set("User-Agent", "a/1")}, "", egressAgentProfile},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agent, source := egressChannelAgent(model.Channel{ChannelConfig: model.ChannelConfig{Persona: tc.persona, CustomHeader: tc.headers}})
			if source != tc.wantSource || (tc.wantSource != egressAgentProfile && agent != tc.wantAgent) {
				t.Fatalf("agent, source = %q, %q; want %q, %q", agent, source, tc.wantAgent, tc.wantSource)
			}
		})
	}
}
