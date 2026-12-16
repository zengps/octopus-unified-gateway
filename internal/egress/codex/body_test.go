package codex

import (
	"context"
	"io"
	"strings"
	"testing"

	"github.com/bestruirui/octopus/internal/egress"
)

// The relay closes the body once it has parsed response.completed, before
// EOF; that exchange is complete. A close before the terminal event is not.
func TestStreamClosedBeforeEOFRecordsWhetherTerminalEventArrived(t *testing.T) {
	head := "event: response.created\ndata: {\"type\":\"response.created\"}\n\n"
	done := "event: response.completed\ndata: {\"type\":\"response.completed\"}\n\n"
	cases := []struct{ name, stream, want string }{
		{"closed after response.completed", head + done + "event: keepalive\ndata: {}\n\n", "ok"},
		{"closed mid-stream", head + "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\"}\n\n", "truncated"},
	}
	for _, tc := range cases {
		tr := &transport{o: Options{Events: egress.NewRing(4)}, inFlight: 1}
		x := &exchange{t: tr, status: 200, ctx: context.Background()}
		body := &responseBody{source: strings.NewReader(tc.stream), ctx: context.Background(), abort: func() {}, done: func() {}, x: x, count: true,
			watch: egress.NewStreamEnd("response.completed", "response.incomplete")}
		read := len(head)
		if tc.want == "ok" {
			read += len(done)
		}
		if _, err := io.ReadFull(body, make([]byte, read)); err != nil {
			t.Fatalf("%s: read: %v", tc.name, err)
		}
		body.Close()
		events := tr.o.Events.Snapshot()
		if len(events) != 1 || events[0].Outcome != tc.want {
			t.Errorf("%s: events=%+v, want outcome %q", tc.name, events, tc.want)
		}
	}
}
