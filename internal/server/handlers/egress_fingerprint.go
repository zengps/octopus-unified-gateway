package handlers

// This file builds the identity and TLS columns of the egress page. Everything
// here reads the configuration and the startup measurements; nothing probes,
// dials a station or derives a new identity. A missing seed or state file is
// an empty cell, never a reason to create one.

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bestruirui/octopus/internal/egress/claude"
	"github.com/bestruirui/octopus/internal/egress/codex"
	"github.com/bestruirui/octopus/internal/egress/plainstats"
	"github.com/bestruirui/octopus/internal/egress/profiles"
	"github.com/bestruirui/octopus/internal/egress/registry"
	"github.com/bestruirui/octopus/internal/egress/wire"
	"github.com/bestruirui/octopus/internal/model"
)

// TLS stack labels. These are product names, not translations: the page shows
// the same string an operator would see in a packet capture tool.
const (
	egressStackUTLS     = "uTLS (captured ClientHello)"
	egressStackGo       = "Go crypto/tls"
	egressStackSChannel = "Windows SChannel (codex_xport)"
)

// egressSource says where a TLS fingerprint came from: a catalog ClientHello,
// a loopback measurement, or the profile's declared stack with no measured
// fingerprint.
const (
	egressSourceCapture  = "capture"
	egressSourceMeasured = "measured"
	egressSourceTemplate = "template"
)

// egressAccountIdentity is the identity the transports derive for one account.
// The page shows its prefix; the full value stays in the tooltip.
type egressAccountIdentity struct {
	ClaudeDeviceID      string `json:"claude_device_id"`
	CodexInstallationID string `json:"codex_installation_id"`
}

// egressAccountPool sums the connection pools of the account's live
// generations. Dials, reused and resumed are this run's transport counters;
// idle and active are the pools as they stand now.
type egressAccountPool struct {
	Idle    int   `json:"idle"`
	Active  int   `json:"active"`
	Dials   int64 `json:"dials"`
	Reused  int64 `json:"reused"`
	Resumed int64 `json:"resumed"`
}

// egressTLSProfile is one TLS shape an account's channels send.
type egressTLSProfile struct {
	ProfileID string   `json:"profile_id"`
	Family    string   `json:"family"`
	Stack     string   `json:"stack"`
	Source    string   `json:"source"` // capture | measured | template
	JA3       string   `json:"ja3"`
	JA3String string   `json:"ja3_string"`
	JA4       string   `json:"ja4"`
	ALPN      []string `json:"alpn"`
	// UserAgent is the User-Agent the persona template sends; the plain Go stack has none.
	UserAgent string `json:"user_agent,omitempty"`
	Error     string `json:"error,omitempty"`
}

// egressPlainView is one non-persona channel on the plain section. The JA3 and
// ALPN come from the startup self-capture of the Go default ClientHello; New,
// Reused, Resumed and Protocols come from the plainstats hooks for this run.
type egressPlainView struct {
	ChannelID int      `json:"channel_id"`
	Name      string   `json:"name"`
	Exit      string   `json:"exit"` // redacted; "direct" when no proxy is configured
	TLS       bool     `json:"tls"`  // the channel's base URL uses https
	Stack     string   `json:"stack"`
	JA3       string   `json:"ja3"`
	JA3String string   `json:"ja3_string"`
	JA4       string   `json:"ja4"`
	ALPN      []string `json:"alpn"`
	New       int64    `json:"new"`
	Reused    int64    `json:"reused"`
	Resumed   int64    `json:"resumed"`
	Protocols []string `json:"protocols"`
}

// egressIdentitySource reads the identity anchors once per status response.
// The Claude seed is loaded read-only and the Codex state is opened read-only:
// the transports own the writing instances, and a second writer could lose a
// freshly minted installation id.
type egressIdentitySource struct {
	seed  *claude.Seed
	codex *codex.State
}

