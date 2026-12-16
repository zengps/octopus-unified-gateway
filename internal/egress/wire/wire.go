package wire

import (
	"bufio"
	"compress/gzip"
	"compress/zlib"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/bestruirui/octopus/internal/egress"
	"github.com/klauspost/compress/zstd"
	utls "github.com/refraction-networking/utls"
	xproxy "golang.org/x/net/proxy"
)

const (
	defaultMaxIdleConns = 2
	sessionCacheSize    = 64
)

var (
	errBodyClosed = errors.New("wire: response body closed")
	errNoProgress = errors.New("wire: no progress writing request")
)

// Config configures one independent ordered HTTP/1.1 sender.
//
// ClientHello contains a TLS ClientHello: the bare handshake message, or the
// whole handshake record as a capture stores it; New strips the five-byte record
// header. An empty ClientHello uses the standard crypto/tls client.
//
// ProxyURL is authoritative. Environment proxy variables are never consulted.
type Config struct {
	ClientHello []byte
	ALPN        []string
	ProxyURL    string

	RootCAs            *x509.CertPool
	InsecureSkipVerify bool

	DialTimeout           time.Duration
	TLSHandshakeTimeout   time.Duration
	ResponseHeaderTimeout time.Duration
	IdleReadTimeout       time.Duration

	MaxIdleConns    int
	IdleConnTimeout time.Duration
}

// Client is an independently pooled ordered HTTP/1.1 sender.
type Client struct {
	cfg Config

	proxyURL *url.URL

	tlsSessions  tls.ClientSessionCache
	utlsSessions utls.ClientSessionCache

	mu        sync.Mutex
	idle      map[string][]*pooledConn
	idleCount int
	active    int
	maxIdle   int

	dials   int64
	reused  int64
	resumed int64
}

// New constructs a Client with its own connection pool and TLS session cache.
func New(cfg Config) (*Client, error) {
	if cfg.DialTimeout < 0 ||
		cfg.TLSHandshakeTimeout < 0 ||
		cfg.ResponseHeaderTimeout < 0 ||
		cfg.IdleReadTimeout < 0 ||
		cfg.IdleConnTimeout < 0 {
		return nil, errors.New("wire: timeouts must not be negative")
	}
	if cfg.MaxIdleConns < 0 {
		return nil, errors.New("wire: MaxIdleConns must not be negative")
	}
	for _, protocol := range cfg.ALPN {
		if protocol == "" {
			return nil, errors.New("wire: ALPN contains an empty protocol")
		}
	}

	var proxyURL *url.URL
	var err error
	if cfg.ProxyURL != "" {
		proxyURL, err = url.Parse(cfg.ProxyURL)
		if err != nil {
			return nil, fmt.Errorf("wire: parse proxy URL: %w", err)
		}
		switch strings.ToLower(proxyURL.Scheme) {
		case "http", "https", "socks5", "socks5h":
		default:
			return nil, fmt.Errorf("wire: unsupported proxy scheme %q", proxyURL.Scheme)
		}
		if proxyURL.Host == "" {
			return nil, errors.New("wire: proxy URL has no host")
		}
	}

	c := &Client{
		cfg: Config{
			ClientHello:           append([]byte(nil), cfg.ClientHello...),
			ALPN:                  append([]string(nil), cfg.ALPN...),
			ProxyURL:              cfg.ProxyURL,
			RootCAs:               cfg.RootCAs,
			InsecureSkipVerify:    cfg.InsecureSkipVerify,
			DialTimeout:           cfg.DialTimeout,
			TLSHandshakeTimeout:   cfg.TLSHandshakeTimeout,
			ResponseHeaderTimeout: cfg.ResponseHeaderTimeout,
			IdleReadTimeout:       cfg.IdleReadTimeout,
			MaxIdleConns:          cfg.MaxIdleConns,
			IdleConnTimeout:       cfg.IdleConnTimeout,
		},
		proxyURL:    proxyURL,
		idle:        make(map[string][]*pooledConn),
		maxIdle:     cfg.MaxIdleConns,
		tlsSessions: tls.NewLRUClientSessionCache(sessionCacheSize),
		utlsSessions: utls.NewLRUClientSessionCache(
			sessionCacheSize,
		),
	}
	if c.maxIdle == 0 {
		c.maxIdle = defaultMaxIdleConns
	}

	if len(c.cfg.ClientHello) != 0 {
		// JA3 and the panel fingerprint accept a whole record, so the transport
		// must too: otherwise a catalog shows a JA3 for a hello it cannot send.
		hello, err := normalizeClientHello(c.cfg.ClientHello)
		if err != nil {
			return nil, fmt.Errorf("wire: invalid ClientHello: %w", err)
		}
		c.cfg.ClientHello = hello
		if _, _, err := JA3(c.cfg.ClientHello); err != nil {
			return nil, fmt.Errorf("wire: invalid ClientHello: %w", err)
		}

		record, err := clientHelloRecord(c.cfg.ClientHello)
		if err != nil {
			return nil, err
		}
		fingerprinter := &utls.Fingerprinter{
			AllowBluntMimicry: true,
			RealPSKResumption: true,
		}
		if _, err := fingerprinter.FingerprintClientHello(record); err != nil {
			return nil, fmt.Errorf("wire: fingerprint ClientHello: %w", err)
		}
	}

	return c, nil
}

