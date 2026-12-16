package claude

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/egress"
)

const (
	defaultMaxRequestBytes  = int64(32 * 1024 * 1024)
	defaultMaxResponseBytes = int64(128 * 1024 * 1024)
)

var (
	errRequestTooLarge  = errors.New("claude: request body too large")
	errResponseTooLarge = errors.New("claude: response body too large")
)

type Options struct {
	Profile          *Profile
	Seed             *Seed
	Namespace        string
	Gate             string
	Auth             string
	PinnedBeta       string
	PinnedVersion    string
	Sender           egress.Sender
	AccountID        int
	ProfileID        string
	Proxy            string
	MaxRequestBytes  int64
	MaxResponseBytes int64
	Events           *egress.Ring
}

type transport struct {
	profile   Profile
	seed      *Seed
	namespace string
	gate      string
	auth      string
	beta      string
	version   string
	sender    egress.Sender
	accountID int
	profileID string
	proxy     string
	maxReq    int64
	maxResp   int64
	events    *egress.Ring

	mu       sync.Mutex
	closed   bool
	inFlight int
}

var _ egress.Transport = (*transport)(nil)

func New(options Options) (egress.Transport, error) {
	if options.Profile == nil {
		return nil, errors.New("claude: profile is required")
	}
	if len(options.Profile.HeaderOrder) == 0 {
		return nil, errors.New("claude: profile has no ordered headers")
	}
	if options.Seed == nil || len(options.Seed.raw) < 32 {
		return nil, errors.New("claude: initialized identity seed is required")
	}
	if strings.TrimSpace(options.Namespace) == "" {
		return nil, errors.New("claude: namespace is required")
	}
	if options.Sender == nil {
		return nil, errors.New("claude: sender is required")
	}
	switch options.Gate {
	case "basic", "any", "ag":
	default:
		return nil, fmt.Errorf("claude: invalid gate %q", options.Gate)
	}
	switch options.Auth {
	case "x-api-key", "bearer":
	default:
		return nil, fmt.Errorf("claude: invalid auth mode %q", options.Auth)
	}
	if options.MaxRequestBytes < 0 || options.MaxResponseBytes < 0 {
		return nil, errors.New("claude: byte limits must not be negative")
	}
	if options.MaxRequestBytes == 0 {
		options.MaxRequestBytes = defaultMaxRequestBytes
	}
	if options.MaxResponseBytes == 0 {
		options.MaxResponseBytes = defaultMaxResponseBytes
	}
	if options.MaxRequestBytes == math.MaxInt64 || options.MaxResponseBytes == math.MaxInt64 {
		return nil, errors.New("claude: byte limits are too large")
	}
	if options.Events == nil {
		options.Events = egress.NewRing(128)
	}
	profile := Profile{
		HeaderOrder: append([]egress.Header(nil), options.Profile.HeaderOrder...),
		BodyOrder:   append([]string(nil), options.Profile.BodyOrder...),
		CapturePath: options.Profile.CapturePath,
	}
	return &transport{
		profile:   profile,
		seed:      options.Seed,
		namespace: options.Namespace,
		gate:      options.Gate,
		auth:      options.Auth,
		beta:      options.PinnedBeta,
		version:   options.PinnedVersion,
		sender:    options.Sender,
		accountID: options.AccountID,
		profileID: options.ProfileID,
		proxy:     redactProxy(options.Proxy),
		maxReq:    options.MaxRequestBytes,
		maxResp:   options.MaxResponseBytes,
		events:    options.Events,
	}, nil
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

func (t *transport) end() {
	t.mu.Lock()
	t.inFlight--
	retired := t.closed && t.inFlight == 0
	t.mu.Unlock()
	if retired {
		t.sender.CloseIdleConnections()
	}
}

func (t *transport) RoundTrip(request *http.Request) (*http.Response, error) {
	if !t.begin() {
		return nil, egress.ErrClosed
	}
	exchange := newExchange(t, request)

	fail := func(outcome string, err error) (*http.Response, error) {
		exchange.finish(outcome, err)
		return nil, err
	}
	if request == nil || request.URL == nil {
		return fail("refused", errors.New("claude: request URL is required"))
	}
	if request.Body != nil {
		defer request.Body.Close()
	}
	if !strings.HasSuffix(request.URL.Path, "/messages") {
		return fail("refused", fmt.Errorf("claude: refusing non-messages path %q", request.URL.Path))
	}

	ctx := request.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return fail("canceled", err)
	}

	rawBody, err := readRequestBody(request.Body, request.ContentLength, t.maxReq)
	if err != nil {
		outcome := "refused"
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			outcome = "canceled"
		}
		return fail(outcome, err)
	}

	body, err := parseObject(rawBody)
	if err != nil {
		return fail("refused", fmt.Errorf("claude: invalid JSON request body: %w", err))
	}

	callerStream, _ := body.get("stream")
	inboundSession := request.Header.Get("x-claude-code-session-id")
	ident, undo, err := t.rewrite(body, inboundSession)
	if err != nil {
		return fail("refused", err)
	}

	forceStream := (t.gate == "any" || t.gate == "ag") && !pythonTruthy(callerStream)
	if forceStream {
		body.set("stream", true)
	}
	orderTopLevel(body, t.profile.BodyOrder)
	payload, err := marshalJSON(body, true, false, false)
	if err != nil {
		return fail("refused", fmt.Errorf("claude: encode request body: %w", err))
	}
	exchange.session = ident.session
	exchange.bytesOut = int64(len(payload))

	targetURL := request.URL
	if targetURL.Scheme == "" || targetURL.Host == "" {
		return fail("refused", errors.New("claude: absolute upstream URL is required"))
	}
	outbound := &egress.Request{
		Method:  request.Method,
		Scheme:  strings.ToLower(targetURL.Scheme),
		Host:    targetURL.Host,
		Target:  targetURL.RequestURI(),
		Headers: t.headersFor(request, targetURL.Host, ident, len(payload)),
		Body:    payload,
	}

	upstream, err := t.sender.Send(ctx, outbound)
	if err != nil {
		outcome := "transport_error"
		if ctx.Err() != nil {
			outcome = "canceled"
		}
		if upstream != nil && upstream.Body != nil {
			_ = upstream.Body.Close()
		}
		return fail(outcome, fmt.Errorf("claude: upstream request failed before response headers: %w", err))
	}
	if upstream == nil {
		return fail("transport_error", errors.New("claude: sender returned a nil response"))
	}
	exchange.setResponse(upstream.StatusCode, upstream.Header.Get("Retry-After"))

	if upstream.Body == nil {
		upstream.Body = io.NopCloser(bytes.NewReader(nil))
	}
	if !forceStream {
		return t.streamingResponse(request, upstream, exchange, undo), nil
	}
	return t.foldedResponse(ctx, request, upstream, exchange, undo)
}

