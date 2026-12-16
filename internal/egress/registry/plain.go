package registry

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/egress"
	"github.com/bestruirui/octopus/internal/rhttp"
)

// RedactProxy renders a proxy URL without credentials and without a query or
// fragment. The credentials become a literal "***": URL.String would escape
// the asterisks, which reads like a corrupted address on the page.
func RedactProxy(raw string) string {
	if raw == "" {
		return "direct"
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "invalid proxy"
	}
	hadCredentials := parsed.User != nil
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.Fragment = ""
	display := parsed.String()
	if hadCredentials {
		if index := strings.Index(display, "://"); index >= 0 {
			display = display[:index+3] + "***@" + display[index+3:]
		}
	}
	return display
}

// plain is used only for strict channels without a persona. Its client is
// account-owned; neither environment nor global/channel proxies participate.
type plain struct {
	mu      sync.Mutex
	client  *http.Client
	account int
	proxy   string
	active  int
	closed  bool
	events  *egress.Ring
}

func newPlain(config Config) (egress.Transport, error) {
	if config.AccountID == 0 || config.ProxyURL == "" {
		return nil, fmt.Errorf("strict egress requires an account with a non-empty proxy")
	}
	client, err := rhttp.New(config.ProxyURL)
	if err != nil {
		return nil, fmt.Errorf("account %d: invalid proxy configuration", config.AccountID)
	}
	return &plain{client: client, account: config.AccountID, proxy: RedactProxy(config.ProxyURL), events: egress.NewRing(100)}, nil
}

func (p *plain) RoundTrip(req *http.Request) (*http.Response, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, egress.ErrClosed
	}
	p.active++
	p.mu.Unlock()
	started := time.Now()
	var once sync.Once
	done := func(status int, err error) {
		once.Do(func() {
			outcome := "ok"
			message := ""
			if err != nil && err != io.EOF {
				outcome = "transport_error"
				// net errors can embed a proxy URL; don't retain it in event logs.
				message = "upstream transport failed"
				if req.Context().Err() != nil {
					outcome = "canceled"
					message = req.Context().Err().Error()
				}
			} else if status >= 400 {
				outcome = "upstream_error"
			}
			p.events.Add(egress.Event{At: time.Now(), Status: status, Outcome: outcome, DurationMS: time.Since(started).Milliseconds(), Error: message})
			p.mu.Lock()
			p.active--
			closeIdle := p.closed && p.active == 0
			p.mu.Unlock()
			if closeIdle {
				p.client.CloseIdleConnections()
			}
		})
	}
	response, err := p.client.Transport.RoundTrip(req)
	if err != nil {
		done(0, err)
		return nil, err
	}
	if response.Body == nil {
		done(response.StatusCode, nil)
		return response, nil
	}
	response.Body = &observedBody{ReadCloser: response.Body, done: func(err error) { done(response.StatusCode, err) }}
	return response, nil
}

type observedBody struct {
	io.ReadCloser
	once sync.Once
	done func(error)
}

func (b *observedBody) Read(dst []byte) (int, error) {
	n, err := b.ReadCloser.Read(dst)
	if err != nil {
		b.once.Do(func() { b.done(err) })
	}
	return n, err
}
func (b *observedBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(func() { b.done(err) })
	return err
}
func (p *plain) CloseIdleConnections() { p.client.CloseIdleConnections() }
func (p *plain) Close() {
	p.mu.Lock()
	p.closed = true
	p.mu.Unlock()
	// net/http closes idle sockets without interrupting active requests; a
	// request finishing after this call will run done and close its idle socket.
	p.client.CloseIdleConnections()
}
func (p *plain) Status() egress.Status {
	p.mu.Lock()
	defer p.mu.Unlock()
	return egress.Status{Kind: egress.KindPlain, AccountID: p.account, Proxy: p.proxy, InFlight: p.active, Closed: p.closed, Recent: p.events.Snapshot()}
}
