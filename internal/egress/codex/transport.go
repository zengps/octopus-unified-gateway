package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/egress"
)

// Options binds one immutable transport generation to one account identity.
// ProxyURL is empty (direct) or http://[user:pass@]host:port: the helper only
// speaks HTTP CONNECT. Zero limits take the bridge defaults (1800 s, 64 MiB,
// 128 MiB); Insecure skips upstream certificate checks and is for tests only.
type Options struct {
	Profile          *Profile
	State            *State
	Namespace        string
	Instructions     string // "top" (default) or "fold"
	ProxyURL         string
	HelperPath       string
	Insecure         bool
	TotalTimeout     time.Duration
	MaxRequestBytes  int64
	MaxResponseBytes int64
	AccountID        int
	ProfileID        string
	Events           *egress.Ring
}

type transport struct {
	o            Options
	static       map[string]string
	proxy        string // host:port for --proxy
	proxyAuth    string // user:pass for --proxy-auth
	proxyDisplay string // credentials redacted

	mu       sync.Mutex
	closed   bool
	inFlight int
	helpers  int
	spawned  int64
}

var _ egress.Transport = (*transport)(nil)

// New validates o and returns a transport that runs one helper per exchange.
func New(o Options) (egress.Transport, error) {
	if o.Profile == nil {
		return nil, errors.New("codex: profile is required")
	}
	if o.State == nil {
		return nil, errors.New("codex: state is required")
	}
	if strings.TrimSpace(o.Namespace) == "" {
		return nil, errors.New("codex: namespace is required")
	}
	if o.Instructions == "" {
		o.Instructions = "top"
	}
	if o.Instructions != "top" && o.Instructions != "fold" {
		return nil, fmt.Errorf("codex: instructions must be top or fold, got %q", o.Instructions)
	}
	if o.TotalTimeout < 0 || o.MaxRequestBytes < 0 || o.MaxResponseBytes < 0 {
		return nil, errors.New("codex: timeout and byte limits must not be negative")
	}
	if o.TotalTimeout == 0 {
		o.TotalTimeout = 1800 * time.Second
	}
	if o.TotalTimeout < time.Millisecond || o.TotalTimeout.Milliseconds() > math.MaxInt32 {
		return nil, errors.New("codex: total timeout must be between 1 ms and the helper's int32 millisecond range")
	}
	if o.MaxRequestBytes == 0 {
		o.MaxRequestBytes = 64 << 20
	}
	if o.MaxResponseBytes == 0 {
		o.MaxResponseBytes = 128 << 20
	}
	if o.MaxRequestBytes == math.MaxInt64 || o.MaxResponseBytes == math.MaxInt64 {
		return nil, errors.New("codex: byte limits are too large")
	}
	t := &transport{o: o, proxyDisplay: "direct"}
	if err := t.configureProxy(o.ProxyURL); err != nil {
		return nil, err
	}
	if err := helperPlatformError(); err != nil {
		return nil, err
	}
	if o.HelperPath == "" {
		return nil, errors.New("codex: helper path is required")
	}
	profile, static, err := copyProfile(o.Profile)
	if err != nil {
		return nil, err
	}
	t.o.Profile, t.static = profile, static
	if t.o.Events == nil {
		t.o.Events = egress.NewRing(128)
	}
	return t, nil
}

func (t *transport) configureProxy(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.Hostname() == "" || u.Port() == "" || u.Opaque != "" || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("codex: proxy must be http://[user:pass@]host:port")
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return errors.New("codex: invalid proxy port")
	}
	// Helper splits the last colon; TcpClient accepts an unbracketed IPv6 host.
	t.proxy = u.Hostname() + ":" + u.Port()
	t.proxyDisplay = "http://" + u.Host
	if u.User != nil {
		password, _ := u.User.Password()
		t.proxyAuth = u.User.Username() + ":" + password
	}
	return nil
}

