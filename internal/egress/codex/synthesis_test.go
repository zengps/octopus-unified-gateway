package codex

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
	"github.com/tidwall/sjson"
)

const codex01561BodyOrder = `{"body_order":["model","instructions","input","tools","tool_choice","parallel_tool_calls","reasoning","store","stream","include","prompt_cache_key","text","client_metadata"]}`

func codex01561TestProfile(t *testing.T) *Profile {
	t.Helper()
	profile, err := LoadProfile("testdata/codex-cli-0.156.1-profile.json", json.RawMessage(codex01561BodyOrder))
	if err != nil {
		t.Fatal(err)
	}
	return profile
}

func codexTestIdentity() Identity {
	return Identity{
		InstallationID:      "01800000-0000-4000-8000-000000000001",
		SessionID:           "01800000-0000-7000-8000-000000000002",
		ThreadID:            "01800000-0000-7000-8000-000000000002",
		TurnID:              "01800000-0000-7000-8000-000000000003",
		RootTurnID:          "01800000-0000-7000-8000-000000000003",
		WindowID:            "01800000-0000-7000-8000-000000000002:0",
		ContextWindowID:     "01800000-0000-7000-8000-000000000004",
		TurnStartedAtUnixMS: 1800000000000,
	}
}

// Synthetic startup requests exercise four short prompts and a main turn
// with instructions and tools, without storing local traffic or identities.
// This runs the same Anthropic/Responses transformer pair as sendConverted,
// then the same profile-based body synthesis as the codex-cli transport.
func TestOmpMessagesToCodexResponsesShape(t *testing.T) {
	data, err := os.ReadFile("testdata/omp-18.14.0-startup-messages.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Requests []struct {
			Name string          `json:"name"`
			Body json.RawMessage `json:"body"`
		} `json:"requests"`
	}
	if err = json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	profile := codex01561TestProfile(t)
	outbound, err := responses.NewOutboundTransformerWithConfig(&responses.Config{
		BaseURL: "http://127.0.0.1:9", EndpointPath: "/v1/responses",
		APIKeyProvider: auth.NewStaticKeyProvider("local-only"),
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, capture := range fixture.Requests {
		t.Run(capture.Name, func(t *testing.T) {
			raw := &httpclient.Request{Method: "POST", Headers: http.Header{"Content-Type": {"application/json"}}, Body: capture.Body}
			request, err := anthropic.NewInboundTransformer().TransformRequest(context.Background(), raw)
			if err != nil {
				t.Fatal(err)
			}
			converted, err := outbound.TransformRequest(context.Background(), request)
			if err != nil {
				t.Fatal(err)
			}
			// The failing channel applies this body operation after conversion.
			converted.Body, err = sjson.SetBytes(converted.Body, "reasoning.effort", "xhigh")
			if err != nil {
				t.Fatal(err)
			}
			payload, body := synthesizeCodexTestBody(t, profile, converted.Body, false)
			items, ok := body["input"].([]any)
			if !ok || len(items) != 1 {
				t.Fatalf("input must be one user message, got %T: %s", body["input"], payload)
			}
			message := assertCodexTextMessage(t, items[0], "user", messagesText(t, capture.Body))
			if message["type"] != "message" {
				t.Fatalf("input item lost the native message type: %v", message)
			}
			var inbound struct {
				System []struct{ Text string `json:"text"` } `json:"system"`
				Tools  []json.RawMessage                     `json:"tools"`
			}
			if err = json.Unmarshal(capture.Body, &inbound); err != nil {
				t.Fatal(err)
			}
			var instructions []string
			for _, block := range inbound.System {
				instructions = append(instructions, block.Text)
			}
			wantInstructions := strings.Join(instructions, "\n")
			if wantInstructions == "" {
				if _, present := body["instructions"]; present {
					t.Fatalf("system-less compressor acquired fabricated instructions: %s", payload)
				}
			} else if body["instructions"] != wantInstructions {
				t.Fatalf("top-level instructions changed: got %q, want %q", body["instructions"], wantInstructions)
			}
			tools, _ := body["tools"].([]any)
			if len(tools) != len(inbound.Tools) {
				t.Fatalf("tools changed: got %d, want %d", len(tools), len(inbound.Tools))
			}
			assertCodexProfileBody(t, profile, payload, body, "xhigh")
		})
	}
}

func TestCodexStringInputUsesMessageArrayInTopAndFoldModes(t *testing.T) {
	profile := codex01561TestProfile(t)
	text := "Line one\nLine two: 中文"
	for _, fold := range []bool{false, true} {
		for _, instruction := range []string{"", "Follow the user."} {
			name := "top"
			if fold {
				name = "fold"
			}
			if instruction != "" {
				name += "_with_instructions"
			}
			t.Run(name, func(t *testing.T) {
				raw, err := json.Marshal(map[string]any{"model": "mock", "input": text, "instructions": instruction})
				if err != nil {
					t.Fatal(err)
				}
				_, body := synthesizeCodexTestBody(t, profile, raw, fold)
				items, ok := body["input"].([]any)
				want := 1
				if fold && instruction != "" {
					want++
				}
				if !ok || len(items) != want {
					t.Fatalf("input is not the expected message array: %v", body["input"])
				}
				if want == 2 {
					assertCodexTextMessage(t, items[0], "developer", instruction)
				}
				assertCodexTextMessage(t, items[want-1], "user", text)
				if !fold && instruction != "" {
					if body["instructions"] != instruction {
						t.Fatalf("top instructions changed: %v", body["instructions"])
					}
				} else if _, present := body["instructions"]; present {
					t.Fatalf("instructions unexpectedly emitted: %v", body["instructions"])
				}
			})
		}
	}
}

func TestCodexInputArrayPreservesHistoryAndToolItems(t *testing.T) {
	profile := codex01561TestProfile(t)
	raw := []byte(`{"model":"mock","instructions":"Follow the user.","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"Run the tool"}]},{"type":"function_call","call_id":"call_1","name":"read","arguments":"{\"path\":\"example.txt\"}"},{"type":"function_call_output","call_id":"call_1","output":"file text"}]}`)
	var original map[string]any
	if err := json.Unmarshal(raw, &original); err != nil {
		t.Fatal(err)
	}
	want := original["input"].([]any)
	for _, fold := range []bool{false, true} {
		_, body := synthesizeCodexTestBody(t, profile, raw, fold)
		got := body["input"].([]any)
		if fold {
			assertCodexTextMessage(t, got[0], "developer", original["instructions"].(string))
			got = got[1:]
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("fold=%v: history/tool input changed: got %v, want %v", fold, got, want)
		}
	}
}

func synthesizeCodexTestBody(t *testing.T, profile *Profile, raw []byte, fold bool) ([]byte, map[string]any) {
	t.Helper()
	decoded, err := decodeJSONValue(raw)
	if err != nil {
		t.Fatal(err)
	}
	object, ok := decoded.(*jsonObject)
	if !ok {
		t.Fatal("fixture is not a JSON object")
	}
	identity := codexTestIdentity()
	_, cm, err := buildMetadata(profile, object, identity)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := buildBody(profile, object, identity, cm, fold)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err = json.Unmarshal(payload, &result); err != nil {
		t.Fatal(err)
	}
	return payload, result
}

func messagesText(t *testing.T, raw []byte) string {
	t.Helper()
	var body struct {
		Messages []struct {
			Content []struct{ Text string `json:"text"` } `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	var parts []string
	for _, message := range body.Messages {
		for _, block := range message.Content {
			parts = append(parts, block.Text)
		}
	}
	return strings.Join(parts, "\n")
}

func assertCodexTextMessage(t *testing.T, item any, role, text string) map[string]any {
	t.Helper()
	message, ok := item.(map[string]any)
	if !ok || message["type"] != "message" || message["role"] != role {
		t.Fatalf("expected %s message, got %v", role, item)
	}
	content, ok := message["content"].([]any)
	if !ok || len(content) != 1 {
		t.Fatalf("expected one text block, got %v", message["content"])
	}
	part, ok := content[0].(map[string]any)
	if !ok || part["type"] != "input_text" || part["text"] != text {
		t.Fatalf("expected input_text %q, got %v", text, content[0])
	}
	return message
}

func assertCodexProfileBody(t *testing.T, profile *Profile, payload []byte, body map[string]any, effort string) {
	t.Helper()
	// The synthetic fixture must satisfy the same profile validation.
	if err := validateProfile(profile); err != nil {
		t.Fatal(err)
	}
	order, _, err := readProfileObject(payload)
	if err != nil {
		t.Fatal(err)
	}
	var expected []string
	for _, key := range profile.BodyOrder {
		if _, present := body[key]; present {
			expected = append(expected, key)
		}
	}
	if !reflect.DeepEqual(order, expected) {
		t.Fatalf("body key order does not match profile: got %v, want %v", order, expected)
	}
	if body["store"] != false || body["stream"] != true {
		t.Fatalf("store/stream lost the profile shape: %s", payload)
	}
	for _, forbidden := range []string{"max_tokens", "max_output_tokens", "temperature", "metadata", "messages", "system", "thinking", "context_management"} {
		if _, present := body[forbidden]; present {
			t.Fatalf("non-profile field %s leaked onto Codex wire: %s", forbidden, payload)
		}
	}
	if body["reasoning"].(map[string]any)["effort"] != effort {
		t.Fatalf("channel effort operation lost: %s", payload)
	}
	identity := codexTestIdentity()
	cm := body["client_metadata"].(map[string]any)
	if body["prompt_cache_key"] != identity.SessionID || cm["session_id"] != identity.SessionID || cm["thread_id"] != identity.ThreadID || cm["turn_id"] != identity.TurnID {
		t.Fatalf("cache/session/turn identity mismatch: %s", payload)
	}
	var tm map[string]any
	if err = json.Unmarshal([]byte(cm["x-codex-turn-metadata"].(string)), &tm); err != nil {
		t.Fatal(err)
	}
	if tm["reasoning_effort"] != effort || tm["session_id"] != identity.SessionID || tm["turn_id"] != identity.TurnID || tm["installation_id"] != identity.InstallationID {
		t.Fatalf("turn metadata does not match body: %s", payload)
	}
}
