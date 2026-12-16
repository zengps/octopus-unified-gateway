package relay

import (
	"context"
	"net/http"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

// Rebuilding the incoming UA for protocol conversion must not undo a channel's
// explicit override or delete. This used to overwrite both operations afterward.
func TestConvertedChannelHeaderPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   model.CustomHeader
		want string
	}{
		{"set", model.CustomHeader{HeaderKey: "User-Agent", HeaderValue: "channel-client"}, "channel-client"},
		{"delete", model.CustomHeader{Op: model.CustomHeaderOpDelete, HeaderKey: "User-Agent"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := conversionMiddleware{format: llm.APIFormatOpenAIChatCompletion, userAgent: "incoming-client",
				channel: model.Channel{ChannelConfig: model.ChannelConfig{CustomHeader: []model.CustomHeader{tc.op}}}}
			r, err := m.OnOutboundRawRequest(context.Background(), &httpclient.Request{
				Headers: make(http.Header), Body: []byte(`{"model":"upstream","messages":[],"stream":false}`),
			})
			if err != nil {
				t.Fatal(err)
			}
			if got := r.Headers.Get("User-Agent"); got != tc.want {
				t.Fatalf("upstream UA = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPassthroughStreamChannelHeadersOverrideDefaults(t *testing.T) {
	raw := &httpclient.Request{Method: "POST", Headers: http.Header{"X-Trace-Source": []string{"original"}},
		Body: []byte(`{"model":"upstream","messages":[{"role":"user","content":"hi"}],"max_tokens":16,"stream":true}`)}
	channel := model.Channel{ChannelConfig: model.ChannelConfig{CustomHeader: []model.CustomHeader{
		{HeaderKey: "Accept", HeaderValue: "application/custom-stream"},
		{Op: model.CustomHeaderOpDelete, HeaderKey: "Cache-Control"},
		{Op: model.CustomHeaderOpDelete, HeaderKey: "X-Trace-Source"},
		{HeaderKey: "X-Trace", HeaderValue: "{client_header:x-trace-source}"},
	}}}
	r, err := buildPassthroughRequest(llm.APIFormatAnthropicMessage, raw, channel,
		conversionTestOutbound(t, llm.APIFormatAnthropicMessage, "http://127.0.0.1"), "upstream", true)
	if err != nil {
		t.Fatal(err)
	}
	if r.Headers.Get("Accept") != "application/custom-stream" || r.Headers.Get("Cache-Control") != "" {
		t.Fatalf("stream defaults overrode channel operations: %v", r.Headers)
	}
	if r.Headers.Get("X-Trace-Source") != "" || r.Headers.Get("X-Trace") != "original" {
		t.Fatalf("placeholder did not read original client headers: %v", r.Headers)
	}
}

func TestConvertedPlaceholderReadsIncomingHeaders(t *testing.T) {
	m := conversionMiddleware{format: llm.APIFormatOpenAIChatCompletion,
		clientHeaders: http.Header{"X-Incoming": []string{"original"}},
		channel: model.Channel{ChannelConfig: model.ChannelConfig{CustomHeader: []model.CustomHeader{
			{HeaderKey: "X-Trace", HeaderValue: "{client_header:x-incoming}"},
		}}}}
	r, err := m.OnOutboundRawRequest(context.Background(), &httpclient.Request{
		Headers: make(http.Header), Body: []byte(`{"model":"upstream","messages":[],"stream":false}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Headers.Get("X-Trace"); got != "original" {
		t.Fatalf("converted X-Trace = %q, want incoming value", got)
	}
}
