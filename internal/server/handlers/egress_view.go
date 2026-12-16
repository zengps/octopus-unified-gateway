package handlers

// The admin egress page used to be a separate bridge process with its own
// account, request-log and health tabs. Those tabs read state the gateway now
// owns, so the page is built from one snapshot instead: the account section
// (identity and exit), the merged request log, and health checks derived from
// the same configuration the relay obeys. Everything in this file that decides
// a check is pure: it takes its inputs as arguments, never reads the clock and
// never performs I/O, so the rules can be tested without a database or a
// transport.

import (
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/egress/plainstats"
	"github.com/bestruirui/octopus/internal/egress/profiles"
	"github.com/bestruirui/octopus/internal/egress/registry"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"golang.org/x/net/publicsuffix"
)

// Account exit states. "no_proxy" is configuration, the other four describe the
// cached manual measurement.
const (
	egressExitNoProxy    = "no_proxy"
	egressExitUnmeasured = "unmeasured"
	egressExitError      = "error"
	egressExitExpired    = "expired"
	egressExitOK         = "ok"
)

// Health check levels, ranked bad above warn above ok by egressLevelRank.
const (
	egressCheckBad  = "bad"
	egressCheckWarn = "warn"
	egressCheckOK   = "ok"
)

// egressExitTTL is how long one manual exit check stays current. An older
// observation still shows the IP it saw, but the account reports "expired" so a
// stale address cannot pass for the account's present exit.
const egressExitTTL = 10 * time.Minute

// egressExitObservation is one manual check-exit result together with the
// redacted proxy it was measured on. A probe result belongs to one exit: if the
// account's proxy changes, the old IP says nothing about the new one.
type egressExitObservation struct {
	Proxy      string    `json:"proxy"`
	IP         string    `json:"ip"`
	MeasuredAt time.Time `json:"measured_at"`
	DurationMS int64     `json:"duration_ms"`
	Error      string    `json:"error,omitempty"`
}

// egressExitCache holds the observations for this process run. A restart drops
// them, and every account starts again as "unmeasured": nothing here is a
// promise about an exit nobody measured in this run.
var egressExitCache = struct {
	sync.Mutex
	byAccount map[int]egressExitObservation
}{byAccount: make(map[int]egressExitObservation)}

// recordEgressExit stores the outcome of a manual exit check, failed or not: a
// failure is also an observation and must not leave the previous IP looking
// current.
func recordEgressExit(accountID int, proxy, ip string, durationMS int64, probeErr error) {
	observation := egressExitObservation{Proxy: proxy, IP: ip, MeasuredAt: time.Now(), DurationMS: durationMS}
	if probeErr != nil {
		observation.IP = ""
		observation.Error = probeErr.Error()
	}
	egressExitCache.Lock()
	egressExitCache.byAccount[accountID] = observation
	egressExitCache.Unlock()
}

// snapshotEgressExits copies the cache so one status response reads each
// account's observation exactly once.
func snapshotEgressExits() map[int]egressExitObservation {
	egressExitCache.Lock()
	defer egressExitCache.Unlock()
	out := make(map[int]egressExitObservation, len(egressExitCache.byAccount))
	for id, observation := range egressExitCache.byAccount {
		out[id] = observation
	}
	return out
}

// egressAccountExitView is the exit column of one account row.
type egressAccountExitView struct {
	Status     string     `json:"status"` // no_proxy | unmeasured | error | expired | ok
	IP         string     `json:"ip"`
	MeasuredAt *time.Time `json:"measured_at"`
	DurationMS int64      `json:"duration_ms"`
	Error      string     `json:"error"`
}

// egressBoundChannel is one key of one channel bound to an account. Enabled
// means the channel and its key are both enabled: that is when the binding
// actually carries traffic.
type egressBoundChannel struct {
	ChannelID   int    `json:"channel_id"`
	ChannelName string `json:"channel_name"`
	KeyName     string `json:"key_name"`
	Persona     string `json:"persona"`
	Isolation   string `json:"isolation"`
	Enabled     bool   `json:"enabled"`
	// UserAgent and UserAgentSource say which User-Agent upstream sees; see egressChannelAgent.
	UserAgent       string `json:"user_agent"`
	UserAgentSource string `json:"user_agent_source"`
}