// Send writes req exactly as an HTTP/1.1 request and parses the response.
func (c *Client) Send(ctx context.Context, req *egress.Request) (*http.Response, error) {
	if ctx == nil {
		return nil, errors.New("wire: nil context")
	}
	if req == nil {
		return nil, errors.New("wire: nil request")
	}
	if req.Scheme != "http" && req.Scheme != "https" {
		return nil, fmt.Errorf("wire: unsupported request scheme %q", req.Scheme)
	}
	if req.Host == "" {
		return nil, errors.New("wire: empty request host")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	authority, err := requestAuthority(req.Host, req.Scheme)
	if err != nil {
		return nil, err
	}
	key := req.Scheme + "\x00" + authority

	conn, err := c.acquire(ctx, req, key, authority)
	if err != nil {
		return nil, err
	}

	stopWatch := watchConn(ctx, conn.conn)
	defer stopWatch()

	if err := writeRequest(conn.conn, req); err != nil {
		stopWatch()
		c.release(conn, false)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("wire: write request: %w", err)
	}

	if c.cfg.ResponseHeaderTimeout > 0 {
		_ = conn.conn.SetReadDeadline(time.Now().Add(c.cfg.ResponseHeaderTimeout))
	}

	parseReq := &http.Request{
		Method: req.Method,
		Close:  requestWantsClose(req.Headers),
	}

	resp, err := http.ReadResponse(conn.reader, parseReq)
	if err != nil {
		stopWatch()
		c.release(conn, false)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("wire: read response headers: %w", err)
	}

	_ = conn.conn.SetReadDeadline(time.Time{})

	reader, closers, decoded, err := responseReader(resp)
	if err != nil {
		stopWatch()
		_ = resp.Body.Close()
		c.release(conn, false)
		return nil, err
	}

	if decoded {
		resp.ContentLength = -1
		resp.Uncompressed = false
	}
	resp.Header.Del("Content-Encoding")
	resp.Header.Del("Content-Length")
	resp.Header.Del("Transfer-Encoding")
	resp.TransferEncoding = nil

	state := &bodyState{
		client:   c,
		conn:     conn,
		reusable: !resp.Close && !parseReq.Close,
		stopCh:   make(chan struct{}),
		ctx:      ctx,
	}
	state.startWatcher()

	stopWatch()

	resp.Body = &responseBody{
		state:   state,
		reader:  reader,
		source:  resp.Body,
		closers: closers,
		decoded: decoded,
	}
	return resp, nil
}

// CloseIdleConnections closes all currently idle connections.
func (c *Client) CloseIdleConnections() {
	c.mu.Lock()
	idle := make([]*pooledConn, 0, c.idleCount)
	for key, conns := range c.idle {
		idle = append(idle, conns...)
		delete(c.idle, key)
	}
	c.idleCount = 0
	c.mu.Unlock()

	for _, conn := range idle {
		conn.close()
	}
}

// Stats returns a point-in-time view of this Client's pool.
func (c *Client) Stats() egress.PoolStats {
	c.mu.Lock()
	idle := c.idleCount
	active := c.active
	c.mu.Unlock()

	return egress.PoolStats{
		Idle:    idle,
		Active:  active,
		Dials:   atomic.LoadInt64(&c.dials),
		Reused:  atomic.LoadInt64(&c.reused),
		Resumed: atomic.LoadInt64(&c.resumed),
	}
}


type pooledConn struct {
	conn   net.Conn
	reader *bufio.Reader
	key    string
	idleAt time.Time

	closeOnce sync.Once
}

func (p *pooledConn) close() {
	p.closeOnce.Do(func() {
		_ = p.conn.Close()
	})
}

func (c *Client) acquire(
	ctx context.Context,
	req *egress.Request,
	key string,
	authority string,
) (*pooledConn, error) {
	now := time.Now()
	var expired []*pooledConn
	var selected *pooledConn

	c.mu.Lock()
	conns := c.idle[key]
	for len(conns) > 0 {
		last := len(conns) - 1
		candidate := conns[last]
		conns = conns[:last]
		c.idleCount--

		if c.cfg.IdleConnTimeout > 0 &&
			now.Sub(candidate.idleAt) >= c.cfg.IdleConnTimeout {
			expired = append(expired, candidate)
			continue
		}
		selected = candidate
		break
	}
	if len(conns) == 0 {
		delete(c.idle, key)
	} else {
		c.idle[key] = conns
	}
	c.active++
	if selected != nil {
		atomic.AddInt64(&c.reused, 1)
	}
	c.mu.Unlock()

	for _, conn := range expired {
		conn.close()
	}

	if selected != nil {
		if err := ctx.Err(); err != nil {
			c.release(selected, false)
			return nil, err
		}
		return selected, nil
	}

	conn, err := c.dial(ctx, req, authority)
	if err != nil {
		c.mu.Lock()
		c.active--
		c.mu.Unlock()
		return nil, err
	}
	return conn, nil
}

func (c *Client) release(conn *pooledConn, reusable bool) {
	if !reusable {
		conn.close()
		c.mu.Lock()
		c.active--
		c.mu.Unlock()
		return
	}

	c.mu.Lock()
	c.active--
	if c.idleCount >= c.maxIdle {
		c.mu.Unlock()
		conn.close()
		return
	}
	conn.idleAt = time.Now()
	c.idle[conn.key] = append(c.idle[conn.key], conn)
	c.idleCount++
	c.mu.Unlock()
}

func (c *Client) dial(
	ctx context.Context,
	req *egress.Request,
	authority string,
) (*pooledConn, error) {
	dialCtx := ctx
	cancel := func() {}
	if c.cfg.DialTimeout > 0 {
		dialCtx, cancel = context.WithTimeout(ctx, c.cfg.DialTimeout)
	}
	raw, err := c.dialRoute(dialCtx, authority)
	cancel()
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, fmt.Errorf("wire: dial %s: %w", authority, err)
	}
	atomic.AddInt64(&c.dials, 1)

	if req.Scheme == "https" {
		secured, resumed, err := c.dialTLS(ctx, raw, requestSNI(req.Host))
		if err != nil {
			_ = raw.Close()
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, err
		}
		if resumed {
			atomic.AddInt64(&c.resumed, 1)
		}
		raw = secured
	}

	return &pooledConn{
		conn:   raw,
		reader: bufio.NewReader(raw),
		key:    req.Scheme + "\x00" + authority,
	}, nil
}

