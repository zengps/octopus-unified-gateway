package egress

import (
	"strings"
	"testing"
)

func TestStreamEndRecognizesTerminalEventAcrossReads(t *testing.T) {
	long := "data: " + strings.Repeat("x", 4096) + "\n"
	cases := []struct {
		name   string
		chunks []string
		want   bool
	}{
		{"event line split across reads", []string{"event: message_st", "op\r\ndata: {}\n"}, true},
		{"data-only stream", []string{`data: {"type":"message_stop"}` + "\n"}, true},
		{"after a line longer than the prefix", []string{long, "event: message_stop\n"}, true},
		{"longer event name", []string{"event: message_stop_extra\n"}, false},
		{"marker beyond the kept prefix", []string{"data: " + strings.Repeat("y", 200) + `{"type":"message_stop"}` + "\n"}, false},
		{"content mentioning the marker", []string{`data: {"type":"content_block_delta","delta":{"text":"event: message_stop"}}` + "\n"}, false},
	}
	for _, tc := range cases {
		w := NewStreamEnd("message_stop")
		for _, chunk := range tc.chunks {
			w.Feed([]byte(chunk))
		}
		if w.Seen() != tc.want {
			t.Errorf("%s: Seen()=%v, want %v", tc.name, w.Seen(), tc.want)
		}
	}
}

func TestStreamEndNilWatcherIsInert(t *testing.T) {
	var w *StreamEnd
	w.Feed([]byte("event: message_stop\n"))
	if w.Seen() {
		t.Fatal("nil watcher reported a terminal event")
	}
}
