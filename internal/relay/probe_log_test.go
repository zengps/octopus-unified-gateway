package relay

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
)

// probeTestChannel 建一条单凭据、单模型、单授权的 Chat 渠道; 返回授权主键与渠道主键。
func probeTestChannel(t *testing.T, baseURL string) (int, int) {
	t.Helper()
	return probeTestChannelWith(t, baseURL, model.ProtocolOpenAIChatCompletion)
}

// probeTestChannelWith 同 probeTestChannel, 授权协议由调用方指定: 非 Chat 协议的渠道, 测活走跨协议转换。
func probeTestChannelWith(t *testing.T, baseURL string, protocol model.Protocol) (int, int) {
	t.Helper()
	return probeTestChannelWithHeaders(t, baseURL, protocol, nil)
}

// probeTestChannelWithHeaders 允许调用方给渠道带上自定义 Header, 用于覆盖测活出站的 Header 行为。
func probeTestChannelWithHeaders(t *testing.T, baseURL string, protocol model.Protocol, headers []model.CustomHeader) (int, int) {
	t.Helper()
	ctx := context.Background()
	channel, err := op.ChannelCreate(&model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{Name: "monitored", Enabled: true, BaseURL: baseURL, CustomHeader: headers},
		Keys:          []model.ChannelKeyConfig{{Name: "primary", Key: "key-primary", Enabled: true}},
		Models:        []string{"claude-sonnet"},
		Grants:        []model.ChannelGrantConfig{{ModelName: "claude-sonnet", KeyName: "primary", Protocols: protocol}},
	}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = op.ChannelDel(channel.ID, ctx) })

	for _, candidate := range op.ChannelGrantCandidates() {
		if candidate.ChannelID == channel.ID {
			return candidate.ID, channel.ID
		}
	}
	t.Fatalf("channel %d has no grant", channel.ID)
	return 0, 0
}

// latestLog 取当前进程内最新的一条日志快照。
func latestLog(t *testing.T) RequestState {
	t.Helper()
	snapshot, stream := OpenRequestStream()
	CloseRequestStream(stream)
	if len(snapshot) == 0 {
		t.Fatal("no log entry was published")
	}
	return snapshot[0] // 快照按 ID 倒序, 最新一条在最前。
}