func (c *Client) dialRoute(ctx context.Context, authority string) (net.Conn, error) {
	if c.proxyURL == nil {
		dialer := &net.Dialer{Timeout: c.cfg.DialTimeout}
		return dialer.DialContext(ctx, "tcp", authority)
	}

	switch strings.ToLower(c.proxyURL.Scheme) {
	case "socks5", "socks5h":
		forward := &net.Dialer{Timeout: c.cfg.DialTimeout}
		dialer, err := xproxy.FromURL(c.proxyURL, forward)
		if err != nil {
			return nil, err
		}
		return dialProxyContext(ctx, dialer, authority)
	case "http", "https":
		return c.dialHTTPProxy(ctx, authority)
	default:
		return nil, fmt.Errorf("wire: unsupported proxy scheme %q", c.proxyURL.Scheme)
	}
}

func (c *Client) dialHTTPProxy(ctx context.Context, authority string) (net.Conn, error) {
	proxyAuthority, err := urlAuthority(c.proxyURL, strings.EqualFold(c.proxyURL.Scheme, "https"))
	if err != nil {
		return nil, err
	}

	dialer := &net.Dialer{Timeout: c.cfg.DialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", proxyAuthority)
	if err != nil {
		return nil, err
	}

	stop := watchConn(ctx, conn)
	defer stop()

	if strings.EqualFold(c.proxyURL.Scheme, "https") {
		tlsConn := tls.Client(conn, &tls.Config{
			ServerName:         c.proxyURL.Hostname(),
			RootCAs:            c.cfg.RootCAs,
			InsecureSkipVerify: c.cfg.InsecureSkipVerify,
		})
		if err := handshakeWithTimeout(ctx, tlsConn, c.cfg.TLSHandshakeTimeout, tlsConn.HandshakeContext); err != nil {
			_ = conn.Close()
			return nil, err
		}
		conn = tlsConn
	}

	var request strings.Builder
	request.WriteString("CONNECT ")
	request.WriteString(authority)
	request.WriteString(" HTTP/1.1\r\nHost: ")
	request.WriteString(authority)
	request.WriteString("\r\n")

	if c.proxyURL.User != nil {
		user := c.proxyURL.User.Username()
		password, _ := c.proxyURL.User.Password()
		token := base64.StdEncoding.EncodeToString([]byte(user + ":" + password))
		request.WriteString("Proxy-Authorization: Basic ")
		request.WriteString(token)
		request.WriteString("\r\n")
	}
	request.WriteString("\r\n")

	if err := writeString(conn, request.String()); err != nil {
		return nil, fmt.Errorf("wire: write CONNECT: %w", err)
	}

	reader := bufio.NewReader(conn)
	response, err := http.ReadResponse(reader, &http.Request{
		Method: "CONNECT",
	})
	if err != nil {
		return nil, fmt.Errorf("wire: read CONNECT response: %w", err)
	}
	if response.Body != nil {
		_ = response.Body.Close()
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, fmt.Errorf("wire: proxy CONNECT returned %s", response.Status)
	}

	return &bufferedConn{
		Conn: conn,
		r:    reader,
	}, nil
}

type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *bufferedConn) Read(p []byte) (int, error) {
	return c.r.Read(p)
}