// egressAccountView is one account row: its exit, the identity prefixes the
// transports derive, the TLS shapes its channels send, the connection pools of
// its live generations and its bound channels.
type egressAccountView struct {
	AccountID       int                   `json:"account_id"`
	Name            string                `json:"name"`
	Site            string                `json:"site"`
	// SiteKey 是站方主体: 按注册域归一(same rule the shared-exit check uses),
	// 一个站的一串子域(每号一个入口的站)因此仍归到同一组。
	SiteKey         string                `json:"site_key"`
	Proxy           string                `json:"proxy"` // redacted; empty when the account has no proxy
	ClaudeNamespace string                `json:"claude_namespace"`
	CodexNamespace  string                `json:"codex_namespace"`
	Identity        egressAccountIdentity `json:"identity"`
	TLS             []egressTLSProfile    `json:"tls"`
	Pool            egressAccountPool     `json:"pool"`
	Channels        []egressBoundChannel  `json:"channels"`
	Exit            egressAccountExitView `json:"exit"`
}

// egressCheck is one health-check line.
type egressCheck struct {
	Level string `json:"level"` // bad | warn | ok
	Scope string `json:"scope"`
	// Code names the rule; the panel translates it with Params. Text is the
	// English fallback for API callers and for codes the panel does not know.
	Code   string            `json:"code"`
	Params map[string]string `json:"params,omitempty"`
	Text   string            `json:"text"`
}

// egressProfileView is the slice of the profile catalog the checks need: which
// profile IDs exist, the family each belongs to, and which families have a
// default. Kept separate from profiles.Catalog so the rules stay pure.
type egressProfileView struct {
	IDs      map[string]string // profile ID -> family
	Defaults map[string]bool   // family -> a default profile is registered
}

// egressCurrentProfileView snapshots the process-wide profile catalog.
func egressCurrentProfileView() *egressProfileView {
	catalog := profiles.Current()
	if catalog == nil {
		return nil
	}
	view := &egressProfileView{IDs: make(map[string]string), Defaults: make(map[string]bool)}
	for _, entry := range catalog.List() {
		view.IDs[entry.ID] = entry.Family
	}
	for _, family := range []string{profiles.FamilyClaudeCode, profiles.FamilyCodexCLI} {
		if _, ok := catalog.Default(family); ok {
			view.Defaults[family] = true
		}
	}
	return view
}

// egressProxyDisplay shows an account's exit without credentials. An account
// without one shows an empty cell instead of the registry's "direct" label,
// which describes a transport, not missing configuration.
func egressProxyDisplay(raw string) string {
	if raw == "" {
		return ""
	}
	return registry.RedactProxy(raw)
}

// egressSiteKey reduces an account's site to its station: subdomains of one
// registrable domain (free.example.com, example.com) are one station. An empty site
// is unknown and never grouped.
func egressSiteKey(site string) string {
	host := strings.ToLower(strings.TrimSpace(site))
	if parsed, err := url.Parse(host); err == nil && parsed.Host != "" {
		host = parsed.Hostname()
	}
	host = strings.TrimSuffix(host, ".")
	if host == "" || net.ParseIP(host) != nil {
		return host
	}
	if domain, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return domain
	}
	return host
}

// egressProxyEndpoint reduces a raw proxy URL to the endpoint the station sees:
// scheme, host and port only. Credentials and paths do not change the egress IP,
// so two accounts differing only in credentials still share one endpoint.
func egressProxyEndpoint(raw string) string {
	if raw == "" {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return ""
	}
	return strings.ToLower(parsed.Scheme) + "://" + strings.ToLower(parsed.Host)
}

// normalizedPersonaIsolation fills the defaults op.ChannelList applies, so a
// legacy row without persona or isolation is judged like a saved one.
func normalizedPersonaIsolation(channel model.Channel) (string, string) {
	persona, isolation := channel.Persona, channel.Isolation
	if persona == "" {
		persona = model.PersonaNone
	}
	if isolation == "" {
		isolation = model.IsolationStandard
	}
	return persona, isolation
}

