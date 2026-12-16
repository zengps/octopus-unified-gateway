// Package registry owns the immutable transport generations behind persona and
// strict-isolation channels. A generation is keyed by (channel, key) and rebuilt
// when its transport-relevant configuration changes; requests already holding a
// generation keep it until they release, and a retired generation closes only
// after its last holder is done.
package registry

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"sync"

	"github.com/bestruirui/octopus/internal/egress"
)

// Config is the resolved snapshot a transport is built from. Display names are
// excluded from the generation digest so renaming a channel or key does not
// discard pools, TLS sessions or in-flight state.
type Config struct {
	ChannelID   int    `json:"-"`
	ChannelName string `json:"-"`
	KeyID       int    `json:"-"`
	KeyName     string `json:"-"`

	AccountID      int             `json:"account_id"`
	Persona        string          `json:"persona"`
	Namespace      string          `json:"namespace"`
	ProxyURL       string          `json:"proxy_url"`
	ProfileID      string          `json:"profile_id"`
	CapturePath    string          `json:"capture_path"`
	ClientHelloHex string          `json:"client_hello_hex"`
	ALPN           []string        `json:"alpn"`
	Overrides      json.RawMessage `json:"overrides"`
	Gate           string          `json:"gate"`
	Auth           string          `json:"auth"`
	Instructions   string          `json:"instructions"`
	PinnedBeta     string          `json:"pinned_beta"`
	PinnedVersion  string          `json:"pinned_version"`
}

// Factory builds the transport for one generation.
type Factory func(Config) (egress.Transport, error)

type generation struct {
	id         uint64
	config     Config
	digest     [32]byte
	transport  egress.Transport
	references int
	retired    bool
}

type slot struct{ channel, key int }

// Registry hands out pinned transport generations.
type Registry struct {
	mu      sync.Mutex
	factory Factory
	next    uint64
	closed  bool
	current map[slot]*generation
	live    map[uint64]*generation
}

// New returns a registry that builds transports with factory.
func New(factory Factory) *Registry {
	return &Registry{factory: factory, current: make(map[slot]*generation), live: make(map[uint64]*generation)}
}

// Acquire pins the current generation for config's (channel, key) slot,
// building a new one when the transport-relevant configuration changed. The
// returned release must be called exactly when the caller stops using the
// client; extra calls are ignored.
func (r *Registry) Acquire(config Config) (*http.Client, func(), error) {
	encoded, err := json.Marshal(config)
	if err != nil {
		return nil, nil, fmt.Errorf("egress config: %w", err)
	}
	digest := sha256.Sum256(encoded)
	key := slot{config.ChannelID, config.KeyID}

	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, nil, egress.ErrClosed
	}
	g := r.current[key]
	if g == nil || g.digest != digest {
		transport, err := r.factory(config)
		if err != nil {
			return nil, nil, err
		}
		if g != nil {
			delete(r.current, key)
			r.retireLocked(g)
		}
		r.next++
		g = &generation{id: r.next, config: config, digest: digest, transport: transport}
		r.current[key] = g
		r.live[g.id] = g
	} else {
		g.config.ChannelName, g.config.KeyName = config.ChannelName, config.KeyName
	}
	g.references++

	var once sync.Once
	release := func() {
		once.Do(func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			g.references--
			if g.retired && g.references == 0 {
				g.transport.Close()
				delete(r.live, g.id)
			}
		})
	}
	// Redirects would move the credential to another authority and bypass the
	// profile's fixed target, so the 3xx response is returned as is.
	client := &http.Client{
		Transport:     g.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return client, release, nil
}

func (r *Registry) retireLocked(g *generation) {
	g.retired = true
	if g.references == 0 {
		g.transport.Close()
		delete(r.live, g.id)
	}
}

// Retain retires the generations whose (channel, key) slot is no longer active.
// Requests already holding such a generation run to completion first.
func (r *Registry) Retain(active func(channelID, keyID int) bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, g := range r.current {
		if !active(key.channel, key.key) {
			delete(r.current, key)
			r.retireLocked(g)
		}
	}
}

// Close retires every generation and refuses later acquisitions.
func (r *Registry) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	r.closed = true
	for key, g := range r.current {
		delete(r.current, key)
		r.retireLocked(g)
	}
}

// Entry is one live generation on the admin status page.
type Entry struct {
	Generation  uint64        `json:"generation"`
	ChannelID   int           `json:"channel_id"`
	ChannelName string        `json:"channel_name"`
	KeyName     string        `json:"key_name"`
	Retired     bool          `json:"retired"`
	Status      egress.Status `json:"status"`
}

// Status lists live generations, oldest first, including retired ones that
// still serve in-flight requests.
func (r *Registry) Status() []Entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Entry, 0, len(r.live))
	for _, g := range r.live {
		out = append(out, Entry{
			Generation:  g.id,
			ChannelID:   g.config.ChannelID,
			ChannelName: g.config.ChannelName,
			KeyName:     g.config.KeyName,
			Retired:     g.retired,
			Status:      g.transport.Status(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Generation < out[j].Generation })
	return out
}

var (
	currentMu sync.RWMutex
	current   *Registry
)

// SetCurrent installs the process-wide registry, closing a replaced one.
func SetCurrent(r *Registry) {
	currentMu.Lock()
	old := current
	current = r
	currentMu.Unlock()
	if old != nil && old != r {
		old.Close()
	}
}

// Current returns the process-wide registry, or nil before startup.
func Current() *Registry {
	currentMu.RLock()
	defer currentMu.RUnlock()
	return current
}
