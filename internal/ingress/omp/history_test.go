package omp

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"io"
	"strings"
	"testing"
)

func filtered(t *testing.T, raw string, messages bool) []byte {
	t.Helper()
	out, err := FilterHistory([]byte(raw), "", messages)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestFilterHistoryResponsesSummaryAndTools(t *testing.T) {
	const raw = `{"store":true,"include":["reasoning.encrypted_content","message.output_text.logprobs"],"reasoning":{"effort":"xhigh","summary":"auto"},"input":[` +
		`{"type":"reasoning","id":"rs_old","encrypted_content":"opaque","summary":[{"type":"summary_text","text":"check 9007199254740993"}]},` +
		`{"type":"function_call","id":"fc_old","call_id":"call_keep","name":"lookup","arguments":"{\"id\":9007199254740993}"},` +
		`{"type":"function_call_output","id":"fco_old","call_id":"call_keep","output":{"id":9007199254740993,"type":"compaction","encrypted_content":"business"}},` +
		`{"type":"custom_tool_call","id":"custom_old","call_id":"custom_keep","name":"exec","input":"data"},` +
		`{"type":"custom_tool_call_output","id":"custom_out","call_id":"custom_keep","output":"ok"},` +
		`{"role":"user","id":"msg_old","content":[{"type":"input_file","file_id":"file_keep","id":"nested_keep"}]},` +
		`{"type":"message","id":"msg_answer","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"Visible answer"}]},` +
		`{"type":"file_search_call","id":"fs_required","queries":["data"]}]}`
	input := []byte(raw)
	out, err := FilterHistory(input, "identity", false)
	if err != nil {
		t.Fatal(err)
	}
	if string(input) != raw {
		t.Fatal("filter modified the original request")
	}
	body, parseErr := parseJSON(out, false)
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	items := body.get("input").arr
	if got, _ := items[0].get("content").arr[0].get("text").str(); got != "[Historical reasoning — original text]\n\ncheck 9007199254740993" {
		t.Fatalf("summary was not retained as original text: %q", got)
	}
	if got, _ := items[0].get("role").str(); got != "assistant" {
		t.Fatalf("historical reasoning role = %q", got)
	}
	if got, _ := items[0].get("content").arr[0].get("type").str(); got != "output_text" {
		t.Fatalf("historical reasoning block type = %q", got)
	}
	for _, i := range []int{1, 2} {
		if got, _ := items[i].get("call_id").str(); got != "call_keep" {
			t.Fatalf("tool pairing changed at %d: %q", i, got)
		}
	}
	if got := items[2].get("output").get("id").s; got != "9007199254740993" {
		t.Fatalf("business number rounded: %s", got)
	}
	for _, i := range []int{1, 2, 3, 4, 5, 6} {
		if items[i].has("id") {
			t.Fatalf("portable item's server ID retained at %d", i)
		}
	}
	if got, _ := items[7].get("id").str(); got != "fs_required" {
		t.Fatalf("nonportable tool ID changed: %q", got)
	}
	if got, _ := items[5].get("content").arr[0].get("id").str(); got != "nested_keep" {
		t.Fatalf("nested ID changed: %q", got)
	}
	for _, token := range []string{`"arguments": "{\"id\":9007199254740993}"`, `"type": "compaction"`, `"encrypted_content": "business"`} {
		if !bytes.Contains(out, []byte(token)) {
			t.Errorf("business data lost: %s", token)
		}
	}
	got := decode(t, out)
	sameJSON(t, "client store", got["store"], `true`)
	sameJSON(t, "client include", got["include"], `["reasoning.encrypted_content","message.output_text.logprobs"]`)
	sameJSON(t, "current reasoning", got["reasoning"], `{"effort":"xhigh","summary":"auto"}`)
	if again := filtered(t, string(out), false); !bytes.Equal(again, out) {
		t.Fatal("portable history was re-encoded on the next pass")
	}
}

func TestFilterHistoryRetainsAllReasoningTextInOrder(t *testing.T) {
	const raw = `{"input":[{"type":"reasoning","encrypted_content":"opaque","summary":[{"type":"summary_text","text":"summary one\n\nsummary two"}],"content":[{"type":"reasoning_text","text":"content one"},"content two"],"reasoning_content":["reasoning one",{"text":"reasoning two"}],"reasoning_text":"last paragraph"},{"type":"reasoning","content":"plain content","reasoning_content":"plain reasoning"},{"type":"reasoning","encrypted_content":"opaque only"}]}`
	out := filtered(t, raw, false)
	body, err := parseJSON(out, false)
	if err != nil {
		t.Fatal(err)
	}
	items := body.get("input").arr
	if len(items) != 2 {
		t.Fatalf("readable history or opaque-only removal failed: %s", out)
	}
	for i, want := range []string{
		"[Historical reasoning — original text]\n\nsummary one\n\nsummary two\n\ncontent one\n\ncontent two\n\nreasoning one\n\nreasoning two\n\nlast paragraph",
		"[Historical reasoning — original text]\n\nplain content\n\nplain reasoning",
	} {
		if got, _ := items[i].get("content").arr[0].get("text").str(); got != want {
			t.Errorf("reasoning %d lost original paragraph order: %q", i, got)
		}
	}
}

func TestFilterHistoryMessagesRetainsThinkingAndBusinessData(t *testing.T) {
	const image = `{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}]}`
	const use = `{"type":"tool_use","id":"call_keep","name":"read","input":{"id":"business","type":"compaction","encrypted_content":"business"}}`
	const result = `{"role":"user","content":[{"type":"tool_result","tool_use_id":"call_keep","content":[{"type":"text","text":"result","id":"nested"}]}]}`
	const raw = `{"thinking":{"type":"enabled","budget_tokens":32000},"messages":[` + image +
		`,{"role":"assistant","content":[{"type":"thinking","thinking":"first\n\nsecond","signature":"foreign"},{"type":"text","text":"answer"},{"type":"redacted_thinking","data":"opaque"},` + use + `]},` + result +
		`,{"role":"assistant","content":[{"type":"redacted_thinking","data":"opaque only"}]}]}`
	const want = `[` + image + `,{"role":"assistant","content":[{"type":"text","text":"[Historical reasoning — original text]\n\nfirst\n\nsecond"},{"type":"text","text":"answer"},` + use + `]},` + result + `]`
	input := []byte(raw)
	out, err := FilterHistory(input, "", true)
	if err != nil {
		t.Fatal(err)
	}
	if string(input) != raw {
		t.Fatal("filter modified the original Messages request")
	}
	got := decode(t, out)
	sameJSON(t, "preserved visible history and tool pairing", got["messages"], want)
	sameJSON(t, "current thinking", got["thinking"], `{"type":"enabled","budget_tokens":32000}`)
}

func TestFilterHistoryRejectsCompactionAndReferences(t *testing.T) {
	for _, tc := range []struct {
		name, raw, code string
		messages        bool
	}{
		{"previous response", `{"previous_response_id":"resp_old"}`, "response_reference_not_portable", false},
		{"conversation", `{"conversation":{"id":"conv_old"}}`, "response_reference_not_portable", false},
		{"implicit reference", `{"input":[{"id":"msg_old"}]}`, "encrypted_context_not_portable", false},
		{"item reference", `{"input":[{"type":"item_reference","id":"msg_old"}]}`, "encrypted_context_not_portable", false},
		{"input compaction", `{"input":[{"type":"compaction","encrypted_content":"opaque"}]}`, "encrypted_context_not_portable", false},
		{"input summary", `{"input":[{"type":"compaction_summary","text":"summary"}]}`, "encrypted_context_not_portable", false},
		{"response block compaction", `{"input":[{"type":"message","role":"assistant","content":[{"type":"compaction","encrypted_content":"opaque"}]}]}`, "encrypted_context_not_portable", false},
		{"response block summary", `{"input":[{"role":"assistant","content":[{"type":"compaction_summary","text":"summary"}]}]}`, "encrypted_context_not_portable", false},
		{"message compaction", `{"messages":[{"role":"assistant","content":[{"type":"compaction","content":"summary"}]}]}`, "encrypted_context_not_portable", true},
		{"message summary", `{"messages":[{"role":"user","content":[{"type":"compaction_summary","text":"summary"}]}]}`, "encrypted_context_not_portable", true},
		{"auto response compaction", `{"context_management":[{"type":"compaction"}]}`, "encrypted_compaction_disabled", false},
		{"auto message compaction", `{"context_management":{"edits":[{"type":"compact_20260112"}]}}`, "encrypted_compaction_disabled", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := FilterHistory([]byte(tc.raw), "", tc.messages)
			if err == nil || err.StatusCode() != 400 || err.code != tc.code || out != nil {
				t.Fatalf("compacted history silently accepted: output=%s error=%v", out, err)
			}
			if !strings.Contains(err.Error(), tc.code) {
				t.Fatalf("error lacks its refusal code: %s", err)
			}
		})
	}
}

