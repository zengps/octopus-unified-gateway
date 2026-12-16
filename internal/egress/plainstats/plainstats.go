// Package plainstats collects the TLS and connection facts of the plain
// (non-persona) upstream path.
//
// The page must not guess a fingerprint from the Go version: the JA3 of the Go
// default ClientHello is measured once at startup by a loopback self-capture.
// The probe opens a TCP connection to 127.0.0.1, writes a real crypto/tls
// hello and reads the bytes back, so the digest describes the hello this
// process actually emits. 127.0.0.1 is the only address ever dialed here; no
// station is contacted.
//
// Per request, relay labels the context with a channel ID through Trace and
// the httptrace hooks attached here record which connections carried it. The
// counters cover this process run: a restart starts them at zero.
package plainstats

import (
	"context"
	"crypto/tls"
	"net/http/httptrace"
	"sort"
	"sync"
)

// defaultALPN is what the plain clients offer: the transport is built from
// http.DefaultTransport, which turns on HTTP/2 and advertises both protocols.
var defaultALPN = []string{"h2", "http/1.1"}

// ChannelTLS is one plain channel's connection facts in this run plus the
// fingerprint of the handshake it sends.
type ChannelTLS struct {
	ChannelID int `json:"channel_id"`
	// New counts requests that dialed a fresh connection; Reused counts
	// requests that got a pooled one.
	New    int64 `json:"new"`
	Reused int64 `json:"reused"`
	// Resumed counts completed handshakes that continued an earlier session.
	Resumed int64 `json:"resumed"`
	// Protocols lists every negotiated application protocol seen, sorted:
	// h2, http/1.1. A TLS server that chooses no ALPN gives http/1.1.
	Protocols []string `json:"protocols"`
}

// Capture is one loopback measurement of a ClientHello. Done is true once the
// attempt finished, whether it succeeded or not; Err says why it failed.
type Capture struct {
	Done      bool     `json:"done"`
	JA3       string   `json:"ja3"`
	JA4       string   `json:"ja4"`
	JA3String string   `json:"ja3_string"`
	ALPN      []string `json:"alpn"`
	Err       string   `json:"err"`
}

type counters struct {
	values ChannelTLS
	seen   map[string]bool
}

type state struct {
	mu       sync.Mutex
	channels map[int]*counters
	goHello  Capture
	helper   Capture
	goOnce   sync.Once
	helpOnce sync.Once
}

var current state

// Trace labels ctx so the connection facts of the plain channel it carries are
// recorded. It composes with hooks the caller already set. A non-positive
// channel ID leaves ctx unchanged: there is nothing to aggregate against.
func Trace(ctx context.Context, channelID int) context.Context {
	if ctx == nil || channelID <= 0 {
		return ctx
	}
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		protocol, resumed := connectionFacts(info)
		current.record(channelID, info.Reused, protocol, resumed)
	}})
}

// connectionFacts reads the TLS state of a connection the request is about to
// use. GotConn runs after the handshake, so ConnectionState is complete; a
// plaintext connection speaks HTTP/1.1 and never resumed anything.
func connectionFacts(info httptrace.GotConnInfo) (string, bool) {
	conn, ok := info.Conn.(*tls.Conn)
	if !ok {
		return "http/1.1", false
	}
	state := conn.ConnectionState()
	protocol := state.NegotiatedProtocol
	if protocol == "" {
		protocol = "http/1.1"
	}
	return protocol, state.DidResume && !info.Reused
}

func (s *state) record(channelID int, reused bool, protocol string, resumed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.channels == nil {
		s.channels = make(map[int]*counters)
	}
	entry := s.channels[channelID]
	if entry == nil {
		entry = &counters{values: ChannelTLS{ChannelID: channelID}, seen: make(map[string]bool)}
		s.channels[channelID] = entry
	}
	if reused {
		entry.values.Reused++
	} else {
		entry.values.New++
	}
	if resumed {
		entry.values.Resumed++
	}
	if protocol != "" {
		entry.seen[protocol] = true
	}
}

// Snapshot copies the per-channel facts, sorted by channel ID, so the handler
// can join them with the channel configuration without holding a lock.
func Snapshot() []ChannelTLS {
	current.mu.Lock()
	defer current.mu.Unlock()
	out := make([]ChannelTLS, 0, len(current.channels))
	for _, entry := range current.channels {
		copy := entry.values
		copy.Protocols = make([]string, 0, len(entry.seen))
		for protocol := range entry.seen {
			copy.Protocols = append(copy.Protocols, protocol)
		}
		sort.Strings(copy.Protocols)
		out = append(out, copy)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ChannelID < out[j].ChannelID })
	return out
}

// GoCapture returns the startup measurement of the Go default ClientHello.
func GoCapture() Capture {
	current.mu.Lock()
	defer current.mu.Unlock()
	return copyCapture(current.goHello)
}

// HelperCapture returns the best-effort measurement of the SChannel helper's
// ClientHello. Done is false while it is still running and when the helper is
// absent; Err carries the reason.
func HelperCapture() Capture {
	current.mu.Lock()
	defer current.mu.Unlock()
	return copyCapture(current.helper)
}

func (s *state) setGoCapture(capture Capture) {
	s.mu.Lock()
	s.goHello = capture
	s.mu.Unlock()
}

func (s *state) setHelperCapture(capture Capture) {
	s.mu.Lock()
	s.helper = capture
	s.mu.Unlock()
}

func copyCapture(capture Capture) Capture {
	out := capture
	out.ALPN = append([]string(nil), capture.ALPN...)
	return out
}

// reset clears the process-wide state. Tests use it; the page never does.
func reset() {
	current.mu.Lock()
	current.channels = nil
	current.goHello = Capture{}
	current.helper = Capture{}
	current.mu.Unlock()
	current.goOnce = sync.Once{}
	current.helpOnce = sync.Once{}
}