// egressExitStatus decides one account's exit state from the cached observation.
// Status polling only reads the cache: it never probes, so an unmeasured account
// stays unmeasured until an operator asks for a measurement.
func egressExitStatus(account model.Account, observations map[int]egressExitObservation, now time.Time) egressAccountExitView {
	if account.ProxyURL == "" {
		return egressAccountExitView{Status: egressExitNoProxy}
	}
	observation, ok := observations[account.ID]
	if !ok || observation.Proxy != registry.RedactProxy(account.ProxyURL) {
		return egressAccountExitView{Status: egressExitUnmeasured}
	}
	measuredAt := observation.MeasuredAt
	view := egressAccountExitView{
		IP:         observation.IP,
		MeasuredAt: &measuredAt,
		DurationMS: observation.DurationMS,
		Error:      observation.Error,
	}
	switch {
	case observation.Error != "":
		// A failed probe stays a failure: it is the last thing known about this
		// exit, and hiding it behind "expired" would lose the reason.
		view.Status = egressExitError
	case now.Sub(observation.MeasuredAt) > egressExitTTL:
		view.Status = egressExitExpired
	default:
		view.Status = egressExitOK
	}
	return view
}

// egressAccountViews assembles one row per account. Run counters are not here:
// they belong to the channel list, which owns request accounting. What remains
// is what an operator needs to judge whether an account is linkable — its
// exit, the identity it derives, the TLS shape it sends and how its connections
// are reused.
func egressAccountViews(accounts []model.Account, channels []model.Channel, generations []registry.Entry, observations map[int]egressExitObservation, identities *egressIdentitySource, now time.Time) []egressAccountView {
	out := make([]egressAccountView, 0, len(accounts))
	byID := make(map[int]int, len(accounts))
	for _, account := range accounts {
		byID[account.ID] = len(out)
		out = append(out, egressAccountView{
			AccountID: account.ID, Name: account.Name, Site: account.Site, SiteKey: egressSiteKey(account.Site),
			Proxy:           egressProxyDisplay(account.ProxyURL),
			ClaudeNamespace: account.ClaudeNamespace, CodexNamespace: account.CodexNamespace,
			Identity: identities.account(account),
			TLS:      []egressTLSProfile{}, Channels: []egressBoundChannel{},
			Exit: egressExitStatus(account, observations, now),
		})
	}

	// One descriptor per channel, shared by every account bound to it.
	helper := plainstats.HelperCapture()
	tlsByChannel := make(map[int]egressTLSProfile)
	for _, channel := range channels {
		persona, isolation := normalizedPersonaIsolation(channel)
		agent, agentSource := egressChannelAgent(channel)
		for _, key := range channel.Keys {
			index, ok := byID[key.AccountID]
			if !ok {
				continue
			}
			view := &out[index]
			view.Channels = append(view.Channels, egressBoundChannel{
				ChannelID: channel.ID, ChannelName: channel.Name, KeyName: key.Name,
				Persona: persona, Isolation: isolation, Enabled: channel.Enabled && key.Enabled,
				UserAgent: agent, UserAgentSource: agentSource,
			})
			profile, cached := tlsByChannel[channel.ID]
			if !cached {
				profile, ok = egressChannelTLS(channel, helper)
				if !ok {
					continue
				}
				tlsByChannel[channel.ID] = profile
			}
			view.TLS = egressMergeTLS(view.TLS, profile)
		}
	}

	for _, generation := range generations {
		index, ok := byID[generation.Status.AccountID]
		if !ok {
			continue
		}
		view := &out[index]
		view.Pool.Dials += generation.Status.Pool.Dials
		view.Pool.Reused += generation.Status.Pool.Reused
		view.Pool.Resumed += generation.Status.Pool.Resumed
		view.Pool.Idle += generation.Status.Pool.Idle
		view.Pool.Active += generation.Status.Pool.Active
	}

	for i := range out {
		view := &out[i]
		sort.Slice(view.Channels, func(i, j int) bool {
			if view.Channels[i].ChannelID != view.Channels[j].ChannelID {
				return view.Channels[i].ChannelID < view.Channels[j].ChannelID
			}
			return view.Channels[i].KeyName < view.Channels[j].KeyName
		})
		sort.Slice(view.TLS, func(i, j int) bool {
			if view.TLS[i].Family != view.TLS[j].Family {
				return view.TLS[i].Family < view.TLS[j].Family
			}
			if view.TLS[i].ProfileID != view.TLS[j].ProfileID {
				return view.TLS[i].ProfileID < view.TLS[j].ProfileID
			}
			return view.TLS[i].Stack < view.TLS[j].Stack
		})
	}
	return out
}

