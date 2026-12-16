package registry

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/bestruirui/octopus/internal/egress"
)

type lifecycleTransport struct {
	mu     sync.Mutex
	closed bool
	closes int
}

func (s *lifecycleTransport) RoundTrip(*http.Request) (*http.Response, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, egress.ErrClosed
	}
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("ok"))}, nil
}
func (s *lifecycleTransport) CloseIdleConnections() {}
func (s *lifecycleTransport) Close()                { s.mu.Lock(); defer s.mu.Unlock(); s.closed = true; s.closes++ }
func (s *lifecycleTransport) Status() egress.Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return egress.Status{Closed: s.closed}
}

func TestPinnedGenerationSurvivesReplacementAndRetirement(t *testing.T) {
	var transports []*lifecycleTransport
	reg := New(func(Config) (egress.Transport, error) {
		transport := new(lifecycleTransport)
		transports = append(transports, transport)
		return transport, nil
	})
	t.Cleanup(reg.Close)
	config := Config{ChannelID: 1, KeyID: 2, AccountID: 3, Persona: egress.KindClaudeCode, Namespace: "stable", ProxyURL: "http://127.0.0.1:23123"}
	old, releaseOld, err := reg.Acquire(config)
	if err != nil {
		t.Fatal(err)
	}
	config.ProxyURL = "http://127.0.0.1:23124"
	newer, releaseNew, err := reg.Acquire(config)
	if err != nil {
		t.Fatal(err)
	}
	if response, err := old.Get("https://synthetic.invalid"); err != nil {
		t.Fatalf("configuration update retired a selected old request: %v", err)
	} else {
		_ = response.Body.Close()
	}
	entries := reg.Status()
	if len(entries) != 2 || !entries[0].Retired || entries[0].Status.Closed {
		t.Fatalf("old generation must remain live while pinned: %+v", entries)
	}
	releaseOld()
	releaseOld()
	if _, err := old.Get("https://synthetic.invalid"); !errors.Is(err, egress.ErrClosed) {
		t.Fatalf("released old generation should close: %v", err)
	}
	if transports[0].closes != 1 {
		t.Fatal("duplicate release closed a generation more than once")
	}
	if response, err := newer.Get("https://synthetic.invalid"); err != nil {
		t.Fatalf("old retirement affected new generation: %v", err)
	} else {
		_ = response.Body.Close()
	}
	reg.Retain(func(int, int) bool { return false })
	if response, err := newer.Get("https://synthetic.invalid"); err != nil {
		t.Fatalf("removing a key interrupted its pinned request: %v", err)
	} else {
		_ = response.Body.Close()
	}
	releaseNew()
	if _, err := newer.Get("https://synthetic.invalid"); !errors.Is(err, egress.ErrClosed) {
		t.Fatalf("removed generation remained active: %v", err)
	}
	if len(reg.Status()) != 0 {
		t.Fatal("retired generations were not collected")
	}
	reg.Close()
	if _, _, err := reg.Acquire(config); !errors.Is(err, egress.ErrClosed) {
		t.Fatalf("closed registry accepted a request: %v", err)
	}
}

func TestFailedReplacementNeverFallsBackToOldTransport(t *testing.T) {
	transport := new(lifecycleTransport)
	reg := New(func(config Config) (egress.Transport, error) {
		if config.ProxyURL == "unavailable" {
			return nil, errors.New("proxy unavailable")
		}
		return transport, nil
	})
	t.Cleanup(reg.Close)
	config := Config{ChannelID: 1, KeyID: 1, AccountID: 1, ProxyURL: "valid"}
	client, release, err := reg.Acquire(config)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	config.ProxyURL = "unavailable"
	if leaked, done, err := reg.Acquire(config); err == nil || leaked != nil || done != nil {
		t.Fatal("new configuration fell back to the old exit")
	}
	if response, err := client.Get("https://synthetic.invalid"); err != nil {
		t.Fatalf("failed replacement interrupted an old pinned request: %v", err)
	} else {
		_ = response.Body.Close()
	}
}

func TestProxyStatusNeverIncludesCredentials(t *testing.T) {
	got := RedactProxy("http://alice:secret@127.0.0.1:23123/?key=secret#secret")
	if strings.Contains(got, "alice") || strings.Contains(got, "secret") || !strings.Contains(got, "127.0.0.1:23123") {
		t.Fatalf("unsafe proxy display %q", got)
	}
}