func copyProfile(in *Profile) (*Profile, map[string]string, error) {
	out := *in
	out.HeaderOrder = append([]string(nil), in.HeaderOrder...)
	out.BodyOrder = append([]string(nil), in.BodyOrder...)
	out.CMOrder = append([]string(nil), in.CMOrder...)
	out.TMOrder = append([]string(nil), in.TMOrder...)
	out.StaticHeaders = make(map[string]string, len(in.StaticHeaders))
	out.TMStatic = make(map[string]json.RawMessage, len(in.TMStatic))
	out.BodyDefaults = make(map[string]json.RawMessage, len(in.BodyDefaults))
	for key, value := range in.StaticHeaders {
		out.StaticHeaders[key] = value
	}
	for key, value := range in.TMStatic {
		out.TMStatic[key] = append(json.RawMessage(nil), value...)
	}
	for key, value := range in.BodyDefaults {
		out.BodyDefaults[key] = append(json.RawMessage(nil), value...)
	}
	static := make(map[string]string, len(out.StaticHeaders))
	for key, value := range out.StaticHeaders {
		if !validFieldName(key) || strings.ContainsAny(value, "\r\n\x00") {
			return nil, nil, errors.New("codex: invalid static header")
		}
		static[key] = value
	}
	dynamic := map[string]bool{"x-codex-window-id": true, "x-codex-turn-metadata": true, "x-client-request-id": true, "session-id": true, "thread-id": true, "authorization": true, "host": true, "content-length": true}
	seen := make(map[string]bool, len(out.HeaderOrder))
	for _, key := range out.HeaderOrder {
		if seen[key] || !validFieldName(key) || key != strings.ToLower(key) {
			return nil, nil, errors.New("codex: invalid ordered header template")
		}
		seen[key] = true
		if _, ok := static[key]; !ok && !dynamic[key] {
			return nil, nil, fmt.Errorf("codex: missing header value %s", key)
		}
	}
	for key := range dynamic {
		if !seen[key] {
			return nil, nil, fmt.Errorf("codex: missing header slot %s", key)
		}
	}
	for _, key := range []string{"model", "instructions", "input", "tools", "store", "stream", "prompt_cache_key", "client_metadata"} {
		found := false
		for _, name := range out.BodyOrder {
			if name == key {
				found = true
				break
			}
		}
		if !found {
			return nil, nil, fmt.Errorf("codex: missing body slot %s", key)
		}
	}
	return &out, static, nil
}

func (t *transport) begin() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return false
	}
	t.inFlight++
	return true
}

// Helpers have no idle pool: every framed response kills and reaps its child.
func (t *transport) CloseIdleConnections() {}
func (t *transport) Close()                { t.mu.Lock(); t.closed = true; t.mu.Unlock() }
func (t *transport) Status() egress.Status {
	t.mu.Lock()
	s := egress.Status{Kind: egress.KindCodexCLI, Profile: t.o.ProfileID, AccountID: t.o.AccountID, Proxy: t.proxyDisplay, InFlight: t.inFlight, Closed: t.closed, Pool: egress.PoolStats{Active: t.helpers, Dials: t.spawned}}
	t.mu.Unlock()
	s.Recent = t.o.Events.Snapshot()
	return s
}

// RoundTrip owns one exchange: the caller's JSON body is rebuilt into the
// codex wire shape, run through one helper, and the response is de-framed
// here. Everything after response headers surfaces as a body Read error.
func (t *transport) RoundTrip(request *http.Request) (*http.Response, error) {
	if !t.begin() {
		return nil, egress.ErrClosed
	}
	x := &exchange{t: t, started: time.Now()}
	response, err := t.roundTrip(x, request)
	if err != nil {
		x.finish(outcomeOf(err), err)
	}
	return response, err
}

func (t *transport) roundTrip(x *exchange, request *http.Request) (*http.Response, error) {
	if request == nil || request.URL == nil {
		return nil, refused(errors.New("codex: request URL is required"))
	}
	if request.URL.Scheme != "https" {
		return nil, refused(fmt.Errorf("codex: upstream scheme must be https, got %q", request.URL.Scheme))
	}
	hostname := strings.ToLower(request.URL.Hostname())
	if hostname == "" {
		return nil, refused(errors.New("codex: request URL has no host"))
	}
	port := request.URL.Port()
	if port == "" {
		port = "443"
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return nil, refused(fmt.Errorf("codex: invalid upstream port %q", port))
	}
	credential := credentialOf(request)
	if credential == "" {
		return nil, refused(errors.New("codex: request has no bearer credential"))
	}

	raw, err := readRequest(request.Body, t.o.MaxRequestBytes)
	if err != nil {
		return nil, err
	}
	body, err := decodeJSONValue(raw)
	if err != nil {
		return nil, refused(fmt.Errorf("invalid JSON body: %w", err))
	}
	object, ok := body.(*jsonObject)
	if !ok {
		return nil, refused(errors.New("invalid JSON body: body must be a JSON object"))
	}
	wantStream := pythonTruthy(object.vals["stream"])

	root := conversationRoot(object, request.Header.Get("session-id"))
	identity, err := t.o.State.Identity(t.o.Namespace, root, time.Now())
	if err != nil {
		return nil, transportFailed(err)
	}
	x.session = identity.SessionID
	turnJSON, clientMetadata, err := buildMetadata(t.o.Profile, object, identity)
	if err != nil {
		return nil, refused(err)
	}
	payload, err := buildBody(t.o.Profile, object, identity, clientMetadata, t.o.Instructions == "fold")
	if err != nil {
		return nil, refused(err)
	}
	x.bytesOut = int64(len(payload))
	wireHead, err := t.buildWire(request, hostname, credential, identity, turnJSON, payload)
	if err != nil {
		return nil, refused(err)
	}

	ctx, cancel := context.WithTimeout(request.Context(), t.o.TotalTimeout)
	x.ctx = ctx
	helper, err := startHelper(ctx, t.o.HelperPath, t.helperArgs(hostname, port))
	if err != nil {
		failure := timedOut(ctx, err)
		cancel()
		return nil, failure
	}
	t.mu.Lock()
	t.helpers++
	t.spawned++
	t.mu.Unlock()
	x.cancel = cancel
	var doneOnce sync.Once
	done := func() { doneOnce.Do(func() { helper.reap(); t.mu.Lock(); t.helpers--; t.mu.Unlock(); cancel() }) }
	if err := helper.writeRequest(ctx, wireHead, payload); err != nil {
		failure := timedOut(ctx, err)
		done()
		return nil, failure
	}
	headBytes, err := readHead(helper.stdoutReader())
	if err != nil {
		failure := timedOut(ctx, helperHeadError(helper, err))
		done()
		return nil, failure
	}
	head, err := parseHead(headBytes)
	if err != nil {
		done()
		return nil, transportFailed(err)
	}
	x.setStatus(head.code, head.retryAfter)
	return t.deliver(x, request, helper, head, wantStream, done)
}