// TestProbeWritesLogAndStats 是"模型监控也要出现在日志里"的验收面:
// 一次测活打的是真实、计费的上游请求, 因此要与转发一样留下日志与统计 ——
// 日志标出来源为测活, 带渠道/凭据/模型/状态/耗时/用量/费用; 渠道与凭据的统计与健康格同样记上一笔。
func TestProbeWritesLogAndStats(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "probe-log.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Clear)

	var seenUA atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenUA.Store(r.UserAgent())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl","object":"chat.completion","model":"claude-sonnet",
			"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":11,"completion_tokens":3,"total_tokens":14}}`))
	}))
	defer server.Close()

	grantID, channelID := probeTestChannel(t, server.URL)
	// 给上游模型一个单价: 测活是计费请求, 日志与统计里的费用都要按价格算出来, 而不是恒为 0。
	if err := op.LLMBatchSave([]model.LLMInfo{{Name: "claude-sonnet", LLMPrice: model.LLMPrice{Input: 3, Output: 15}}}, context.Background()); err != nil {
		t.Fatal(err)
	}
	before := idSeq.Load()

	result := ProbeChannelGrant(context.Background(), grantID, false)
	if !result.OK {
		t.Fatalf("probe failed: %+v", result)
	}

	if got, _ := seenUA.Load().(string); got != "Octopus/1.0" {
		t.Fatalf("probe upstream UA = %q, want %q", got, "Octopus/1.0")
	}

	if got := idSeq.Load(); got != before+1 {
		t.Fatalf("probe created %d log entries, want exactly 1", got-before)
	}
	entry := latestLog(t)
	if entry.Source != RequestSourceProbe {
		t.Fatalf("log source = %q, want %q", entry.Source, RequestSourceProbe)
	}
	if entry.Status != StatusSuccess {
		t.Fatalf("log status = %q (%s), want success", entry.Status, entry.Error)
	}
	if entry.Model != "claude-sonnet" || entry.TargetModel != "claude-sonnet" {
		t.Fatalf("log model = %q / %q, want the upstream model", entry.Model, entry.TargetModel)
	}
	if !strings.Contains(entry.TargetChannelKey, "monitored") || !strings.Contains(entry.TargetChannelKey, "primary") {
		t.Fatalf("log target = %q, want channel and key names", entry.TargetChannelKey)
	}
	if entry.Usage.PromptTokens != 11 || entry.Usage.CompletionTokens != 3 {
		t.Fatalf("log usage = %+v, want the upstream usage", entry.Usage)
	}
	if entry.Cost <= 0 {
		t.Fatalf("log cost = %v, want the priced usage", entry.Cost)
	}
	if entry.FirstTokenDuration <= 0 || entry.Duration <= 0 {
		t.Fatalf("log timing = %v / %v, want both recorded", entry.FirstTokenDuration, entry.Duration)
	}
	if body, ok := ResponseBody(entry.ID); !ok || !strings.Contains(body, `"content":"hi"`) {
		t.Fatalf("log response body = %q, ok = %v", body, ok)
	}
	// 日志存的是实际发出的请求体: 测活给的 system 与 user 两条消息都要原样在里面。
	var sent struct {
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
	}
	body, ok := RequestBody(entry.ID)
	if !ok || json.Unmarshal([]byte(body), &sent) != nil || len(sent.Messages) != 2 ||
		sent.Messages[0].Role != "system" || sent.Messages[0].Content != probeSystemPrompt ||
		sent.Messages[1].Role != "user" || sent.Messages[1].Content != probeUserPrompt {
		t.Fatalf("log request body = %q, ok = %v", body, ok)
	}

	stats := channelStatsOf(t, channelID)
	if stats.RequestSuccess != 1 || stats.InputCost <= 0 || stats.OutputCost <= 0 {
		t.Fatalf("channel requests = %d/%d cost = %v/%v, want the probe counted once with its cost", stats.RequestSuccess, stats.RequestFailed, stats.InputCost, stats.OutputCost)
	}
	if total := op.StatsTotalGet(); total.RequestSuccess != 1 || total.TimedRequests != 1 {
		t.Fatalf("total stats = %+v, want the probe counted like a relay request", total.StatsMetrics)
	}
	// 健康格是日志之外另一条入口: 12 个五分钟桶, 最新一格在最右。
	if len(stats.Keys) != 1 || len(stats.Health) != 12 {
		t.Fatalf("keys = %d, health = %d", len(stats.Keys), len(stats.Health))
	}
	newest := stats.Health[len(stats.Health)-1]
	if newest.Total != 1 || newest.Success != 1 {
		t.Fatalf("health bucket = %+v, want one successful probe", newest)
	}
	if stats.InFlight != 0 {
		t.Fatalf("in-flight after the probe = %d", stats.InFlight)
	}
}

// TestProbeUserAgentPrecedence 守住测活出站 UA 的默认值与覆盖次序:
// 没有自定义配置时上游看到的是 Octopus, 渠道显式 set/delete User-Agent 仍在发送路径上生效。
// 跨协议分支也要覆盖: 测活复用了转发路径, 两条发送路径各自重建 Header 的方式不同。
func TestProbeUserAgentPrecedence(t *testing.T) {
	cases := []struct {
		name     string
		protocol model.Protocol
		headers  []model.CustomHeader
		wantUA   string
		iq       bool
	}{
		{"chat default", model.ProtocolOpenAIChatCompletion, nil, "Octopus/1.0", false},
		{"chat custom set", model.ProtocolOpenAIChatCompletion, []model.CustomHeader{{HeaderKey: "User-Agent", HeaderValue: "channel-client"}}, "channel-client", false},
		{"chat custom delete", model.ProtocolOpenAIChatCompletion, []model.CustomHeader{{Op: model.CustomHeaderOpDelete, HeaderKey: "User-Agent"}}, "", false},
		{"messages converted default", model.ProtocolAnthropicMessage, nil, "Octopus/1.0", false},
		{"messages converted custom set", model.ProtocolAnthropicMessage, []model.CustomHeader{{HeaderKey: "User-Agent", HeaderValue: "channel-client"}}, "channel-client", false},
		{"iq default", model.ProtocolOpenAIChatCompletion, nil, "Octopus/1.0", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "probe-ua.db"), false); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if err := op.InitCache(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(Clear)

			var seenUA atomic.Value
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seenUA.Store(r.UserAgent())
				w.Header().Set("Content-Type", "application/json")
				if tc.protocol == model.ProtocolAnthropicMessage {
					_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn","usage":{"input_tokens":11,"output_tokens":3}}`))
					return
				}
				_, _ = w.Write([]byte(`{"id":"chatcmpl","object":"chat.completion","model":"claude-sonnet","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":3,"total_tokens":14}}`))
			}))
			defer server.Close()

			grantID, _ := probeTestChannelWithHeaders(t, server.URL, tc.protocol, tc.headers)
			var result ProbeResult
			if tc.iq {
				result = ProbeIQGrant(context.Background(), grantID, DefaultIQQuestionID())
			} else {
				result = ProbeChannelGrant(context.Background(), grantID, false)
			}
			if !result.OK {
				t.Fatalf("probe failed: %+v", result)
			}
			if got, _ := seenUA.Load().(string); got != tc.wantUA {
				t.Fatalf("probe upstream UA = %q, want %q", got, tc.wantUA)
			}
		})
	}
}