func dialProxyContext(ctx context.Context, dialer xproxy.Dialer, authority string) (net.Conn, error) {
	if contextDialer, ok := dialer.(xproxy.ContextDialer); ok {
		return contextDialer.DialContext(ctx, "tcp", authority)
	}

	type result struct {
		conn net.Conn
		err  error
	}
	results := make(chan result, 1)
	go func() {
		conn, err := dialer.Dial("tcp", authority)
		if ctx.Err() != nil && conn != nil {
			_ = conn.Close()
			conn = nil
		}
		results <- result{conn: conn, err: err}
	}()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-results:
		if err := ctx.Err(); err != nil {
			if result.conn != nil {
				_ = result.conn.Close()
			}
			return nil, err
		}
		return result.conn, result.err
	}
}

func (c *Client) dialTLS(ctx context.Context, raw net.Conn, serverName string) (net.Conn, bool, error) {
	if len(c.cfg.ClientHello) == 0 {
		tlsConn := tls.Client(raw, &tls.Config{
			ServerName:         serverName,
			RootCAs:            c.cfg.RootCAs,
			InsecureSkipVerify: c.cfg.InsecureSkipVerify,
			NextProtos:         append([]string(nil), c.cfg.ALPN...),
			ClientSessionCache: c.tlsSessions,
		})
		err := handshakeWithTimeout(ctx, tlsConn, c.cfg.TLSHandshakeTimeout, tlsConn.HandshakeContext)
		if err != nil {
			return raw, false, err
		}
		state := tlsConn.ConnectionState()
		if state.NegotiatedProtocol != "" && state.NegotiatedProtocol != "http/1.1" {
			return tlsConn, false, fmt.Errorf(
				"wire: negotiated ALPN %q; only http/1.1 is supported",
				state.NegotiatedProtocol,
			)
		}
		return tlsConn, state.DidResume, nil
	}

	record, err := clientHelloRecord(c.cfg.ClientHello)
	if err != nil {
		return raw, false, err
	}
	fingerprinter := &utls.Fingerprinter{
		AllowBluntMimicry: true,
		RealPSKResumption: true,
	}
	spec, err := fingerprinter.FingerprintClientHello(record)
	if err != nil {
		return raw, false, fmt.Errorf("wire: fingerprint ClientHello: %w", err)
	}

	hasSNI := false
	hasALPN := false
	hasPSK := false
	for _, extension := range spec.Extensions {
		switch extension := extension.(type) {
		case *utls.SNIExtension:
			hasSNI = true
			extension.ServerName = serverName
		case *utls.ALPNExtension:
			hasALPN = true
			if len(c.cfg.ALPN) != 0 {
				extension.AlpnProtocols = append([]string(nil), c.cfg.ALPN...)
			}
		case *utls.UtlsPreSharedKeyExtension, *utls.FakePreSharedKeyExtension:
			hasPSK = true
		}
	}
	if !hasSNI {
		spec.Extensions = append(spec.Extensions, &utls.SNIExtension{
			ServerName: serverName,
		})
	}
	if len(c.cfg.ALPN) != 0 && !hasALPN {
		spec.Extensions = append(spec.Extensions, &utls.ALPNExtension{
			AlpnProtocols: append([]string(nil), c.cfg.ALPN...),
		})
	}
	if !hasPSK {
		spec.Extensions = append(spec.Extensions, &utls.UtlsPreSharedKeyExtension{
			OmitEmptyPsk: true,
		})
	}

	tlsConn := utls.UClient(raw, &utls.Config{
		ServerName:                         serverName,
		RootCAs:                            c.cfg.RootCAs,
		InsecureSkipVerify:                 c.cfg.InsecureSkipVerify,
		NextProtos:                         append([]string(nil), c.cfg.ALPN...),
		ClientSessionCache:                 c.utlsSessions,
		OmitEmptyPsk:                       true,
		PreferSkipResumptionOnNilExtension: true,
	}, utls.HelloCustom)

	if err := tlsConn.ApplyPreset(spec); err != nil {
		return raw, false, fmt.Errorf("wire: apply ClientHello preset: %w", err)
	}
	tlsConn.SetSNI(serverName)

	err = handshakeWithTimeout(ctx, tlsConn, c.cfg.TLSHandshakeTimeout, tlsConn.HandshakeContext)
	if err != nil {
		return raw, false, err
	}
	state := tlsConn.ConnectionState()
	if state.NegotiatedProtocol != "" && state.NegotiatedProtocol != "http/1.1" {
		return tlsConn, false, fmt.Errorf(
			"wire: negotiated ALPN %q; only http/1.1 is supported",
			state.NegotiatedProtocol,
		)
	}
	return tlsConn, state.DidResume, nil
}