func orderTopLevel(body *orderedObject, captured []string) {
	original := append([]string(nil), body.keys...)
	ordered := make([]string, 0, len(original))
	seen := make(map[string]bool, len(original))
	for _, key := range captured {
		if _, exists := body.values[key]; exists && !seen[key] {
			ordered = append(ordered, key)
			seen[key] = true
		}
	}
	for _, key := range original {
		if !seen[key] {
			ordered = append(ordered, key)
		}
	}
	body.keys = ordered
}

func (t *transport) headersFor(request *http.Request, host string, ident identity, payloadLength int) []egress.Header {
	credential := strings.TrimSpace(request.Header.Get("x-api-key"))
	if t.auth == "bearer" {
		credential = strings.TrimSpace(request.Header.Get("Authorization"))
		if len(credential) >= 7 && strings.EqualFold(credential[:7], "Bearer ") {
			credential = strings.TrimSpace(credential[7:])
		}
	} else if credential == "" {
		credential = strings.TrimSpace(request.Header.Get("Authorization"))
		if len(credential) >= 7 && strings.EqualFold(credential[:7], "Bearer ") {
			credential = strings.TrimSpace(credential[7:])
		}
	}
	headers := make([]egress.Header, 0, len(t.profile.HeaderOrder))
	for _, captured := range t.profile.HeaderOrder {
		lower := strings.ToLower(captured.Name)
		value := captured.Value
		switch lower {
		case "authorization":
			if t.auth != "bearer" {
				continue
			}
			value = "Bearer " + credential
		case "x-api-key":
			if t.auth != "x-api-key" {
				continue
			}
			value = credential
		case "host":
			value = host
		case "content-length":
			value = strconv.Itoa(payloadLength)
		case "x-claude-code-session-id":
			value = ident.session
		case "accept-encoding":
			if value == "" {
				value = "gzip, deflate, br, zstd"
			}
		case "anthropic-beta":
			if t.beta != "" {
				value = t.beta
			}
			value = t.gateBeta(value)
		case "anthropic-version":
			if t.version != "" {
				value = t.version
			}
		}
		if value == "" {
			continue
		}
		headers = append(headers, egress.Header{Name: captured.Name, Value: value})
	}
	return headers
}