func (t *transport) helperArgs(host, port string) []string {
	args := []string{"--target", host, "--port", port, "--sni", host, "--read-timeout-ms", strconv.FormatInt(t.o.TotalTimeout.Milliseconds(), 10)}
	if t.proxy != "" {
		args = append(args, "--proxy", t.proxy)
		if t.proxyAuth != "" {
			args = append(args, "--proxy-auth", t.proxyAuth)
		}
	}
	if t.o.Insecure {
		args = append(args, "--insecure")
	}
	return args
}

func credentialOf(r *http.Request) string {
	value := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(value) >= 7 && strings.EqualFold(value[:7], "Bearer ") {
		return strings.TrimSpace(value[7:])
	}
	return ""
}

func (t *transport) buildWire(r *http.Request, host, credential string, id Identity, tm string, payload []byte) ([]byte, error) {
	values := make(map[string]string, len(t.static)+8)
	for key, value := range t.static {
		values[key] = value
	}
	values["x-codex-window-id"], values["x-codex-turn-metadata"] = id.WindowID, tm
	values["x-client-request-id"], values["session-id"], values["thread-id"] = id.SessionID, id.SessionID, id.ThreadID
	values["authorization"], values["host"], values["content-length"] = "Bearer "+credential, host, strconv.Itoa(len(payload))
	target := r.URL.RequestURI()
	if r.URL.Path == "" {
		target = "/v1/responses"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
	}
	if strings.ContainsAny(target, "\r\n\x00 ") {
		return nil, errors.New("codex: invalid request target")
	}
	head := []byte("POST " + target + " HTTP/1.1\r\n")
	for _, name := range t.o.Profile.HeaderOrder {
		value := values[name]
		if strings.ContainsAny(value, "\r\n\x00") {
			return nil, fmt.Errorf("codex: invalid value for %s", name)
		}
		head = append(head, name...)
		head = append(head, ':', ' ')
		head = append(head, value...)
		head = append(head, '\r', '\n')
	}
	return append(head, '\r', '\n'), nil
}

func readRequest(body io.ReadCloser, limit int64) ([]byte, error) {
	if body == nil {
		return nil, nil
	}
	defer body.Close()
	raw, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, refused(err)
	}
	if int64(len(raw)) > limit {
		return nil, refused(errors.New("codex: request exceeds max-request-bytes"))
	}
	return raw, nil
}

type exchangeError struct {
	outcome string
	err     error
}

func (e *exchangeError) Error() string { return e.err.Error() }
func (e *exchangeError) Unwrap() error { return e.err }
func refused(err error) error          { return &exchangeError{"refused", err} }
func transportFailed(err error) error  { return &exchangeError{outcomeOf(err), err} }
func timedOut(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return &exchangeError{"canceled", ctx.Err()}
	}
	return transportFailed(err)
}
func outcomeOf(err error) string {
	var tagged *exchangeError
	if errors.As(err, &tagged) {
		return tagged.outcome
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "canceled"
	}
	var frame *framingError
	var cap *capError
	if errors.As(err, &frame) || errors.As(err, &cap) {
		return "truncated"
	}
	return "transport_error"
}

type exchange struct {
	t                 *transport
	started           time.Time
	mu                sync.Mutex
	finished          bool
	session           string
	status            int
	retryAfter        string
	bytesOut, bytesIn int64
	cancel            context.CancelFunc
	ctx               context.Context
}

