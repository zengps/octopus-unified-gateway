package claude

import (
	"bytes"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRestorerKeepsMalformedToolArgumentsAsRawFragment(t *testing.T) {
	const raw = `{"file_path":"x","con` // deliberately incomplete JSON
	stream := "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"tool_use\",\"name\":\"Write\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":" + strconv.Quote(raw) + "}}\n\n" +
		"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n"
	restorer := newResponseRestorer(map[string]string{"Write": "write"}, true)
	output := append(restorer.feed([]byte(stream)), restorer.finish()...)
	if !strings.Contains(string(output), `"partial_json": "{\"file_path\":\"x\",\"con`) {
		t.Fatalf("raw fragment was not preserved in the repaired delta: %s", output)
	}
	if strings.Contains(string(output), `"partial_json":"\"{\\\"file_path`) {
		t.Fatalf("raw fragment was double-encoded: %s", output)
	}
}

func TestRestorerRewritesRootArray(t *testing.T) {
	restorer := newResponseRestorer(map[string]string{"Read": "read"}, false)
	restorer.buffer = []byte(`[{"type":"tool_use","name":"Read","input":{"file_path":"x"}}]`)
	output := restorer.finish()
	value, err := decodeOrderedJSON(output)
	if err != nil {
		t.Fatal(err)
	}
	items, ok := value.([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("restored value is not a one-item array: %s", output)
	}
	item := orderedObjectValue(items[0])
	name, _ := item.get("name")
	if name != "read" {
		t.Fatalf("tool name=%v, want read", name)
	}
}

func TestToolIDUsesRuneLengthForNonASCIITail(t *testing.T) {
	seed := &Seed{raw: bytes.Repeat([]byte{0x42}, 32)}
	transport := &transport{seed: seed, namespace: "synthetic"}
	id := transport.toolID("toolu_😀")
	if !strings.HasPrefix(id, "toolu_") || utf8.RuneCountInString(strings.TrimPrefix(id, "toolu_")) != 1 {
		t.Fatalf("tool id tail has wrong rune length: %q", id)
	}
}
