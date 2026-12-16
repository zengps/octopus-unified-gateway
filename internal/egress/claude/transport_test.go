package claude

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/bestruirui/octopus/internal/egress"
)

type recordingSender struct {
	request *egress.Request
}

func (s *recordingSender) Send(_ context.Context, request *egress.Request) (*http.Response, error) {
	s.request = request
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     "200 OK",
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(bytes.NewReader([]byte(`{"content":[{"type":"text","text":"ok"}]}`))),
	}, nil
}
func (s *recordingSender) CloseIdleConnections()   {}
func (s *recordingSender) Stats() egress.PoolStats { return egress.PoolStats{} }

func TestRoundTripRebuildsClaudePersonaRequestWithoutNetwork(t *testing.T) {
	sender := &recordingSender{}
	profile := &Profile{
		HeaderOrder: []egress.Header{
			{Name: "x-api-key"}, {Name: "host"}, {Name: "content-length"},
			{Name: "content-type", Value: "application/json"}, {Name: "x-claude-code-session-id"},
		},
		BodyOrder: []string{"model", "messages", "stream"},
	}
	transport, err := New(Options{
		Profile: profile, Seed: &Seed{raw: bytes.Repeat([]byte{0x2a}, 32)}, Namespace: "synthetic-account",
		Gate: "basic", Auth: "x-api-key", Sender: sender, AccountID: 7, ProfileID: "synthetic",
	})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, "https://upstream.invalid/v1/messages", bytes.NewReader([]byte(`{"model":"m","messages":[{"role":"user","content":"hello"}],"stream":false}`)))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("x-api-key", "synthetic-key")
	request.Header.Set("content-type", "application/json")
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || string(body) != `{"content":[{"type":"text","text":"ok"}]}` {
		t.Fatalf("response=%s err=%v", body, err)
	}
	if sender.request == nil {
		t.Fatal("sender did not receive a request")
	}
	if sender.request.Target != "/v1/messages" || sender.request.Host != "upstream.invalid" || sender.request.Scheme != "https" {
		t.Fatalf("target=%+v", sender.request)
	}
	if len(sender.request.Headers) != 5 || sender.request.Headers[0].Name != "x-api-key" || sender.request.Headers[0].Value != "synthetic-key" {
		t.Fatalf("header order/credential=%+v", sender.request.Headers)
	}
	if sender.request.Headers[1].Value != "upstream.invalid" || sender.request.Headers[4].Value == "" {
		t.Fatalf("dynamic headers were not rebuilt: %+v", sender.request.Headers)
	}
	if string(sender.request.Body) == `{"model":"m","messages":[{"role":"user","content":"hello"}],"stream":false}` {
		t.Fatal("identity metadata was not added")
	}
	status := transport.Status()
	if status.InFlight != 0 || len(status.Recent) != 1 || status.Recent[0].Status != http.StatusOK {
		t.Fatalf("status=%+v", status)
	}
	transport.Close()
	if _, err := transport.RoundTrip(request); err == nil {
		t.Fatal("closed transport accepted a request")
	}
}

type sseSender struct{ stream string }

func (s sseSender) Send(context.Context, *egress.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     "200 OK",
		Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
		Body:       io.NopCloser(strings.NewReader(s.stream)),
	}, nil
}
func (sseSender) CloseIdleConnections()   {}
func (sseSender) Stats() egress.PoolStats { return egress.PoolStats{} }

// The relay closes the body as soon as it has parsed message_stop, before
// EOF; that exchange is complete. A close before message_stop is not.
func TestStreamClosedBeforeEOFRecordsWhetherMessageStopArrived(t *testing.T) {
	head := "event: message_start\ndata: {\"type\":\"message_start\"}\n\n"
	stop := "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
	cases := []struct{ name, stream, want string }{
		{"closed after message_stop", head + stop + "event: ping\ndata: {\"type\":\"ping\"}\n\n", "ok"},
		{"closed mid-stream", head + "event: content_block_delta\ndata: {\"type\":\"content_block_delta\"}\n\n", "truncated"},
	}
	for _, tc := range cases {
		profile := &Profile{HeaderOrder: []egress.Header{{Name: "x-api-key"}, {Name: "host"}, {Name: "content-length"}}, BodyOrder: []string{"model", "messages", "stream"}}
		transport, err := New(Options{Profile: profile, Seed: &Seed{raw: bytes.Repeat([]byte{0x2a}, 32)}, Namespace: "synthetic-account",
			Gate: "basic", Auth: "x-api-key", Sender: sseSender{tc.stream}, AccountID: 7, ProfileID: "synthetic"})
		if err != nil {
			t.Fatal(err)
		}
		request, _ := http.NewRequest(http.MethodPost, "https://upstream.invalid/v1/messages", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"hi"}],"stream":true}`))
		request.Header.Set("x-api-key", "synthetic-key")
		response, err := transport.RoundTrip(request)
		if err != nil {
			t.Fatal(err)
		}
		read := len(head)
		if tc.want == "ok" {
			read += len(stop)
		}
		if _, err := io.ReadFull(response.Body, make([]byte, read)); err != nil {
			t.Fatalf("%s: read: %v", tc.name, err)
		}
		response.Body.Close()
		recent := transport.Status().Recent
		if len(recent) != 1 || recent[0].Outcome != tc.want {
			t.Errorf("%s: recent=%+v, want outcome %q", tc.name, recent, tc.want)
		}
	}
}
