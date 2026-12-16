package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

// truncatedStreamWire 是"已经吐出正文, 还没到终态就断掉"的上游流: 只有开头和一段文本增量。
func truncatedStreamWire(format llm.APIFormat) string {
	switch format {
	case llm.APIFormatOpenAIChatCompletion:
		return `data: {"id":"c2","object":"chat.completion.chunk","created":1,"model":"model","choices":[{"index":0,"delta":{"role":"assistant","content":"partial"},"finish_reason":null}]}` + "\n\n"
	case llm.APIFormatOpenAIResponse:
		return `event: response.created` + "\n" + `data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_t","object":"response","created_at":1,"status":"in_progress","model":"model","output":[]}}` + "\n\n" +
			`event: response.output_text.delta` + "\n" + `data: {"type":"response.output_text.delta","sequence_number":1,"output_index":0,"item_id":"msg_t","content_index":0,"delta":"partial"}` + "\n\n"
	default:
		return "event: message_start\n" + `data: {"type":"message_start","message":{"id":"msg_t","type":"message","role":"assistant","model":"model","content":[],"stop_reason":null,"usage":{"input_tokens":12,"output_tokens":0}}}` + "\n\n" +
			"event: content_block_start\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
			"event: content_block_delta\n" + `data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"partial"}}` + "\n\n"
	}
}

// parseSSEEvents 把客户端收到的 SSE 正文解析成事件序列: 断言按 event/data 字段判定,
// 不依赖 "event:" 后有没有空格这类书写差异(两种写法都是合法 SSE)。
func parseSSEEvents(t *testing.T, body string) []*httpclient.StreamEvent {
	t.Helper()
	decoder := httpclient.NewDefaultSSEDecoder(context.Background(), io.NopCloser(strings.NewReader(body)))
	defer decoder.Close()
	var events []*httpclient.StreamEvent
	for decoder.Next() {
		if event := decoder.Current(); event != nil {
			events = append(events, event)
		}
	}
	if err := decoder.Err(); err != nil {
		t.Fatalf("client stream is not valid SSE: %v\n%s", err, body)
	}
	return events
}

// TestForwardPassthroughMidStreamFailureSendsErrorEvent 同协议透传的流已经提交后上游断开:
// 客户端必须收到一个协议错误事件作为结尾(而不是流悄悄结束), 且本层不补任何伪造的收尾(message_stop, content_block_stop, [DONE])。
func TestForwardPassthroughMidStreamFailureSendsErrorEvent(t *testing.T) {
	relayTestDB(t)
	for _, tc := range []struct {
		name     string
		format   llm.APIFormat
		protocol model.Protocol
		forbid   []string // 本层不得伪造的收尾帧。
	}{
		{"anthropic", llm.APIFormatAnthropicMessage, model.ProtocolAnthropicMessage, []string{"message_stop", "content_block_stop", "message_delta"}},
		{"chat", llm.APIFormatOpenAIChatCompletion, model.ProtocolOpenAIChatCompletion, []string{"[DONE]", "finish_reason\":\"stop"}},
		{"responses", llm.APIFormatOpenAIResponse, model.ProtocolOpenAIResponse, []string{"response.completed", "response.output_text.done"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int32
			server := relayTestServer(t, &hits, "text/event-stream", truncatedStreamWire(tc.format))
			channelID, grant := relayTestMember(t, "truncated-"+tc.name, server.URL, tc.protocol)
			config := model.DefaultGroupRelayConfig()
			config.MemberMaxAttempts = 1
			config.HoldOnTotalFailure = false
			group := relayTestGroup(t, "truncated-"+tc.name, config, grant)

			body := conversionTestRequest(tc.format, true, false)
			body["model"] = group.Name
			clientCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/test", strings.NewReader(string(conversionTestJSON(body)))).WithContext(clientCtx)
			c.Request.Header.Set("Content-Type", "application/json")
			Forward(tc.format)(c)

			got := recorder.Body.String()
			if recorder.Code != http.StatusOK || !strings.Contains(got, "partial") {
				t.Fatalf("stream was not committed: status=%d body=%s", recorder.Code, got)
			}
			if hits.Load() != 1 {
				t.Fatalf("committed stream was retried: %d upstream sends", hits.Load())
			}
			// 按 SSE 字段解析: 已提交的内容在前, 最后一个事件是客户端协议认得的错误事件。
			events := parseSSEEvents(t, got)
			if len(events) < 2 {
				t.Fatalf("want the committed content and a trailing error event: %s", got)
			}
			final := events[len(events)-1]
			// Chat 的错误分片没有独立事件名, 靠正文里的 error 字段; Messages 与 Responses 用 event: error。
			if tc.format == llm.APIFormatOpenAIChatCompletion {
				if final.Type != "" {
					t.Fatalf("chat error frame must not carry an event name, got %q: %s", final.Type, got)
				}
			} else if final.Type != "error" {
				t.Fatalf("final event is not the error frame (type=%q): %s", final.Type, got)
			}
			if !bytes.Contains(final.Data, []byte("upstream stream ended before terminal event")) {
				t.Fatalf("error frame lacks the failure reason: %s", final.Data)
			}
			var payload map[string]any
			if err := json.Unmarshal(final.Data, &payload); err != nil || (payload["error"] == nil && payload["type"] != "error") {
				t.Fatalf("error frame is not a protocol error payload: err=%v data=%s", err, final.Data)
			}
			committedContent := false
			for _, event := range events[:len(events)-1] {
				if bytes.Contains(event.Data, []byte("partial")) {
					committedContent = true
				}
				for _, fabricated := range tc.forbid {
					if event.Type == fabricated || bytes.Contains(event.Data, []byte(fabricated)) {
						t.Fatalf("gateway fabricated a terminal frame %q: %s", fabricated, got)
					}
				}
			}
			if !committedContent {
				t.Fatalf("committed content missing before the error event: %s", got)
			}
			state := relayTestState(t, group.Name)
			if state.Status != StatusFailed || !strings.Contains(state.Error, "terminal event") {
				t.Fatalf("request status=%s error=%s", state.Status, state.Error)
			}
			if route := RouteStateOf(*group); route.Cooldowns[group.Items[0].ID] == 0 {
				t.Fatalf("member was not penalized for the broken stream: %+v (channel %d)", route, channelID)
			}
		})
	}
}