func (t *transport) streamingResponse(
	request *http.Request,
	upstream *http.Response,
	exchange *exchange,
	undo map[string]string,
) *http.Response {
	header := filteredResponseHeaders(upstream.Header, false)
	streaming := strings.Contains(strings.ToLower(upstream.Header.Get("Content-Type")), "event-stream")
	var restorer *responseRestorer
	if len(undo) != 0 {
		restorer = newResponseRestorer(undo, streaming)
	}
	body := newManagedBody(upstream.Body, restorer, t.maxResp, exchange, true)
	if streaming {
		body.watch = egress.NewStreamEnd("message_stop")
	}
	return makeResponse(upstream, request, header, body, -1)
}

func (t *transport) foldedResponse(
	ctx context.Context,
	request *http.Request,
	upstream *http.Response,
	exchange *exchange,
	undo map[string]string,
) (*http.Response, error) {
	raw, readErr := readResponseBody(upstream.Body, t.maxResp)
	_ = upstream.Body.Close()
	exchange.addBytesIn(int64(len(raw)))
	if readErr != nil {
		if ctx.Err() != nil {
			exchange.finish("canceled", ctx.Err())
			return nil, ctx.Err()
		}
		message := readErr.Error()
		return t.syntheticFoldFailure(request, upstream, exchange, message), nil
	}

	responseBody := raw
	responseType := upstream.Header.Get("Content-Type")
	if responseType == "" {
		responseType = "application/json"
	}

	if upstream.StatusCode == http.StatusOK &&
		strings.Contains(strings.ToLower(upstream.Header.Get("Content-Type")), "event-stream") {
		folded, ok := foldAnthropicSSE(raw)
		if !ok {
			return t.syntheticFoldFailure(request, upstream, exchange,
				"upstream Anthropic stream had no complete message"), nil
		}
		responseBody, _ = marshalJSON(folded, true, false, false)
		if len(undo) != 0 {
			restorer := newResponseRestorer(undo, false)
			restorer.feed(responseBody)
			responseBody = restorer.finish()
		}
		responseType = "application/json"
	}
	exchange.forceOutcome = ""
	header := filteredResponseHeaders(upstream.Header, true)
	header.Set("Content-Type", responseType)
	body := newManagedBody(
		io.NopCloser(bytes.NewReader(responseBody)),
		nil,
		int64(len(responseBody))+1,
		exchange,
		false,
	)
	return makeResponse(upstream, request, header, body, int64(len(responseBody))), nil
}

func (t *transport) syntheticFoldFailure(
	request *http.Request,
	upstream *http.Response,
	exchange *exchange,
	message string,
) *http.Response {
	object := newOrderedObject()
	detail := newOrderedObject()
	detail.set("type", "egress_bridge_upstream")
	detail.set("message", message)
	object.set("error", detail)
	bodyBytes, _ := marshalJSON(object, false, false, false)

	exchange.setResponse(http.StatusBadGateway, upstream.Header.Get("Retry-After"))
	exchange.forceOutcome = "upstream_error"
	exchange.forceError = message

	header := filteredResponseHeaders(upstream.Header, true)
	header.Set("Content-Type", "application/json")
	body := newManagedBody(
		io.NopCloser(bytes.NewReader(bodyBytes)),
		nil,
		int64(len(bodyBytes))+1,
		exchange,
		false,
	)
	response := makeResponse(upstream, request, header, body, int64(len(bodyBytes)))
	response.StatusCode = http.StatusBadGateway
	response.Status = fmt.Sprintf("%d %s", http.StatusBadGateway, http.StatusText(http.StatusBadGateway))
	return response
}

func makeResponse(
	upstream *http.Response,
	request *http.Request,
	header http.Header,
	body io.ReadCloser,
	contentLength int64,
) *http.Response {
	response := &http.Response{
		Status:        upstream.Status,
		StatusCode:    upstream.StatusCode,
		Proto:         upstream.Proto,
		ProtoMajor:    upstream.ProtoMajor,
		ProtoMinor:    upstream.ProtoMinor,
		Header:        header,
		Body:          body,
		ContentLength: contentLength,
		Request:       request,
	}
	if response.Status == "" {
		response.Status = fmt.Sprintf("%d %s", response.StatusCode, http.StatusText(response.StatusCode))
	}
	return response
}