func handshakeWithTimeout(
	ctx context.Context,
	conn net.Conn,
	timeout time.Duration,
	handshake func(context.Context) error,
) error {
	if timeout > 0 {
		_ = conn.SetDeadline(time.Now().Add(timeout))
		defer conn.SetDeadline(time.Time{})
	}

	stop := watchConn(ctx, conn)
	err := handshake(ctx)
	stop()

	if ctxErr := ctx.Err(); ctxErr != nil {
		_ = conn.Close()
		return ctxErr
	}
	return err
}

func watchConn(ctx context.Context, conn net.Conn) func() {
	done := make(chan struct{})
	var once sync.Once
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	return func() {
		once.Do(func() {
			close(done)
		})
	}
}

func writeRequest(conn net.Conn, req *egress.Request) error {
	if err := writeString(conn, req.Method); err != nil {
		return err
	}
	if err := writeString(conn, " "); err != nil {
		return err
	}
	if err := writeString(conn, req.Target); err != nil {
		return err
	}
	if err := writeString(conn, " HTTP/1.1\r\n"); err != nil {
		return err
	}

	for _, header := range req.Headers {
		if err := writeString(conn, header.Name); err != nil {
			return err
		}
		if err := writeString(conn, ": "); err != nil {
			return err
		}
		if err := writeString(conn, header.Value); err != nil {
			return err
		}
		if err := writeString(conn, "\r\n"); err != nil {
			return err
		}
	}
	if err := writeString(conn, "\r\n"); err != nil {
		return err
	}
	return writeBytes(conn, req.Body)
}