func newEgressIdentitySource(stateDir string) *egressIdentitySource {
	source := &egressIdentitySource{}
	if stateDir == "" {
		return source
	}
	if seed, err := claude.ReadSeed(filepath.Join(stateDir, "claude-seed.bin")); err == nil {
		source.seed = seed
	}
	if state, err := codex.OpenState(stateDir); err == nil {
		source.codex = state
	}
	return source
}

func (s *egressIdentitySource) account(account model.Account) egressAccountIdentity {
	var identity egressAccountIdentity
	if s == nil {
		return identity
	}
	if s.seed != nil && account.ClaudeNamespace != "" {
		identity.ClaudeDeviceID = claude.ProfileDigestHex(s.seed, account.ClaudeNamespace, "device", "")
	}
	if s.codex != nil && account.CodexNamespace != "" {
		identity.CodexInstallationID = s.codex.InstallationID(account.CodexNamespace)
	}
	return identity
}

// egressChannelTLS resolves the TLS shape one channel sends. Only channels
// that actually leave through an account-bound transport have one: a persona
// sends its captured hello, a strict plain channel sends the Go default, and
// a standard plain channel is not account-bound traffic at all.
func egressChannelTLS(channel model.Channel, helper plainstats.Capture) (egressTLSProfile, bool) {
	persona, isolation := normalizedPersonaIsolation(channel)
	if persona == model.PersonaNone {
		if isolation != model.IsolationStrict {
			return egressTLSProfile{}, false
		}
		if capture := plainstats.GoCapture(); capture.Err == "" && capture.JA3 != "" {
			alpn := capture.ALPN
			if alpn == nil {
				alpn = []string{}
			}
			return egressTLSProfile{
				Stack: egressStackGo, Source: egressSourceMeasured,
				JA3: capture.JA3, JA3String: capture.JA3String, JA4: capture.JA4, ALPN: alpn,
			}, true
		}
		return egressTLSProfile{Stack: egressStackGo, Source: egressSourceTemplate, ALPN: []string{}}, true
	}

	entry, err := egressPersonaProfile(persona, channel.PersonaProfile)
	if err != nil {
		return egressTLSProfile{Family: persona, ProfileID: channel.PersonaProfile, Error: err.Error(), ALPN: []string{}}, true
	}
	profile := egressTLSProfile{ProfileID: entry.ID, Family: entry.Family, ALPN: entry.ALPN, UserAgent: egressProfileUserAgent(entry)}
	switch entry.Family {
	case profiles.FamilyClaudeCode:
		// The transport sends this captured hello through uTLS blunt mimicry,
		// so the fingerprint is computed from the catalog's own hex.
		fingerprinted, err := wire.FingerprintHex(entry.ClientHelloHex)
		if err != nil {
			profile.Stack, profile.Error = egressStackUTLS, err.Error()
			return profile, true
		}
		profile.Stack, profile.Source = egressStackUTLS, egressSourceCapture
		profile.JA3, profile.JA3String, profile.JA4 = fingerprinted.JA3, fingerprinted.JA3String, fingerprinted.JA4
		if len(entry.ALPN) > 0 {
			// The transport rewrites the extension to the catalog's ALPN when one
			// is configured, so the row shows what it will offer.
			profile.ALPN = entry.ALPN
		} else {
			profile.ALPN = fingerprinted.ALPN
		}
	case profiles.FamilyCodexCLI:
		// SChannel builds the hello inside the helper. Its loopback capture is
		// best effort; without one the profile template is what the page can
		// honestly claim.
		profile.Stack = egressStackSChannel
		if helper.Done && helper.Err == "" && helper.JA3 != "" {
			profile.Source = egressSourceMeasured
			profile.JA3, profile.JA3String, profile.JA4, profile.ALPN = helper.JA3, helper.JA3String, helper.JA4, helper.ALPN
		} else {
			profile.Source = egressSourceTemplate
			profile.ALPN = nil // the helper sends no ALPN extension
		}
	default:
		profile.Error = "profile family " + entry.Family + " is not a TLS persona"
	}
	// 列表字段恒为数组: 前端按数组读, null 会让整页渲染失败。
	if profile.ALPN == nil {
		profile.ALPN = []string{}
	}
	return profile, true
}