func filteredResponseHeaders(source http.Header, replaceContentType bool) http.Header {
	header := make(http.Header)
	drop := map[string]bool{
		"content-length":    true,
		"transfer-encoding": true,
		"content-encoding":  true,
		"connection":        true,
		"keep-alive":        true,
		"proxy-connection":  true,
		"upgrade":           true,
		"te":                true,
		"trailer":           true,
	}
	if replaceContentType {
		drop["content-type"] = true
	}
	for _, value := range source.Values("Connection") {
		for _, token := range strings.Split(value, ",") {
			if token = strings.TrimSpace(token); token != "" {
				drop[strings.ToLower(token)] = true
			}
		}
	}
	for name, values := range source {
		if drop[strings.ToLower(name)] {
			continue
		}
		for _, value := range values {
			header.Add(name, value)
		}
	}
	return header
}

func readRequestBody(body io.ReadCloser, declaredLength, limit int64) ([]byte, error) {
	if body == nil {
		return nil, nil
	}
	if declaredLength > limit {
		return nil, errRequestTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errRequestTooLarge
	}
	return data, nil
}

func readResponseBody(body io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errResponseTooLarge
	}
	return data, nil
}

func redactProxy(raw string) string {
	value := strings.TrimSpace(raw)
	if value == "" || strings.EqualFold(value, "direct") || strings.EqualFold(value, "none") {
		return "direct"
	}
	hasScheme := strings.Contains(value, "://")
	candidate := value
	if !hasScheme {
		candidate = "http://" + value
	}
	parsed, err := url.Parse(candidate)
	if err != nil || parsed.Hostname() == "" {
		return "unknown"
	}
	hostname := parsed.Hostname()
	if strings.Contains(hostname, ":") {
		hostname = "[" + hostname + "]"
	}
	authority := hostname
	if port := parsed.Port(); port != "" {
		authority = net.JoinHostPort(parsed.Hostname(), port)
	}
	if hasScheme {
		return strings.ToLower(parsed.Scheme) + "://" + authority
	}
	return authority
}

func (t *transport) CloseIdleConnections() {
	t.sender.CloseIdleConnections()
}

func (t *transport) Close() {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	t.mu.Unlock()
	t.sender.CloseIdleConnections()
}

func (t *transport) Status() egress.Status {
	t.mu.Lock()
	inFlight, closed := t.inFlight, t.closed
	t.mu.Unlock()

	var recent []egress.Event
	if t.events != nil {
		recent = t.events.Snapshot()
	}
	return egress.Status{
		Kind:      egress.KindClaudeCode,
		Profile:   t.profileID,
		AccountID: t.accountID,
		Proxy:     t.proxy,
		InFlight:  inFlight,
		Closed:    closed,
		Pool:      t.sender.Stats(),
		Recent:    recent,
	}
}

type exchange struct {
	transport *transport
	ctx       context.Context
	started   time.Time

	mu           sync.Mutex
	finished     bool
	session      string
	status       int
	retryAfter   string
	bytesOut     int64
	bytesIn      int64
	forceOutcome string
	forceError   string
}

func newExchange(t *transport, request *http.Request) *exchange {
	ctx := context.Background()
	if request != nil && request.Context() != nil {
		ctx = request.Context()
	}
	return &exchange{transport: t, ctx: ctx, started: time.Now()}
}

func (x *exchange) setResponse(status int, retryAfter string) {
	x.mu.Lock()
	x.status = status
	x.retryAfter = retryAfter
	x.mu.Unlock()
}

func (x *exchange) addBytesIn(count int64) {
	x.mu.Lock()
	x.bytesIn += count
	x.mu.Unlock()
}

func (x *exchange) finish(outcome string, err error) {
	x.mu.Lock()
	if x.finished {
		x.mu.Unlock()
		return
	}
	x.finished = true
	if x.forceOutcome != "" {
		outcome = x.forceOutcome
	}
	if outcome == "" {
		switch {
		case x.ctx.Err() != nil:
			outcome = "canceled"
		case x.status >= 500:
			outcome = "upstream_error"
		default:
			outcome = "ok"
		}
	}
	if x.forceError != "" {
		err = errors.New(x.forceError)
	}
	event := egress.Event{
		At:         time.Now(),
		Session:    x.session,
		Status:     x.status,
		Outcome:    outcome,
		DurationMS: time.Since(x.started).Milliseconds(),
		BytesOut:   x.bytesOut,
		BytesIn:    x.bytesIn,
		RetryAfter: x.retryAfter,
	}
	if err != nil {
		event.Error = err.Error()
	}
	x.mu.Unlock()

	x.transport.events.Add(event)
	x.transport.end()
}