// egressChecksFor derives the health checks from one configuration snapshot.
// It is pure: no globals, no I/O, and the clock is an argument, so every rule is
// decided by the arguments alone and can be tested directly.
//
// Rules, in the order they are appended (the result is then grouped by level):
//  1. bad  egress not initialized: transport registry or profile catalog missing
//  2. warn two or more accounts behind one exit endpoint
//  3. bad  an enabled key of a channel that needs an account has none; the
//     persona/strict predicate is op.ChannelNeedsAccount, the same one the
//     save path enforces
//  4. bad  a strict channel binds an account without its own proxy
//  5. bad  a persona channel names an unregistered profile, one belonging to
//     another family, or no profile while its family has no default
//  6. warn an account carrying enabled channels has no current exit observation
//
// Disabled channels and disabled keys are ignored: they send nothing.
func egressChecksFor(accounts []model.Account, channels []model.Channel, catalog *egressProfileView, observations map[int]egressExitObservation, registryReady bool, now time.Time) []egressCheck {
	byID := make(map[int]model.Account, len(accounts))
	for _, account := range accounts {
		byID[account.ID] = account
	}
	checks := make([]egressCheck, 0, len(channels)+len(accounts)+1)
	if !registryReady {
		checks = append(checks, egressCheck{Level: egressCheckBad, Scope: "egress", Code: "registry_missing",
			Text: "Egress is not initialized: transport registry."})
	}
	if catalog == nil {
		checks = append(checks, egressCheck{Level: egressCheckBad, Scope: "egress", Code: "catalog_missing",
			Text: "Egress is not initialized: profile catalog."})
	}
	// A shared exit only matters between accounts of the same station that asked
	// for isolation: two different stations cannot compare each other's egress
	// IPs, and a standard channel never promised one exit per account.
	strictAccounts := make(map[int]bool, len(accounts))
	for _, channel := range channels {
		if !channel.Enabled {
			continue
		}
		if _, isolation := normalizedPersonaIsolation(channel); isolation != model.IsolationStrict {
			continue
		}
		for _, key := range channel.Keys {
			if key.Enabled && key.AccountID != 0 {
				strictAccounts[key.AccountID] = true
			}
		}
	}
	type siteExit struct{ site, endpoint string }
	groups := make(map[siteExit][]string, len(accounts))
	for _, account := range accounts {
		endpoint, site := egressProxyEndpoint(account.ProxyURL), egressSiteKey(account.Site)
		if endpoint == "" || site == "" || !strictAccounts[account.ID] {
			continue
		}
		groups[siteExit{site, endpoint}] = append(groups[siteExit{site, endpoint}], account.Name)
	}
	shared := make([]siteExit, 0, len(groups))
	for group, names := range groups {
		if len(names) < 2 {
			continue
		}
		sort.Strings(names)
		shared = append(shared, group)
	}
	sort.Slice(shared, func(i, j int) bool {
		if shared[i].site != shared[j].site {
			return shared[i].site < shared[j].site
		}
		return shared[i].endpoint < shared[j].endpoint
	})
	for _, group := range shared {
		checks = append(checks, egressCheck{
			Level:  egressCheckWarn,
			Scope:  strings.Join(groups[group], ", "),
			Code:   "shared_exit",
			Params: map[string]string{"endpoint": group.endpoint, "site": group.site},
			Text:   fmt.Sprintf("Strict accounts of %s share exit %s: the station can link them by egress IP.", group.site, group.endpoint),
		})
	}
	boundAccounts := make(map[int]struct{}, len(accounts))
	for _, channel := range channels {
		if !channel.Enabled {
			continue
		}
		persona, isolation := normalizedPersonaIsolation(channel)
		hasEnabledKey := false
		for _, key := range channel.Keys {
			if !key.Enabled {
				continue
			}
			hasEnabledKey = true
			if key.AccountID == 0 {
				if op.ChannelNeedsAccount(persona, isolation) {
					checks = append(checks, egressCheck{
						Level:  egressCheckBad,
						Scope:  channel.Name,
						Code:   "key_unbound",
						Params: map[string]string{"key": key.Name},
						Text:   fmt.Sprintf("Key %q has no account binding.", key.Name),
					})
				}
				continue
			}
			boundAccounts[key.AccountID] = struct{}{}
			account, ok := byID[key.AccountID]
			if !ok && op.ChannelNeedsAccount(persona, isolation) {
				checks = append(checks, egressCheck{
					Level: egressCheckBad, Scope: channel.Name, Code: "key_account_missing",
					Params: map[string]string{"key": key.Name, "account": fmt.Sprint(key.AccountID)},
					Text:   fmt.Sprintf("Key %q references missing account %d.", key.Name, key.AccountID),
				})
			}
			if ok && op.StrictAccountProxyMissing(isolation, account.ProxyURL) {
				checks = append(checks, egressCheck{
					Level:  egressCheckBad,
					Scope:  channel.Name,
					Code:   "strict_account_no_proxy",
					Params: map[string]string{"key": key.Name, "account": account.Name},
					Text:   fmt.Sprintf("Key %q binds account %q, which has no exit proxy; strict channels never fall back.", key.Name, account.Name),
				})
			}
		}
		if !hasEnabledKey || persona == model.PersonaNone || catalog == nil {
			continue
		}
		if channel.PersonaProfile == "" {
			if !catalog.Defaults[persona] {
				checks = append(checks, egressCheck{
					Level:  egressCheckBad,
					Scope:  channel.Name,
					Code:   "profile_default_missing",
					Params: map[string]string{"persona": persona},
					Text:   fmt.Sprintf("No profile is selected and no default %s profile is registered.", persona),
				})
			}
			continue
		}
		family, ok := catalog.IDs[channel.PersonaProfile]
		switch {
		case !ok:
			checks = append(checks, egressCheck{
				Level:  egressCheckBad,
				Scope:  channel.Name,
				Code:   "profile_unregistered",
				Params: map[string]string{"profile": channel.PersonaProfile},
				Text:   fmt.Sprintf("Profile %q is not registered.", channel.PersonaProfile),
			})
		case !op.PersonaProfileMatches(persona, family, ok):
			checks = append(checks, egressCheck{
				Level:  egressCheckBad,
				Scope:  channel.Name,
				Code:   "profile_family_mismatch",
				Params: map[string]string{"profile": channel.PersonaProfile, "family": family, "persona": persona},
				Text:   fmt.Sprintf("Profile %q belongs to %s, not %s.", channel.PersonaProfile, family, persona),
			})
		}
	}
	// A bound account whose exit was never measured, has expired or last failed
	// is not necessarily broken, but nobody has confirmed the IP it presents.
	ids := make([]int, 0, len(boundAccounts))
	for id := range boundAccounts {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	for _, id := range ids {
		account, ok := byID[id]
		if !ok {
			continue
		}
		// Unmeasured and expired are the normal state after a restart and show in
		// the account row. Only a failed measurement is worth a check line.
		if egressExitStatus(account, observations, now).Status == egressExitError {
			checks = append(checks, egressCheck{
				Level: egressCheckWarn,
				Scope: account.Name,
				Code:  "exit_error",
				Text:  "The last exit check failed: check the proxy, then run Check exit again.",
			})
		}
	}
	if len(checks) == 0 {
		return []egressCheck{{Level: egressCheckOK, Scope: "egress", Code: "ok", Text: "No issues found."}}
	}
	sort.SliceStable(checks, func(i, j int) bool {
		return egressLevelRank(checks[i].Level) < egressLevelRank(checks[j].Level)
	})
	return checks
}

// egressLevelRank orders levels by severity: lower is worse.
func egressLevelRank(level string) int {
	switch level {
	case egressCheckBad:
		return 0
	case egressCheckWarn:
		return 1
	default:
		return 2
	}
}

// egressWorst is the highest severity among the checks.
func egressWorst(checks []egressCheck) string {
	worst := egressCheckOK
	for _, check := range checks {
		if egressLevelRank(check.Level) < egressLevelRank(worst) {
			worst = check.Level
		}
	}
	return worst
}
