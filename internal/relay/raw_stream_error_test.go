package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/gin-gonic/gin"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
)

// TestForwardRetainsRawUpstreamStreamError checks the request log, retry history,
// and stored response body both before and after content commits, including
// cross-protocol conversion. Every upstream here is an isolated local fake.
func TestForwardRetainsRawUpstreamStreamError(t *testing.T) {
	relayTestDB(t)
	for _, tc := range []struct {
		name     string
		format   llm.APIFormat
		protocol model.Protocol
		event    string
		data     string
	}{
		{"anthropic_error", llm.APIFormatAnthropicMessage, model.ProtocolAnthropicMessage, "error", `{"type":"error","error":{"type":"overloaded_error","message":"station says please wait"},"station_trace":"station-trace-42"}`},
		{"responses_error", llm.APIFormatOpenAIResponse, model.ProtocolOpenAIResponse, "error", `{"type":"error","error":{"type":"server_error","code":"station_busy","message":"station says please wait"},"station_trace":"station-trace-42"}`},
		{"responses_failed", llm.APIFormatOpenAIResponse, model.ProtocolOpenAIResponse, "response.failed", `{"type":"response.failed","response":{"id":"resp_failure","object":"response","status":"failed","model":"model","output":[],"error":{"type":"server_error","code":"station_busy","message":"station says please wait"}},"station_trace":"station-trace-42"}`},
	} {
		for _, committed := range []bool{false, true} {
			for _, converted := range []bool{false, true} {
				name := fmt.Sprintf("%s/committed=%t/converted=%t", tc.name, committed, converted)
				t.Run(name, func(t *testing.T) {
					clientFormat := tc.format
					if converted {
						clientFormat = llm.APIFormatAnthropicMessage
						if tc.format == clientFormat {
							clientFormat = llm.APIFormatOpenAIResponse
						}
					}
					wire := "event:" + tc.event + "\ndata: " + tc.data + "\n\n"
					if committed {
						wire = truncatedStreamWire(tc.format) + wire
					}
					var hits atomic.Int32
					server := relayTestServer(t, &hits, "text/event-stream", wire)
					_, grant := relayTestMember(t, name, server.URL, tc.protocol)
					config := model.DefaultGroupRelayConfig()
					config.MemberMaxAttempts = 1
					config.HoldOnTotalFailure = false
					group := relayTestGroup(t, name, config, grant)
					body := conversionTestRequest(clientFormat, true, false)
					body["model"] = group.Name
					clientCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
					defer cancel()
					recorder := httptest.NewRecorder()
					c, _ := gin.CreateTestContext(recorder)
					c.Request = httptest.NewRequest(http.MethodPost, "/test", strings.NewReader(string(conversionTestJSON(body)))).WithContext(clientCtx)
					c.Request.Header.Set("Content-Type", "application/json")
					Forward(clientFormat)(c)
					wantStatus := http.StatusBadGateway
					if committed {
						wantStatus = http.StatusOK
					}
					if recorder.Code != wantStatus || hits.Load() != 1 {
						t.Fatalf("status=%d sends=%d body=%s", recorder.Code, hits.Load(), recorder.Body.String())
					}
					state := relayTestState(t, group.Name)
					if state.Status != StatusFailed {
						t.Fatalf("status=%s error=%s", state.Status, state.Error)
					}
					for _, marker := range []string{"station says please wait", "station-trace-42"} {
						if !strings.Contains(state.Error, marker) {
							t.Errorf("request error lost %q: %s", marker, state.Error)
						}
						if len(state.RetryErrors) != 1 || !strings.Contains(state.RetryErrors[0].Error, marker) {
							t.Errorf("retry history lost %q: %+v", marker, state.RetryErrors)
						}
					}
					if stored, ok := ResponseBody(state.ID); !ok || stored != tc.data {
						t.Errorf("stored response is not raw upstream error: got %s ok=%v want %s", stored, ok, tc.data)
					}
				})
			}
		}
	}
}

func TestStreamEventFailureRetainsBoundedUTF8Raw(t *testing.T) {
	data, err := json.Marshal(map[string]string{"type": "error", "message": "station says please wait", "padding": strings.Repeat("中", 3000)})
	if err != nil {
		t.Fatal(err)
	}
	cause := &llm.ResponseError{Detail: llm.ErrorDetail{Message: "station says please wait", Type: "server_error"}}
	failure := streamEventFailure(cause, &httpclient.StreamEvent{Type: "error", Data: data})
	if !errors.Is(failure, cause) || !isUpstreamFailureEvent(failure) {
		t.Fatalf("wrapped error lost its protocol classification: %v", failure)
	}
	raw := rawStreamEventError(failure)
	if !utf8.ValidString(raw) || len(raw) > maxRawEventBytes+64 || !strings.Contains(raw, "bytes total") || !strings.Contains(raw, "station says please wait") {
		t.Fatalf("invalid bounded raw event: bytes=%d raw=%s", len(raw), raw)
	}
}

// A converter can return a generated failure event while still exposing the
// source error through Err. Preserve that source error for raw-body logging.
func TestClientErrorStreamRetainsSourceErrorOnFailureEvent(t *testing.T) {
	raw := `{"type":"error","station_trace":"station-trace-42"}`
	cause := streamEventFailure(&llm.ResponseError{Detail: llm.ErrorDetail{Message: "station says please wait"}}, &httpclient.StreamEvent{Type: "error", Data: []byte(raw)})
	source := &rawErrorEventStream{
		Stream: streams.SliceStream([]*httpclient.StreamEvent{streamErrorEvent(llm.APIFormatOpenAIResponse, cause)}),
		err:    cause,
	}
	client := &clientErrorStream{source: source, format: llm.APIFormatOpenAIResponse}
	if !client.Next() || rawStreamEventError(client.Err()) != raw || client.Next() {
		t.Fatalf("source error was lost or terminal event duplicated: %v", client.Err())
	}
}

type rawErrorEventStream struct {
	streams.Stream[*httpclient.StreamEvent]
	err error
}

func (s *rawErrorEventStream) Err() error { return s.err }