// TestProbeFailureIsLoggedNotAutoDisabled 覆盖失败的一侧:
// 上游回 401 时日志记一条失败(带错误正文), 统计记一次失败; 但测活不跑额度规则, 也不会因此停用凭据。
func TestProbeFailureIsLoggedNotAutoDisabled(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "probe-fail.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Clear)

	var hits atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"INVALID_API_KEY"}}`))
	}))
	defer server.Close()

	grantID, channelID := probeTestChannel(t, server.URL)
	// 给渠道配上一条会命中 401 的额度规则: 测活若跑了规则, 凭据就会被停用。
	detail, err := op.ChannelDetailGet(channelID)
	if err != nil {
		t.Fatal(err)
	}
	detail.QuotaRules = []model.QuotaRule{{Status: http.StatusUnauthorized, BodyContains: "invalid_api_key", Action: model.QuotaActionDisableKey}}
	if _, err := op.ChannelUpdate(&detail, context.Background()); err != nil {
		t.Fatal(err)
	}

	result := ProbeChannelGrant(context.Background(), grantID, false)
	if result.OK {
		t.Fatalf("probe reported success against a 401 upstream: %+v", result)
	}

	entry := latestLog(t)
	if entry.Source != RequestSourceProbe || entry.Status != StatusFailed {
		t.Fatalf("log = %q/%q, want a failed probe", entry.Source, entry.Status)
	}
	if !strings.Contains(entry.Error, "INVALID_API_KEY") {
		t.Fatalf("log error = %q, want the upstream body", entry.Error)
	}
	if hits.Load() != 1 {
		t.Fatalf("upstream received %d requests, want 1", hits.Load())
	}

	stats := channelStatsOf(t, channelID)
	if stats.RequestFailed != 1 {
		t.Fatalf("channel failures = %d, want the probe counted once", stats.RequestFailed)
	}
	if len(stats.Keys) != 1 || !stats.Keys[0].Enabled || stats.Keys[0].AutoDisabledReason != "" {
		t.Fatalf("probe ran quota rules and changed the key: %+v", stats.Keys)
	}
}

// TestProbeLogSerializesSource 保证来源字段真的进了状态流 JSON: 界面靠它给测活打标记。
func TestProbeLogSerializesSource(t *testing.T) {
	t.Cleanup(Clear)
	probe := newRequestState(context.Background(), "group", "", 0, model.ProtocolOpenAIChatCompletion, "{}", 0, RequestSourceProbe)
	probe.markFailed(fmt.Errorf("boom"), "", nil)

	encoded, err := json.Marshal(probe)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"source":"probe"`) {
		t.Fatalf("JSON=%s", encoded)
	}
}