type managedBody struct {
	source      io.ReadCloser
	restorer    *responseRestorer
	limit       int64
	exchange    *exchange
	countInput  bool
	scratch     []byte
	pending     []byte
	upstreamEOF bool
	restoredEOF bool
	pendingErr  error
	watch       *egress.StreamEnd // nil for non-streaming bodies
}

func newManagedBody(
	source io.ReadCloser,
	restorer *responseRestorer,
	limit int64,
	exchange *exchange,
	countInput bool,
) *managedBody {
	return &managedBody{
		source:     source,
		restorer:   restorer,
		limit:      limit,
		exchange:   exchange,
		countInput: countInput,
		scratch:    make([]byte, 32*1024),
	}
}

func (b *managedBody) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		if len(b.pending) != 0 {
			n := copy(p, b.pending)
			b.pending = b.pending[n:]
			return n, nil
		}
		if b.pendingErr != nil {
			b.exchange.finish(bodyErrorOutcome(b.exchange.ctx, b.pendingErr), b.pendingErr)
			return 0, b.pendingErr
		}
		if b.upstreamEOF {
			if !b.restoredEOF {
				b.restoredEOF = true
				if b.restorer != nil {
					b.pending = b.restorer.finish()
					if len(b.pending) != 0 {
						continue
					}
				}
			}
			b.exchange.finish("", nil)
			return 0, io.EOF
		}

		remaining := b.limit - b.exchangeBytesIn()
		if remaining <= 0 {
			var probe [1]byte
			n, err := b.source.Read(probe[:])
			if n > 0 {
				if b.countInput {
					b.exchange.addBytesIn(int64(n))
				}
				b.pendingErr = errResponseTooLarge
				_ = b.source.Close()
				if b.restorer != nil {
					b.pending = b.restorer.finish()
				}
				continue
			}
			if errors.Is(err, io.EOF) {
				b.upstreamEOF = true
				_ = b.source.Close()
				continue
			}
			if err != nil {
				b.setReadError(err)
				continue
			}
			return 0, nil
		}

		readSize := len(b.scratch)
		if remaining < int64(readSize) {
			readSize = int(remaining)
		}
		n, err := b.source.Read(b.scratch[:readSize])
		if n > 0 {
			if b.countInput {
				b.exchange.addBytesIn(int64(n))
			}
			b.watch.Feed(b.scratch[:n])
			if b.restorer != nil {
				b.pending = b.restorer.feed(b.scratch[:n])
			} else {
				b.pending = b.scratch[:n]
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				b.upstreamEOF = true
				_ = b.source.Close()
				if b.restorer != nil {
					b.pending = append(b.pending, b.restorer.finish()...)
				}
			} else {
				b.pendingErr = err
				_ = b.source.Close()
				if b.restorer != nil {
					b.pending = append(b.pending, b.restorer.finish()...)
				}
			}
		}
		if len(b.pending) != 0 {
			continue
		}
		if b.pendingErr != nil || b.upstreamEOF {
			continue
		}
		if n == 0 {
			return 0, nil
		}
	}
}

func (b *managedBody) setReadError(err error) {
	b.pendingErr = err
	_ = b.source.Close()
	if b.restorer != nil {
		b.pending = b.restorer.finish()
	}
}

func (b *managedBody) exchangeBytesIn() int64 {
	b.exchange.mu.Lock()
	defer b.exchange.mu.Unlock()
	if !b.countInput {
		return 0
	}
	return b.exchange.bytesIn
}

func (b *managedBody) Close() error {
	err := b.source.Close()
	switch {
	case b.watch.Seen():
		// The relay closes as soon as it has parsed message_stop.
		b.exchange.finish("ok", nil)
	case b.exchange.ctx.Err() != nil:
		b.exchange.finish("canceled", err)
	default:
		b.exchange.finish("truncated", err)
	}
	return err
}

func bodyErrorOutcome(ctx context.Context, err error) string {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "canceled"
	}
	if errors.Is(err, errResponseTooLarge) {
		return "truncated"
	}
	return "transport_error"
}
