package relay

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/gin-gonic/gin"
	"github.com/looplj/axonhub/llm"
)

// relayTestDB 为一个测试准备独立的临时 SQLite 与缓存, 结束时关闭并清掉进程内请求记录。
func relayTestDB(t *testing.T) {
	t.Helper()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "relay.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := op.InitCache(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Clear)
}

// relayTestMember 建一个指向本地假上游的渠道, 返回渠道主键与可作分组成员的授权主键。
func relayTestMember(t *testing.T, name, baseURL string, protocol model.Protocol) (int, int) {
	t.Helper()
	ctx := context.Background()
	channel, err := op.ChannelCreate(&model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{Name: name, Enabled: true, BaseURL: baseURL},
		Keys:          []model.ChannelKeyConfig{{Name: "test", Key: "local-mock-key", Enabled: true}},
		Models:        []string{"model"},
		Grants:        []model.ChannelGrantConfig{{ModelName: "model", KeyName: "test", Protocols: protocol}},
	}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = op.ChannelDel(channel.ID, ctx) })
	for _, grant := range op.ChannelGrantCandidates() {
		if grant.ChannelID == channel.ID {
			return channel.ID, grant.ID
		}
	}
	t.Fatalf("no grant for channel %s", name)
	return 0, 0
}

// relayTestGroup 建一个故障转移分组, 成员顺序即优先级。
func relayTestGroup(t *testing.T, name string, config model.GroupRelayConfig, grants ...int) *model.Group {
	t.Helper()
	ctx := context.Background()
	items := make([]model.GroupItemInput, len(grants))
	for i, grant := range grants {
		items[i] = model.GroupItemInput{ChannelGrantID: grant}
	}
	group, err := op.GroupCreate(&model.GroupCreateRequest{Name: name, Mode: model.GroupModeFailover, RelayConfig: config, Items: items}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = op.GroupDel(group.ID, ctx) })
	t.Cleanup(func() { ResetRouteState(group.ID) })
	return group
}

// relayTestState 取指定分组最近一个请求的进程内状态。
func relayTestState(t *testing.T, groupName string) RequestState {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	var found *RequestState
	for _, request := range requests {
		if request.Model == groupName && (found == nil || request.ID > found.ID) {
			found = request
		}
	}
	if found == nil {
		t.Fatalf("no request recorded for group %s", groupName)
	}
	return *found
}

// relayTestServer 是计数的本地假上游: 每次请求按 reply 写回固定正文。
func relayTestServer(t *testing.T, hits *atomic.Int32, contentType, reply string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write([]byte(reply))
	}))
	t.Cleanup(server.Close)
	return server
}