// TestProbeOutputLimitBeforeContentIsAlive 覆盖推理模型的测活: 测活额度很小, 推理模型常把它全花在思考上,
// 上游停在输出上限(Chat 的 length, Messages 的 max_tokens)而没写出可见内容 —— 链路是通的, 测活要记成功;
// 同样没有内容、却是正常停下的空回复仍是失败, 不能因为这条放宽就把真坏的渠道测成好的。
func TestProbeOutputLimitBeforeContentIsAlive(t *testing.T) {
	chat := func(finish string) string {
		return `{"id":"chatcmpl","object":"chat.completion","model":"claude-sonnet",
			"choices":[{"index":0,"message":{"role":"assistant","content":""},"finish_reason":"` + finish + `"}],
			"usage":{"prompt_tokens":11,"completion_tokens":256,"total_tokens":267}}`
	}
	messages := func(stop string) string {
		return `{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet",
			"content":[{"type":"text","text":""}],"stop_reason":"` + stop + `",
			"usage":{"input_tokens":11,"output_tokens":256}}`
	}
	messagesStream := func(stop string) string {
		return "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet\",\"content\":[],\"usage\":{\"input_tokens\":11,\"output_tokens\":0}}}\n\n" +
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"" + stop + "\"},\"usage\":{\"output_tokens\":256}}\n\n" +
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	}
	cases := []struct {
		name      string
		protocol  model.Protocol
		streaming bool
		body      string
		wantOK    bool
	}{
		{"chat passthrough stopped at length", model.ProtocolOpenAIChatCompletion, false, chat("length"), true},
		{"chat passthrough empty stop", model.ProtocolOpenAIChatCompletion, false, chat("stop"), false},
		{"messages converted stopped at max_tokens", model.ProtocolAnthropicMessage, false, messages("max_tokens"), true},
		{"messages converted empty end_turn", model.ProtocolAnthropicMessage, false, messages("end_turn"), false},
		{"messages converted stream stopped at max_tokens", model.ProtocolAnthropicMessage, true, messagesStream("max_tokens"), true},
		{"messages converted stream empty end_turn", model.ProtocolAnthropicMessage, true, messagesStream("end_turn"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "probe-limit.db"), false); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if err := op.InitCache(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(Clear)

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.streaming {
					w.Header().Set("Content-Type", "text/event-stream")
				} else {
					w.Header().Set("Content-Type", "application/json")
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			grantID, _ := probeTestChannelWith(t, server.URL, tc.protocol)
			result := ProbeChannelGrant(context.Background(), grantID, tc.streaming)
			if result.OK != tc.wantOK {
				t.Fatalf("probe OK = %v, want %v (message %q)", result.OK, tc.wantOK, result.Message)
			}
		})
	}
}

// 按授权测活(模型监控)的日志标题取这条授权所在的分组名, 与客户端请求进来时的名字同一口径;
// 右边仍是上游模型, 两边才有对照意义; 这条测活不挂在分组下, 分组统计不记它。
func TestGrantProbeLogTitleUsesGroupName(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "probe-group-title.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Clear)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl","object":"chat.completion","model":"claude-sonnet",
			"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`))
	}))
	defer server.Close()

	grantID, _ := probeTestChannel(t, server.URL)
	group, err := op.GroupCreate(&model.GroupCreateRequest{Name: "gpt", Mode: model.GroupModeFailover, RelayConfig: model.DefaultGroupRelayConfig(),
		Items: []model.GroupItemInput{{ChannelGrantID: grantID}}}, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = op.GroupDel(group.ID, context.Background()) })

	if result := ProbeChannelGrant(context.Background(), grantID, false); !result.OK {
		t.Fatalf("probe failed: %+v", result)
	}
	entry := latestLog(t)
	if entry.Model != "gpt" || entry.TargetModel != "claude-sonnet" || entry.GroupID != 0 {
		t.Fatalf("log model / target / group = %q / %q / %d, want gpt / claude-sonnet / 0", entry.Model, entry.TargetModel, entry.GroupID)
	}
}