func TestFilterHistoryUnchangedIdentityBytes(t *testing.T) {
	for _, tc := range []struct {
		raw      string
		messages bool
	}{
		{" { \"store\": true, \"include\" : [\"reasoning.encrypted_content\"], \"reasoning\": {\"effort\":\"high\"}, \"input\": [ {\"role\":\"user\",\"content\":\"\\u4e2d\"} ] }\n", false},
		{" {\"thinking\": {\"type\":\"adaptive\"}, \"messages\": [ {\"role\":\"user\",\"content\":\"hello\"} ] }\n", true},
	} {
		raw := []byte(tc.raw)
		out, err := FilterHistory(raw, "identity", tc.messages)
		if err != nil || !bytes.Equal(out, raw) {
			t.Fatalf("unchanged identity bytes altered: %q, %v", out, err)
		}
		if &out[0] != &raw[0] {
			t.Fatal("unchanged identity request was unnecessarily copied")
		}
	}
}

func encodedHistory(t *testing.T, raw []byte, encoding string) []byte {
	t.Helper()
	if encoding == "identity" {
		return raw
	}
	var buf bytes.Buffer
	var writer io.WriteCloser
	if encoding == "gzip" {
		writer = gzip.NewWriter(&buf)
	} else {
		writer = zlib.NewWriter(&buf)
	}
	if _, err := writer.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestFilterHistoryCompressionValidation(t *testing.T) {
	const raw = `{"input":[{"type":"reasoning","content":"retain text"}]}`
	want := filtered(t, raw, false)
	for _, encoding := range []string{"gzip", "deflate"} {
		encoded := encodedHistory(t, []byte(raw), encoding)
		out, err := FilterHistory(encoded, encoding, false)
		if err != nil || !bytes.Equal(out, want) {
			t.Fatalf("%s decoding: output=%s error=%v", encoding, out, err)
		}
		for _, damaged := range [][]byte{encoded[:len(encoded)-1], append(bytes.Clone(encoded), 0), append(bytes.Clone(encoded), encoded...)} {
			if _, err := FilterHistory(damaged, encoding, false); err == nil || err.StatusCode() != 400 {
				t.Errorf("%s incomplete/trailing stream accepted: %v", encoding, err)
			}
		}
	}
	for _, encoding := range []string{"br", "gzip, deflate"} {
		if _, err := FilterHistory([]byte(raw), encoding, false); err == nil || err.StatusCode() != 415 {
			t.Errorf("unsupported encoding %q accepted: %v", encoding, err)
		}
	}
}

func TestMiddlewareDecodesWithoutFilteringHistory(t *testing.T) {
	const responseBody = " {\"model\":\"m\",\"store\":true,\"include\":[\"reasoning.encrypted_content\"],\"input\":[{\"type\":\"reasoning\",\"id\":\"rs_old\",\"encrypted_content\":\"opaque\",\"summary\":[{\"type\":\"summary_text\",\"text\":\"keep\"}]},{\"type\":\"compaction\",\"encrypted_content\":\"opaque\"}]}\n"
	const messageBody = `{"model":"m","thinking":{"type":"enabled","budget_tokens":32000},"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"keep","signature":"foreign"},{"type":"compaction","content":"summary"}]}]}`
	const reply = `{"output":[{"type":"reasoning","encrypted_content":"returned opaque"}]}`
	for _, encoding := range []string{"identity", "gzip", "deflate"} {
		for _, path := range []string{"/v1/responses", "/v1/messages"} {
			raw := responseBody
			if path == "/v1/messages" {
				raw = messageBody
			}
			var s seen
			w := post(newEngine(opts(), "omp", capture(&s, "application/json", reply)), path, encodedHistory(t, []byte(raw), encoding), map[string]string{"Content-Encoding": encoding})
			if !s.called || w.Code != 200 || s.header.Get("Content-Encoding") != "" || s.length != int64(len(s.body)) {
				t.Fatalf("%s/%s was not decoded for the relay: status=%d headers=%v", path, encoding, w.Code, s.header)
			}
			if path == "/v1/responses" {
				if string(s.body) != raw || s.header.Get("Anthropic-Beta") != "" || w.Body.String() != reply {
					t.Errorf("%s Responses middleware altered request/history/reply", encoding)
				}
			} else {
				got := decode(t, s.body)
				sameJSON(t, "ingress must retain thinking and compaction", got["messages"], `[{"role":"assistant","content":[{"type":"thinking","thinking":"keep","signature":"foreign"},{"type":"compaction","content":"summary"}]}]`)
				sameJSON(t, "current thinking retained", got["thinking"], `{"type":"enabled","budget_tokens":32000}`)
				if s.header.Get("Anthropic-Beta") != contextBeta {
					t.Error("Messages compatibility beta was lost")
				}
			}
		}
	}
}

func TestMiddlewareRejectsInvalidCompressionBeforeRelay(t *testing.T) {
	for _, path := range []string{"/v1/responses", "/v1/messages"} {
		for _, tc := range []struct {
			encoding string
			status   int
		}{{"gzip", 400}, {"deflate", 400}, {"br", 415}} {
			var s seen
			w := post(newEngine(opts(), "omp", capture(&s, "application/json", `{}`)), path, []byte(`{"model":"m"}`), map[string]string{"Content-Encoding": tc.encoding})
			if s.called || w.Code != tc.status {
				t.Errorf("%s/%s invalid encoding forwarded: status=%d", path, tc.encoding, w.Code)
			}
		}
	}
}

func TestRequestSizeLimitBeforeAndAfterDecoding(t *testing.T) {
	oversized := bytes.Repeat([]byte{' '}, maxBody+1)
	for _, encoding := range []string{"identity", "gzip", "deflate"} {
		raw := encodedHistory(t, oversized, encoding)
		if _, err := FilterHistory(raw, encoding, false); err == nil || err.StatusCode() != 413 {
			t.Errorf("%s oversized filter request accepted: %v", encoding, err)
		}
		for _, path := range []string{"/v1/responses", "/v1/messages"} {
			var s seen
			w := post(newEngine(opts(), "omp", capture(&s, "application/json", `{}`)), path, raw, map[string]string{"Content-Encoding": encoding})
			if s.called || w.Code != 413 {
				t.Errorf("%s/%s oversized ingress request forwarded: status=%d", path, encoding, w.Code)
			}
		}
	}
}
