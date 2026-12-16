package relay

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestBodyOperationsSemantics(t *testing.T) {
	cases := []struct {
		name, body string
		op         model.BodyOperation
		want       string
		fail       bool
	}{
		{"nested JSON set", `{"a":{}}`, model.BodyOperation{Op: "set", Path: "a.config", Value: `{"x":1}`}, `{"a":{"config":{"x":1}}}`, false},
		{"plain string", `{}`, model.BodyOperation{Op: "set", Path: "text", Value: "  hello  "}, `{"text":"  hello  "}`, false},
		{"number", `{}`, model.BodyOperation{Op: "set", Path: "n", Value: "123"}, `{"n":123}`, false},
		{"quoted literal", `{}`, model.BodyOperation{Op: "set", Path: "text", Value: `"hello"`}, `{"text":"\"hello\""}`, false},
		{"delete missing", `{"a":1}`, model.BodyOperation{Op: "delete", Path: "missing"}, `{"a":1}`, false},
		{"clear sentinel", `{"a":1,"b":2}`, model.BodyOperation{Op: "set", Path: "a", Value: "__AXONHUB_CLEAR__"}, `{"b":2}`, false},
		{"prepend spread", `{"system":[{"text":"old"}]}`, model.BodyOperation{Op: "array_prepend", Path: "system", Value: `[{"text":"one"},{"text":"two"}]`}, `{"system":[{"text":"one"},{"text":"two"},{"text":"old"}]}`, false},
		{"prepend creates", `{}`, model.BodyOperation{Op: "array_prepend", Path: "nested.list", Value: "true"}, `{"nested":{"list":[true]}}`, false},
		{"prepend null target", `{"system":null}`, model.BodyOperation{Op: "array_prepend", Path: "system", Value: "x"}, "", true},
		{"prepend nonarray", `{"system":"old"}`, model.BodyOperation{Op: "array_prepend", Path: "system", Value: "x"}, "", true},
		{"template refused", `{}`, model.BodyOperation{Op: "set", Path: "x", Value: "{{account}}"}, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := applyBodyOperation([]byte(tc.body), tc.op)
			if tc.fail {
				if err == nil {
					t.Fatalf("expected error, got %s", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var actual, expected any
			if err := json.Unmarshal(got, &actual); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.want), &expected); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(actual, expected) {
				t.Fatalf("got %s want %s", got, tc.want)
			}
		})
	}
}

func TestPersonaSelectsProtocolBeforeConversion(t *testing.T) {
	grant := model.ChannelGrant{ID: 7, Protocols: model.ProtocolOpenAIChatCompletion | model.ProtocolOpenAIResponse | model.ProtocolAnthropicMessage}
	key := model.ChannelKey{ChannelKeyConfig: model.ChannelKeyConfig{Key: "synthetic"}}
	for _, persona := range []string{model.PersonaNone, model.PersonaClaudeCode, model.PersonaCodexCLI} {
		for _, inbound := range []model.Protocol{model.ProtocolOpenAIChatCompletion, model.ProtocolOpenAIResponse, model.ProtocolAnthropicMessage} {
			channel := model.Channel{ChannelConfig: model.ChannelConfig{BaseURL: "https://upstream.invalid", Persona: persona, AnthropicMessagePath: "/v1/messages", OpenAIResponsePath: "/v1/responses", OpenAIChatCompletionPath: "/v1/chat/completions"}}
			_, target, pass, err := buildOutbound(channel, grant, key, inbound)
			if err != nil {
				t.Fatal(err)
			}
			want := inbound
			if persona == model.PersonaClaudeCode {
				want = model.ProtocolAnthropicMessage
			}
			if persona == model.PersonaCodexCLI {
				want = model.ProtocolOpenAIResponse
			}
			if target != want || pass != (inbound == want) {
				t.Fatalf("persona=%s inbound=%d target=%d passthrough=%t", persona, inbound, target, pass)
			}
		}
	}
	channel := model.Channel{ChannelConfig: model.ChannelConfig{Persona: model.PersonaClaudeCode}}
	grant.Protocols = model.ProtocolOpenAIChatCompletion
	if _, _, _, err := buildOutbound(channel, grant, key, model.ProtocolOpenAIChatCompletion); err == nil {
		t.Fatal("missing persona protocol was silently downgraded")
	}
}

func TestBodyOverrideOrder(t *testing.T) {
	request := &httpclient.Request{Body: []byte(`{"system":["original"],"model":"chosen","stream":true}`)}
	channel := model.Channel{ChannelConfig: model.ChannelConfig{ParamOverride: `{"system":["parameter"]}`, BodyOperations: []model.BodyOperation{{Op: "array_prepend", Path: "system", Value: `["operation"]`}, {Op: "set", Path: "model", Value: "wrong"}, {Op: "delete", Path: "stream"}}}}
	if err := applyChannelConfig(channel, request, nil); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(request.Body, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got["system"], []any{"operation", "parameter"}) || got["model"] != "chosen" || got["stream"] != true {
		t.Fatalf("bad operation ordering or routing-field override: %s", request.Body)
	}
}