func (x *exchange) setStatus(status int, retryAfter string) {
	x.mu.Lock()
	x.status, x.retryAfter = status, retryAfter
	x.mu.Unlock()
}
func (x *exchange) addBytes(n int) { x.mu.Lock(); x.bytesIn += int64(n); x.mu.Unlock() }
func (x *exchange) finish(outcome string, err error) {
	x.mu.Lock()
	if x.finished {
		x.mu.Unlock()
		return
	}
	x.finished = true
	if outcome == "" {
		outcome = "ok"
		if x.status >= 400 {
			outcome = "upstream_error"
		}
	}
	event := egress.Event{At: time.Now(), Session: x.session, Status: x.status, Outcome: outcome, DurationMS: time.Since(x.started).Milliseconds(), BytesOut: x.bytesOut, BytesIn: x.bytesIn, RetryAfter: x.retryAfter}
	if err != nil {
		event.Error = err.Error()
	}
	x.mu.Unlock()
	x.t.o.Events.Add(event)
	x.t.mu.Lock()
	x.t.inFlight--
	x.t.mu.Unlock()
}

func (t *transport) deliver(x *exchange, request *http.Request, helper *helperProcess, head responseHead, wantStream bool, done func()) (*http.Response, error) {
	framed := newFramedReader(helper.stdoutReader(), head, t.o.MaxResponseBytes)
	response := &http.Response{Status: head.status, StatusCode: head.code, Proto: head.proto, ProtoMajor: head.major, ProtoMinor: head.minor, Header: head.header, ContentLength: -1, Request: request}
	if wantStream {
		body := &responseBody{source: framed, ctx: x.ctx, abort: helper.abort, done: done, x: x, count: true}
		if strings.Contains(strings.ToLower(head.contentType), "event-stream") {
			body.watch = egress.NewStreamEnd("response.completed", "response.incomplete")
		}
		response.Body = body
		if !head.chunked && head.length == 0 {
			done()
		}
		return response, nil
	}
	raw, err := io.ReadAll(framed)
	x.addBytes(len(raw))
	if err != nil {
		failure := timedOut(x.ctx, err)
		done()
		return nil, failure
	}
	if x.ctx.Err() != nil {
		failure := x.ctx.Err()
		done()
		return nil, failure
	}
	done()
	if strings.Contains(strings.ToLower(head.contentType), "event-stream") {
		raw, err = foldResponsesSSE(raw)
		if err != nil {
			return nil, transportFailed(err)
		}
		head.contentType = "application/json"
	}
	if head.contentType == "" {
		head.contentType = "application/json"
	}
	response.Header.Set("Content-Type", head.contentType)
	response.ContentLength = int64(len(raw))
	response.Body = &responseBody{source: bytes.NewReader(raw), ctx: context.Background(), abort: func() {}, done: func() {}, x: x}
	return response, nil
}

// The caller owns the final inflight reference until EOF or Close. Process
// cleanup is independent: cancellation and complete framing terminate the
// helper even when the caller does not make another Read call.
type responseBody struct {
	source      io.Reader
	ctx         context.Context
	abort, done func()
	x           *exchange
	count       bool
	watch       *egress.StreamEnd // nil unless the body is an event stream
	mu          sync.Mutex
	terminal    error
	closed      bool
}

func (b *responseBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.terminal != nil {
		return 0, b.terminal
	}
	if b.closed {
		return 0, http.ErrBodyReadAfterClose
	}
	if len(p) == 0 {
		return 0, nil
	}
	if err := b.ctx.Err(); err != nil {
		return b.end(0, err)
	}
	n, err := b.source.Read(p)
	if b.count {
		b.x.addBytes(n)
	}
	b.watch.Feed(p[:n])
	if cause := b.ctx.Err(); cause != nil {
		err = cause
	}
	if err != nil {
		return b.end(n, err)
	}
	return n, nil
}
func (b *responseBody) end(n int, err error) (int, error) {
	b.terminal = err
	b.done()
	if err == io.EOF {
		b.x.finish("", nil)
	} else {
		b.x.finish(outcomeOf(err), err)
	}
	return n, err
}
func (b *responseBody) Close() error {
	// A concurrent Read may hold mu while blocked in a pipe. Kill first to
	// unblock it; never wait for that mutex before terminating the helper.
	b.abort()
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	b.done()
	if b.terminal == nil {
		if b.watch.Seen() {
			// The relay stops reading once it has parsed the terminal event.
			b.x.finish("", nil)
			return nil
		}
		err := b.ctx.Err()
		if err == nil {
			err = errors.New("codex: response body closed before EOF")
		}
		b.terminal = err
		b.x.finish("truncated", err)
	}
	return nil
}