func writeString(conn net.Conn, value string) error {
	for len(value) > 0 {
		n, err := conn.Write([]byte(value))
		if n > 0 {
			value = value[n:]
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return errNoProgress
		}
	}
	return nil
}

func writeBytes(conn net.Conn, value []byte) error {
	for len(value) > 0 {
		n, err := conn.Write(value)
		if n > 0 {
			value = value[n:]
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return errNoProgress
		}
	}
	return nil
}

func requestWantsClose(headers []egress.Header) bool {
	for _, header := range headers {
		if !strings.EqualFold(header.Name, "Connection") {
			continue
		}
		for _, token := range strings.Split(header.Value, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "close") {
				return true
			}
		}
	}
	return false
}

func responseReader(resp *http.Response) (io.Reader, []func() error, bool, error) {
	values := resp.Header.Values("Content-Encoding")
	if len(values) == 0 {
		return resp.Body, nil, false, nil
	}

	raw := strings.Join(values, ",")
	encodings := strings.Split(raw, ",")
	reader := io.Reader(resp.Body)
	closers := make([]func() error, 0, len(encodings))
	decoded := false

	for i := len(encodings) - 1; i >= 0; i-- {
		encoding := strings.ToLower(strings.TrimSpace(encodings[i]))
		if encoding == "" || encoding == "identity" {
			continue
		}
		decoded = true

		switch encoding {
		case "gzip":
			decoder, err := gzip.NewReader(reader)
			if err != nil {
				return nil, nil, false, fmt.Errorf("wire: create gzip decoder: %w", err)
			}
			reader = decoder
			closers = append(closers, decoder.Close)
		case "deflate":
			decoder, err := zlib.NewReader(reader)
			if err != nil {
				return nil, nil, false, fmt.Errorf("wire: create deflate decoder: %w", err)
			}
			reader = decoder
			closers = append(closers, decoder.Close)
		case "br":
			reader = brotli.NewReader(reader)
		case "zstd":
			decoder, err := zstd.NewReader(reader)
			if err != nil {
				return nil, nil, false, fmt.Errorf("wire: create zstd decoder: %w", err)
			}
			reader = decoder
			closers = append(closers, func() error {
				decoder.Close()
				return nil
			})
		default:
			return nil, nil, false, fmt.Errorf("wire: unsupported Content-Encoding %q", encoding)
		}
	}

	return reader, closers, decoded, nil
}

type bodyState struct {
	client   *Client
	conn     *pooledConn
	reusable bool
	ctx      context.Context

	stopCh   chan struct{}
	stopOnce sync.Once

	mu       sync.Mutex
	done     bool
	aborted  bool
	ctxError error
}

func (s *bodyState) startWatcher() {
	go func() {
		select {
		case <-s.ctx.Done():
			s.abort(s.ctx.Err())
		case <-s.stopCh:
		}
	}()
}

func (s *bodyState) stopWatcher() {
	s.stopOnce.Do(func() {
		close(s.stopCh)
	})
}

func (s *bodyState) abort(err error) {
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return
	}
	s.done = true
	s.aborted = true
	if err == nil {
		err = s.ctx.Err()
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		s.ctxError = err
	}
	s.mu.Unlock()

	s.stopWatcher()
	s.client.release(s.conn, false)
}

func (s *bodyState) release() {
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return
	}
	s.done = true
	reusable := s.reusable && !s.aborted
	s.mu.Unlock()

	s.stopWatcher()
	s.client.release(s.conn, reusable)
}

func (s *bodyState) contextError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ctxError
}

func (s *bodyState) isDone() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.done
}

type responseBody struct {
	state   *bodyState
	reader  io.Reader
	source  io.ReadCloser
	closers []func() error
	decoded bool

	mu        sync.Mutex
	closed    bool
	eof       bool
	closeOnce sync.Once
	closeErr  error
}