// emptyReplyWire 是各协议"格式完整但一个内容都没有"的回复: 走到了终态, 文本为空, 没有工具调用也没有思维。
func emptyReplyWire(format llm.APIFormat, streaming bool) string {
	if !streaming {
		return `{"id":"msg_empty","type":"message","role":"assistant","model":"model","content":[],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":12,"output_tokens":0}}`
	}
	switch format {
	case llm.APIFormatOpenAIChatCompletion:
		return `data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"model","choices":[{"index":0,"delta":{"role":"assistant","content":""},"finish_reason":null}]}` + "\n\n" +
			`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n" +
			`data: {"id":"c1","object":"chat.completion.chunk","created":1,"model":"model","choices":[],"usage":{"prompt_tokens":12,"completion_tokens":0,"total_tokens":12}}` + "\n\n" +
			"data: [DONE]\n\n"
	case llm.APIFormatOpenAIResponse:
		message := `{"id":"msg_e","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"","annotations":[]}]}`
		return `event: response.created` + "\n" + `data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_e","object":"response","created_at":1,"status":"in_progress","model":"model","output":[]}}` + "\n\n" +
			`event: response.output_item.added` + "\n" + `data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"msg_e","type":"message","role":"assistant","status":"in_progress","content":[]}}` + "\n\n" +
			`event: response.content_part.added` + "\n" + `data: {"type":"response.content_part.added","sequence_number":2,"output_index":0,"item_id":"msg_e","content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}` + "\n\n" +
			`event: response.output_text.done` + "\n" + `data: {"type":"response.output_text.done","sequence_number":3,"output_index":0,"item_id":"msg_e","content_index":0,"text":""}` + "\n\n" +
			`event: response.content_part.done` + "\n" + `data: {"type":"response.content_part.done","sequence_number":4,"output_index":0,"item_id":"msg_e","content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}` + "\n\n" +
			`event: response.output_item.done` + "\n" + `data: {"type":"response.output_item.done","sequence_number":5,"output_index":0,"item":` + message + `}` + "\n\n" +
			`event: response.completed` + "\n" + `data: {"type":"response.completed","sequence_number":6,"response":{"id":"resp_e","object":"response","created_at":1,"status":"completed","model":"model","output":[` + message + `],"usage":{"input_tokens":12,"output_tokens":0,"total_tokens":12}}}` + "\n\n"
	default:
		return "event: message_start\n" + `data: {"type":"message_start","message":{"id":"msg_e","type":"message","role":"assistant","model":"model","content":[],"stop_reason":null,"usage":{"input_tokens":12,"output_tokens":0}}}` + "\n\n" +
			"event: content_block_start\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
			"event: content_block_stop\n" + `data: {"type":"content_block_stop","index":0}` + "\n\n" +
			"event: message_delta\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":0}}` + "\n\n" +
			"event: message_stop\n" + `data: {"type":"message_stop"}` + "\n\n"
	}
}

// TestForwardEmptyReplyFailsOver 是空回复拦截的验收: 成员 1 回了一条格式完整却没有任何内容的回复,
// 它必须按一次成员失败计(换成员, 不记成功), 客户端拿到的是成员 2 的真实内容, 且只有成员 2 的那一份。
func TestForwardEmptyReplyFailsOver(t *testing.T) {
	relayTestDB(t)
	for _, tc := range []struct {
		name      string
		format    llm.APIFormat
		protocol  model.Protocol
		streaming bool
	}{
		{"anthropic_stream", llm.APIFormatAnthropicMessage, model.ProtocolAnthropicMessage, true},
		{"chat_stream", llm.APIFormatOpenAIChatCompletion, model.ProtocolOpenAIChatCompletion, true},
		{"responses_stream", llm.APIFormatOpenAIResponse, model.ProtocolOpenAIResponse, true},
		{"anthropic_nonstream", llm.APIFormatAnthropicMessage, model.ProtocolAnthropicMessage, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			contentType, real := "text/event-stream", conversionTestStream(tc.format, false, true)
			if !tc.streaming {
				contentType, real = "application/json", string(conversionTestJSON(conversionTestResponse(tc.format, false)))
			}
			var emptyHits, realHits atomic.Int32
			emptyServer := relayTestServer(t, &emptyHits, contentType, emptyReplyWire(tc.format, tc.streaming))
			realServer := relayTestServer(t, &realHits, contentType, real)
			emptyChannel, emptyGrant := relayTestMember(t, "empty-"+tc.name, emptyServer.URL, tc.protocol)
			realChannel, realGrant := relayTestMember(t, "real-"+tc.name, realServer.URL, tc.protocol)
			config := model.DefaultGroupRelayConfig()
			config.MemberMaxAttempts = 1
			config.HoldOnTotalFailure = false
			group := relayTestGroup(t, "empty-reply-"+tc.name, config, emptyGrant, realGrant)

			body := conversionTestRequest(tc.format, tc.streaming, false)
			body["model"] = group.Name
			clientCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/test", strings.NewReader(string(conversionTestJSON(body)))).WithContext(clientCtx)
			c.Request.Header.Set("Content-Type", "application/json")
			Forward(tc.format)(c)

			if recorder.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
			}
			if emptyHits.Load() != 1 || realHits.Load() != 1 {
				t.Fatalf("upstream sends: empty member %d, real member %d; want 1 each", emptyHits.Load(), realHits.Load())
			}
			got := recorder.Body.String()
			if !strings.Contains(got, "Hello") || !strings.Contains(got, "back") {
				t.Fatalf("client did not get member 2's content: %s", got)
			}
			// 空回复的启动事件不能漏给客户端: 客户端只能看到成员 2 的那一份回复。
			for _, marker := range []string{"msg_e", "resp_e", "msg_empty", `"id":"c1"`} {
				if strings.Contains(got, marker) {
					t.Fatalf("empty member's events leaked to the client (%s): %s", marker, got)
				}
			}

			emptyStats, err := op.ChannelGet(emptyChannel)
			if err != nil {
				t.Fatal(err)
			}
			if emptyStats.RequestFailed != 1 || emptyStats.RequestSuccess != 0 {
				t.Fatalf("empty member must be recorded as failed, got %+v", emptyStats.StatsMetrics)
			}
			realStats, err := op.ChannelGet(realChannel)
			if err != nil {
				t.Fatal(err)
			}
			if realStats.RequestSuccess != 1 || realStats.RequestFailed != 0 {
				t.Fatalf("real member must be recorded as success, got %+v", realStats.StatsMetrics)
			}
			state := relayTestState(t, group.Name)
			if state.Status != StatusSuccess {
				t.Fatalf("request status=%s error=%s", state.Status, state.Error)
			}
			if len(state.RetryErrors) != 1 || !strings.Contains(state.RetryErrors[0].Error, llm.ErrEmptyResponse.Error()) {
				t.Fatalf("empty reply not in retry history: %+v", state.RetryErrors)
			}
			if route := RouteStateOf(*group); route.Cooldowns[group.Items[0].ID] == 0 {
				t.Fatalf("empty member was not put into cooldown: %+v", route)
			}
		})
	}
}

// TestForwardEmptyReplyNeverSucceeds 只有空回复成员时, 请求绝不能以成功收尾(关掉挂住等待, 看终态)。
func TestForwardEmptyReplyNeverSucceeds(t *testing.T) {
	relayTestDB(t)
	var hits atomic.Int32
	server := relayTestServer(t, &hits, "text/event-stream", emptyReplyWire(llm.APIFormatAnthropicMessage, true))
	channelID, grant := relayTestMember(t, "only-empty", server.URL, model.ProtocolAnthropicMessage)
	config := model.DefaultGroupRelayConfig()
	config.MemberMaxAttempts = 2
	config.MemberRetryIntervalSeconds = 1
	config.HoldOnTotalFailure = false
	group := relayTestGroup(t, "only-empty", config, grant)

	body := conversionTestRequest(llm.APIFormatAnthropicMessage, true, false)
	body["model"] = group.Name
	clientCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/test", strings.NewReader(string(conversionTestJSON(body)))).WithContext(clientCtx)
	c.Request.Header.Set("Content-Type", "application/json")
	Forward(llm.APIFormatAnthropicMessage)(c)

	if recorder.Code != http.StatusBadGateway {
		t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), "message_start") {
		t.Fatalf("empty stream was committed to the client: %s", recorder.Body.String())
	}
	if hits.Load() != 2 {
		t.Fatalf("upstream sends=%d, want the member budget (2)", hits.Load())
	}
	stats, err := op.ChannelGet(channelID)
	if err != nil {
		t.Fatal(err)
	}
	if stats.RequestSuccess != 0 || stats.RequestFailed != 2 {
		t.Fatalf("empty replies counted as success: %+v", stats.StatsMetrics)
	}
	if state := relayTestState(t, group.Name); state.Status != StatusFailed || !strings.Contains(state.Error, llm.ErrEmptyResponse.Error()) {
		t.Fatalf("request status=%s error=%s", state.Status, state.Error)
	}
}