// egressPersonaProfile mirrors the relay's resolution rule: an empty profile
// takes the family default, an explicit one must belong to that family.
func egressPersonaProfile(family, id string) (profiles.Entry, error) {
	catalog := profiles.Current()
	if catalog == nil {
		return profiles.Entry{}, errors.New("egress profile catalog is not loaded")
	}
	if id == "" {
		entry, ok := catalog.Default(family)
		if !ok {
			return entry, fmt.Errorf("no default %s profile is registered", family)
		}
		return entry, nil
	}
	entry, ok := catalog.Get(id)
	if !ok || entry.Family != family {
		return entry, fmt.Errorf("profile %q is not a registered %s profile", id, family)
	}
	return entry, nil
}

// egressPlainViews lists the enabled non-persona channels with their exit,
// measured stack and this run's connection counts.
func egressPlainViews(channels []model.Channel, accounts []model.Account, globalProxy string) []egressPlainView {
	byAccount := make(map[int]model.Account, len(accounts))
	for _, account := range accounts {
		byAccount[account.ID] = account
	}
	stats := make(map[int]plainstats.ChannelTLS)
	for _, entry := range plainstats.Snapshot() {
		stats[entry.ChannelID] = entry
	}
	goCapture := plainstats.GoCapture()

	out := make([]egressPlainView, 0, len(channels))
	for _, channel := range channels {
		persona, _ := normalizedPersonaIsolation(channel)
		if !channel.Enabled || persona != model.PersonaNone {
			continue
		}
		view := egressPlainView{
			ChannelID: channel.ID, Name: channel.Name,
			Exit:  egressPlainExit(channel, byAccount, globalProxy),
			TLS:   strings.HasPrefix(strings.ToLower(strings.TrimSpace(channel.BaseURL)), "https://"),
			Stack: egressStackGo,
			ALPN:  goCapture.ALPN,
		}
		if goCapture.Err == "" {
			view.JA3, view.JA3String, view.JA4 = goCapture.JA3, goCapture.JA3String, goCapture.JA4
		}
		if entry, ok := stats[channel.ID]; ok {
			view.New, view.Reused, view.Resumed, view.Protocols = entry.New, entry.Reused, entry.Resumed, entry.Protocols
		}
		if view.ALPN == nil {
			view.ALPN = []string{}
		}
		if view.Protocols == nil {
			view.Protocols = []string{}
		}
		out = append(out, view)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ChannelID < out[j].ChannelID })
	return out
}

// egressPlainExit resolves the exit a plain channel uses, by the same rules the
// relay obeys: strict channels use only the bound accounts' proxies, others
// use the channel proxy, the global proxy, or direct.
func egressPlainExit(channel model.Channel, accounts map[int]model.Account, globalProxy string) string {
	if channel.Isolation == model.IsolationStrict {
		seen := make(map[string]bool)
		var exits []string
		for _, key := range channel.Keys {
			account, ok := accounts[key.AccountID]
			if !ok || account.ProxyURL == "" {
				continue
			}
			display := registry.RedactProxy(account.ProxyURL)
			if !seen[display] {
				seen[display] = true
				exits = append(exits, display)
			}
		}
		sort.Strings(exits)
		return strings.Join(exits, ", ")
	}
	if !channel.Proxy {
		return "direct"
	}
	if channel.ChannelProxy != "" {
		return registry.RedactProxy(channel.ChannelProxy)
	}
	if globalProxy == "" {
		return ""
	}
	return registry.RedactProxy(globalProxy)
}

// egressMergeTLS keeps one entry per distinct TLS shape; an account bound to
// several channels of the same profile should read it once.
func egressMergeTLS(into []egressTLSProfile, add egressTLSProfile) []egressTLSProfile {
	for _, existing := range into {
		if existing.ProfileID == add.ProfileID && existing.Family == add.Family && existing.Stack == add.Stack {
			return into
		}
	}
	return append(into, add)
}
