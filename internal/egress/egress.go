// Package egress defines the contract shared by account-bound upstream
// transports (plain, Claude Code persona, Codex CLI persona), the ordered
// HTTP/1.1 sender and the transport registry. It depends on no relay, model
// or persona package, so each of those compiles on its own.
package egress

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"
)

// ErrClosed is returned for exchanges started on a retired transport generation.
var ErrClosed = errors.New("egress: transport closed")

// Transport kinds: the channel persona values plus the plain account-owned
// transport used by strict channels without a persona.
const (
	KindPlain      = "plain"
	KindClaudeCode = "claude-code"
	KindCodexCLI   = "codex-cli"
)

// Header is one request header line exactly as written on the wire.
// Name casing, position and duplicates are preserved.
type Header struct {
	Name  string
	Value string
}

// Request is a fully serialized upstream HTTP/1.1 request. A Sender writes the
// request line and Headers verbatim and in order, adding nothing: Host and
// Content-Length must already sit where the client profile puts them.
type Request struct {
	Method  string
	Scheme  string // "https" or "http"
	Host    string // dial authority host[:port]; TLS SNI is the host part
	Target  string // request target: path plus optional query
	Headers []Header
	Body    []byte
}

// Sender sends Requests over one connection pool owned by a single account
// generation. The returned body is de-chunked and content-decoded, with
// Content-Encoding, Content-Length and Transfer-Encoding removed from the
// response Header. Reading the body to EOF and closing it returns the
// connection to the pool when keep-alive allows; closing it earlier, or
// cancelling ctx at any point, aborts the connection.
type Sender interface {
	Send(ctx context.Context, req *Request) (*http.Response, error)
	CloseIdleConnections()
	Stats() PoolStats
}

// PoolStats is a point-in-time view of one Sender's connection pool.
type PoolStats struct {
	Idle    int   `json:"idle"`
	Active  int   `json:"active"`
	Dials   int64 `json:"dials"`
	Reused  int64 `json:"reused"`  // exchanges served by a pooled connection
	Resumed int64 `json:"resumed"` // TLS handshakes that resumed an earlier session
}

// Transport is the http.RoundTripper bound to one account generation.
// Close retires it: later RoundTrips fail with ErrClosed, exchanges already in
// flight run to completion, and pooled connections close once idle.
type Transport interface {
	http.RoundTripper
	CloseIdleConnections()
	Close()
	Status() Status
}

// Status describes one transport for the admin status page.
type Status struct {
	Kind      string    `json:"kind"`
	Profile   string    `json:"profile,omitempty"`
	AccountID int       `json:"account_id,omitempty"`
	Proxy     string    `json:"proxy"` // credentials redacted
	InFlight  int       `json:"in_flight"`
	Closed    bool      `json:"closed"`
	Pool      PoolStats `json:"pool"`
	Recent    []Event   `json:"recent"`
}

// Event records the outcome of one upstream exchange. It never carries
// credentials, request bodies or identity seeds.
type Event struct {
	At         time.Time `json:"at"`
	Session    string    `json:"session,omitempty"`
	Status     int       `json:"status"`
	Outcome    string    `json:"outcome"` // ok | upstream_error | transport_error | canceled | truncated | refused
	DurationMS int64     `json:"duration_ms"`
	BytesOut   int64     `json:"bytes_out"`
	BytesIn    int64     `json:"bytes_in"`
	RetryAfter string    `json:"retry_after,omitempty"`
	Error      string    `json:"error,omitempty"`
}

// Ring keeps the most recent events of one transport.
type Ring struct {
	mu    sync.Mutex
	items []Event
	next  int
	full  bool
}

// NewRing returns a ring holding the last n events.
func NewRing(n int) *Ring {
	if n < 1 {
		n = 1
	}
	return &Ring{items: make([]Event, n)}
}

// Add records an event, overwriting the oldest one when full.
func (r *Ring) Add(e Event) {
	r.mu.Lock()
	r.items[r.next] = e
	r.next = (r.next + 1) % len(r.items)
	if r.next == 0 {
		r.full = true
	}
	r.mu.Unlock()
}

// Snapshot returns the recorded events, oldest first.
func (r *Ring) Snapshot() []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.full {
		return append([]Event(nil), r.items[:r.next]...)
	}
	out := make([]Event, 0, len(r.items))
	out = append(out, r.items[r.next:]...)
	return append(out, r.items[:r.next]...)
}