func (b *responseBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return 0, errBodyClosed
	}
	if b.eof {
		b.mu.Unlock()
		return 0, io.EOF
	}
	b.mu.Unlock()

	if err := b.state.contextError(); err != nil {
		return 0, err
	}
	if b.state.isDone() {
		return 0, errBodyClosed
	}

	if b.state.client.cfg.IdleReadTimeout > 0 {
		_ = b.state.conn.conn.SetReadDeadline(
			time.Now().Add(b.state.client.cfg.IdleReadTimeout),
		)
	}

	n, err := b.reader.Read(p)
	if err == io.EOF {
		if b.decoded {
			if b.state.client.cfg.IdleReadTimeout > 0 {
				_ = b.state.conn.conn.SetReadDeadline(
					time.Now().Add(b.state.client.cfg.IdleReadTimeout),
				)
			}
			if _, drainErr := io.Copy(io.Discard, b.source); drainErr != nil {
				b.state.abort(drainErr)
				if ctxErr := b.state.contextError(); ctxErr != nil {
					return n, ctxErr
				}
				return n, drainErr
			}
		}
		b.mu.Lock()
		b.eof = true
		b.mu.Unlock()
		return n, io.EOF
	}
	if err != nil {
		b.state.abort(err)
		if ctxErr := b.state.contextError(); ctxErr != nil {
			return n, ctxErr
		}
		return n, err
	}
	if ctxErr := b.state.contextError(); ctxErr != nil {
		return n, ctxErr
	}
	return n, nil
}

func (b *responseBody) Close() error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	eof := b.eof
	b.mu.Unlock()

	if !eof {
		// http.ReadResponse's body.Close drains unread framing. Close the socket
		// first, otherwise an early close can block forever on a stalled peer.
		b.state.abort(nil)
		_ = b.closeResources()
		return nil
	}
	closeErr := b.closeResources()
	if closeErr != nil {
		b.state.abort(closeErr)
		return closeErr
	}
	b.state.release()
	return nil
}

func (b *responseBody) closeResources() error {
	b.closeOnce.Do(func() {
		for i := len(b.closers) - 1; i >= 0; i-- {
			if err := b.closers[i](); err != nil && b.closeErr == nil {
				b.closeErr = err
			}
		}
		if err := b.source.Close(); err != nil && b.closeErr == nil {
			b.closeErr = err
		}
	})
	return b.closeErr
}

func clientHelloRecord(hello []byte) ([]byte, error) {
	if len(hello) < 4 {
		return nil, errors.New("wire: ClientHello is shorter than its handshake header")
	}
	if len(hello)-4 != int(hello[1])<<16|int(hello[2])<<8|int(hello[3]) {
		return nil, errors.New("wire: ClientHello handshake length mismatch")
	}
	if len(hello) > 0xffff {
		return nil, errors.New("wire: ClientHello exceeds one TLS record")
	}

	record := make([]byte, 5+len(hello))
	record[0] = 22
	record[1] = 3
	record[2] = 3
	binary.BigEndian.PutUint16(record[3:5], uint16(len(hello)))
	copy(record[5:], hello)
	return record, nil
}

func normalizeClientHello(input []byte) ([]byte, error) {
	if len(input) >= 5 && input[0] == 22 {
		recordLen := int(binary.BigEndian.Uint16(input[3:5]))
		if recordLen > len(input)-5 {
			return nil, errors.New("wire: truncated TLS handshake record")
		}
		input = input[5 : 5+recordLen]
	}
	return input, nil
}


func isGREASE(value uint16) bool {
	return value&0x0f0f == 0x0a0a && value>>8 == value&0xff
}

func requestAuthority(host, scheme string) (string, error) {
	defaultPort := "80"
	if scheme == "https" {
		defaultPort = "443"
	}

	if h, port, err := net.SplitHostPort(host); err == nil {
		if port == "" {
			port = defaultPort
		}
		return net.JoinHostPort(h, port), nil
	}

	trimmed := strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	if strings.Count(trimmed, ":") > 1 {
		return net.JoinHostPort(trimmed, defaultPort), nil
	}
	if trimmed == "" {
		return "", errors.New("wire: empty request host")
	}
	return net.JoinHostPort(trimmed, defaultPort), nil
}

func requestSNI(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
}

func urlAuthority(value *url.URL, tlsProxy bool) (string, error) {
	host := value.Hostname()
	if host == "" {
		return "", errors.New("wire: proxy URL has no hostname")
	}
	port := value.Port()
	if port == "" {
		if tlsProxy {
			port = "443"
		} else {
			port = "80"
		}
	}
	return net.JoinHostPort(host, port), nil
}
