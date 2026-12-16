package handlers

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/egress"
	"github.com/bestruirui/octopus/internal/egress/claude"
	"github.com/bestruirui/octopus/internal/egress/plainstats"
	"github.com/bestruirui/octopus/internal/egress/profiles"
	"github.com/bestruirui/octopus/internal/egress/registry"
	"github.com/bestruirui/octopus/internal/model"
)

// TestEgressChecksFor 守"体检规则"这一处的口径。
//
// 这里只由配置决定结论, 没有数据库也没有网络, 所以每条规则都能单独摆出场景。最容易在改动中
// 静默失效的是两处: 共用出口只在凭据不同时也必须认出来(否则两个号被站方按 IP 关联却报绿),
// 以及停用的渠道与 key 完全不参与判定(否则停用后残留的绑定会一直报错)。
func TestEgressChecksFor(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	catalog := &egressProfileView{
		IDs: map[string]string{
			"claude-capture": model.PersonaClaudeCode,
			"codex-capture":  model.PersonaCodexCLI,
		},
		Defaults: map[string]bool{
			model.PersonaClaudeCode: true,
			model.PersonaCodexCLI:   true,
		},
	}
	// measuredAt 造一条落在窗口内的观测: 出口与账号当前代理一致时判定为 ok。
	measuredAt := func(id int, proxy string, age time.Duration, failed bool) map[int]egressExitObservation {
		observation := egressExitObservation{Proxy: registry.RedactProxy(proxy), IP: "203.0.113.7", MeasuredAt: now.Add(-age), DurationMS: 120}
		if failed {
			observation.IP = ""
			observation.Error = "exit probe failed"
		}
		return map[int]egressExitObservation{id: observation}
	}
	alpha := model.Account{ID: 1, Name: "alpha", Site: "anyrouter.top", ProxyURL: "http://127.0.0.1:7890"}
	// beta 与 alpha 同一个出口端口, 只有凭据不同: 站方看到的出口 IP 是同一个。
	beta := model.Account{ID: 2, Name: "beta", Site: "anyrouter.top", ProxyURL: "http://bob:pw@127.0.0.1:7890"}
	betaNoExit := model.Account{ID: 2, Name: "beta", Site: "anyrouter.top"}

	cases := []struct {
		name         string
		accounts     []model.Account
		channels     []model.Channel
		catalog      *egressProfileView
		observations map[int]egressExitObservation
		registryOK   bool
		want         []egressCheck
	}{
		{
			name:     "同站严格账号共用出口端口, 仅凭据不同也报警",
			accounts: []model.Account{alpha, beta},
			channels: []model.Channel{
				viewChannel(1, "any", model.PersonaClaudeCode, model.IsolationStrict, "claude-capture", true,
					viewKey("k1", 1, true), viewKey("k2", 2, true)),
			},
			catalog:    catalog,
			registryOK: true,
			want: []egressCheck{{
				Level:  egressCheckWarn,
				Scope:  "alpha, beta",
				Code:   "shared_exit",
				Params: map[string]string{"endpoint": "http://127.0.0.1:7890", "site": "anyrouter.top"},
			}},
		},
		{
			// 不同站点之间看不到彼此的出口 IP, 共用出口不构成关联。
			name:     "不同站点共用出口不报警",
			accounts: []model.Account{alpha, {ID: 3, Name: "gamma", Site: "free.example.com", ProxyURL: "http://127.0.0.1:7890"}},
			channels: []model.Channel{
				viewChannel(1, "any", model.PersonaClaudeCode, model.IsolationStrict, "claude-capture", true, viewKey("k1", 1, true)),
				viewChannel(2, "hiyo", model.PersonaClaudeCode, model.IsolationStrict, "claude-capture", true, viewKey("k3", 3, true)),
			},
			catalog:    catalog,
			registryOK: true,
			want:       []egressCheck{{Level: egressCheckOK, Scope: "egress", Code: "ok"}},
		},
		{
			// 标准隔离没有承诺一号一出口, 同站共用出口也不报。
			name:     "标准隔离的同站账号共用出口不报警",
			accounts: []model.Account{alpha, beta},
			channels: []model.Channel{
				viewChannel(1, "any", model.PersonaClaudeCode, model.IsolationStandard, "claude-capture", true,
					viewKey("k1", 1, true), viewKey("k2", 2, true)),
			},
			catalog:    catalog,
			registryOK: true,
			want:       []egressCheck{{Level: egressCheckOK, Scope: "egress", Code: "ok"}},
		},
		{
			name: "停用的渠道完全忽略",
			channels: []model.Channel{
				viewChannel(1, "off", model.PersonaClaudeCode, model.IsolationStrict, "not-registered", false,
					viewKey("k1", 0, true)),
			},
			catalog:    catalog,
			registryOK: true,
			want: []egressCheck{{
				Level: egressCheckOK,
				Scope: "egress",
				Code:  "ok",
			}},
		},
		{
			name: "严格渠道的 key 未绑定账号",
			channels: []model.Channel{
				viewChannel(1, "strict", model.PersonaNone, model.IsolationStrict, "", true,
					viewKey("edge", 0, true)),
			},
			catalog:    catalog,
			registryOK: true,
			want: []egressCheck{{
				Level:  egressCheckBad,
				Scope:  "strict",
				Code:   "key_unbound",
				Params: map[string]string{"key": "edge"},
			}},
		},
		{
			name:     "配置干净时只给一条 ok",
			accounts: []model.Account{alpha},
			channels: []model.Channel{
				viewChannel(1, "any", model.PersonaClaudeCode, model.IsolationStandard, "claude-capture", true,
					viewKey("k1", 1, true)),
			},
			catalog:      catalog,
			observations: measuredAt(1, alpha.ProxyURL, time.Minute, false),
			registryOK:   true,
			want: []egressCheck{{
				Level: egressCheckOK,
				Scope: "egress",
				Code:  "ok",
			}},
		},
		{
			name:     "严格渠道绑定的账号没有出口",
			accounts: []model.Account{betaNoExit},
			channels: []model.Channel{
				viewChannel(1, "strict", model.PersonaNone, model.IsolationStrict, "", true,
					viewKey("edge", 2, true)),
			},
			catalog:    catalog,
			registryOK: true,
			want: []egressCheck{{
				Level:  egressCheckBad,
				Scope:  "strict",
				Code:   "strict_account_no_proxy",
				Params: map[string]string{"key": "edge", "account": "beta"},
			}},
		},
		{
			name:     "伪装渠道的 profile 未登记",
			accounts: []model.Account{alpha},
			channels: []model.Channel{
				viewChannel(1, "any", model.PersonaClaudeCode, model.IsolationStandard, "missing-profile", true,
					viewKey("k1", 1, true)),
			},
			catalog:      catalog,
			observations: measuredAt(1, alpha.ProxyURL, time.Minute, false),
			registryOK:   true,
			want: []egressCheck{{
				Level:  egressCheckBad,
				Scope:  "any",
				Code:   "profile_unregistered",
				Params: map[string]string{"profile": "missing-profile"},
			}},
		},
		{
			// 未测与过期是重启后的常态, 只显示在账号行; 测量失败才进体检。
			name:     "出口观测过期不报, 测量失败才报",
			accounts: []model.Account{alpha, {ID: 3, Name: "gamma", Site: "free.example.com", ProxyURL: "http://127.0.0.1:7891"}},
			channels: []model.Channel{
				viewChannel(1, "any", model.PersonaClaudeCode, model.IsolationStandard, "claude-capture", true, viewKey("k1", 1, true)),
				viewChannel(2, "hiyo", model.PersonaClaudeCode, model.IsolationStandard, "claude-capture", true, viewKey("k3", 3, true)),
			},
			catalog: catalog,
			observations: map[int]egressExitObservation{
				1: measuredAt(1, alpha.ProxyURL, 20*time.Minute, false)[1],
				3: measuredAt(3, "http://127.0.0.1:7891", time.Minute, true)[3],
			},
			registryOK: true,
			want:       []egressCheck{{Level: egressCheckWarn, Scope: "gamma", Code: "exit_error"}},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got := egressChecksFor(testCase.accounts, testCase.channels, testCase.catalog, testCase.observations, testCase.registryOK, now)
			// The rule that fired and its parameters are the contract; Text is
			// only the English fallback and is free to change.
			for i := range got {
				if got[i].Text == "" {
					t.Fatalf("check %d has no fallback text: %+v", i, got[i])
				}
				got[i].Text = ""
			}
			if !reflect.DeepEqual(got, testCase.want) {
				t.Fatalf("checks mismatch\n got: %+v\nwant: %+v", got, testCase.want)
			}
		})
	}
}

// TestEgressExitStatusProxyChange 守"观测属于一个出口"这一条: 换了代理, 旧 IP 就不再是
// 这个账号的出口, 必须回到未测量, 而不是把上一跳的地址当成当前出口展示。
func TestEgressExitStatusProxyChange(t *testing.T) {
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	account := model.Account{ID: 1, Name: "alpha", ProxyURL: "http://127.0.0.1:7890"}
	observations := map[int]egressExitObservation{
		1: {Proxy: registry.RedactProxy("http://127.0.0.1:7891"), IP: "203.0.113.7", MeasuredAt: now.Add(-time.Minute)},
	}
	if got := egressExitStatus(account, observations, now).Status; got != egressExitUnmeasured {
		t.Fatalf("exit measured on another proxy must be unmeasured, got %q", got)
	}
	account.ProxyURL = ""
	if got := egressExitStatus(account, observations, now).Status; got != egressExitNoProxy {
		t.Fatalf("account without proxy must report no_proxy, got %q", got)
	}
}

// viewChannel 造一条带 key 快照的启用渠道, 形状与 op.ChannelList 交给转发的相同。
func viewChannel(id int, name, persona, isolation, profile string, enabled bool, keys ...model.ChannelKey) model.Channel {
	return model.Channel{
		ID: id,
		ChannelConfig: model.ChannelConfig{
			Name:           name,
			Enabled:        enabled,
			Persona:        persona,
			Isolation:      isolation,
			PersonaProfile: profile,
		},
		Keys: keys,
	}
}

// viewKey 造一条渠道凭据; accountID 为 0 表示未绑定。
func viewKey(name string, accountID int, enabled bool) model.ChannelKey {
	return model.ChannelKey{ChannelKeyConfig: model.ChannelKeyConfig{Name: name, Enabled: enabled, AccountID: accountID}}
}

// useTestProfiles loads a one-profile catalog from t.TempDir and installs it
// process-wide for the duration of the test.
func useTestProfiles(t *testing.T, family, id, helloHex string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "capture.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	document := fmt.Sprintf(`{"default":{%q:%q,"codex-cli":"codex-capture"},"profiles":{%q:{"family":%q,"source":"test","capture":"capture.json","client_hello_hex":%q},"codex-capture":{"family":"codex-cli","source":"test","capture":"capture.json"}}}`,
		family, id, id, family, helloHex)
	if err := os.WriteFile(filepath.Join(dir, "profiles.json"), []byte(document), 0o600); err != nil {
		t.Fatal(err)
	}
	catalog, err := profiles.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	profiles.SetCurrent(catalog)
	t.Cleanup(func() { profiles.SetCurrent(nil) })
}

// readTestHello 读 wire 包里那份真实抓包的 ClientHello。
func readTestHello(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "egress", "wire", "testdata", "claude-2.1.281-hello.hex"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(raw))
}

// TestEgressChannelTLSComputesFromCatalogHex 守账号行 TLS 列的口径: Claude 的
// JA3/JA4/ALPN 必须由 profile 目录里的 ClientHelloHex 现算, stack 标明是 uTLS 复刻;
// Codex 没有自捕时只报 profile 模板, 不编造指纹。
func TestEgressChannelTLSComputesFromCatalogHex(t *testing.T) {
	useTestProfiles(t, model.PersonaClaudeCode, "claude-capture", readTestHello(t))

	profile, ok := egressChannelTLS(viewChannel(1, "any", model.PersonaClaudeCode, model.IsolationStrict, "", true, viewKey("k1", 1, true)), plainstats.Capture{})
	if !ok {
		t.Fatal("persona channel has no TLS descriptor")
	}
	if profile.ProfileID != "claude-capture" || profile.Source != egressSourceCapture || profile.Stack != egressStackUTLS {
		t.Fatalf("descriptor = %+v", profile)
	}
	if profile.JA3 == "" || profile.JA4 == "" || len(profile.ALPN) == 0 {
		t.Fatalf("fingerprint missing: %+v", profile)
	}
	if profile.Error != "" {
		t.Fatalf("unexpected error: %s", profile.Error)
	}

	// 标准档的纯明文渠道不经过账号出口, 因此没有账号相关的 TLS 形状。
	if _, ok := egressChannelTLS(viewChannel(2, "plain", model.PersonaNone, model.IsolationStandard, "", true, viewKey("k1", 1, true)), plainstats.Capture{}); ok {
		t.Fatal("standard plain channel reported an account-bound TLS descriptor")
	}

	codex, ok := egressChannelTLS(viewChannel(3, "codex", model.PersonaCodexCLI, model.IsolationStrict, "", true, viewKey("k1", 1, true)), plainstats.Capture{})
	if !ok || codex.Stack != egressStackSChannel || codex.Source != egressSourceTemplate || codex.JA3 != "" {
		t.Fatalf("codex descriptor = %+v ok=%v", codex, ok)
	}
}

// TestEgressPlainExitFollowsRelayRules: 非伪装渠道的出口列必须与转发同一套规则,
// 否则页面会把账号出口的流量说成直连。
func TestEgressPlainExitFollowsRelayRules(t *testing.T) {
	accounts := map[int]model.Account{
		1: {ID: 1, Name: "alpha", ProxyURL: "http://127.0.0.1:7890"},
		2: {ID: 2, Name: "beta", ProxyURL: "http://bob:pw@127.0.0.1:7890"},
	}
	strict := viewChannel(1, "strict", model.PersonaNone, model.IsolationStrict, "", true, viewKey("k1", 1, true), viewKey("k2", 2, true))
	if got, want := egressPlainExit(strict, accounts, "http://global:8080"), "http://***@127.0.0.1:7890, http://127.0.0.1:7890"; got != want {
		t.Fatalf("strict exit = %q, want %q (credentials redacted, one endpoint)", got, want)
	}
	direct := viewChannel(2, "direct", model.PersonaNone, model.IsolationStandard, "", true, viewKey("k1", 0, true))
	if got := egressPlainExit(direct, accounts, ""); got != "direct" {
		t.Fatalf("direct exit = %q", got)
	}
	channelProxy := viewChannel(3, "proxied", model.PersonaNone, model.IsolationStandard, "", true, viewKey("k1", 0, true))
	channelProxy.Proxy, channelProxy.ChannelProxy = true, "http://channel:3128"
	if got, want := egressPlainExit(channelProxy, accounts, "http://global:8080"), "http://channel:3128"; got != want {
		t.Fatalf("channel exit = %q, want %q", got, want)
	}
}

// TestEgressAccountViewsMergesTLSAndPools: 同一账号绑多条同 profile 渠道只显示一份
// TLS 形状; 连接池按代际累加; 运行计数不再出现在账号行。
func TestEgressAccountViewsMergesTLSAndPools(t *testing.T) {
	useTestProfiles(t, model.PersonaClaudeCode, "claude-capture", readTestHello(t))
	now := time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)
	accounts := []model.Account{{ID: 1, Name: "alpha", ClaudeNamespace: "alpha"}}
	channels := []model.Channel{
		viewChannel(1, "one", model.PersonaClaudeCode, model.IsolationStrict, "", true, viewKey("k1", 1, true)),
		viewChannel(2, "two", model.PersonaClaudeCode, model.IsolationStrict, "", true, viewKey("k2", 1, true)),
	}
	generations := []registry.Entry{
		{Generation: 1, Status: egress.Status{AccountID: 1, Pool: egress.PoolStats{Dials: 2, Reused: 4, Resumed: 1, Idle: 1}}},
		{Generation: 2, Status: egress.Status{AccountID: 1, Pool: egress.PoolStats{Dials: 1, Reused: 3, Active: 1}}},
	}
	got := egressAccountViews(accounts, channels, generations, map[int]egressExitObservation{}, &egressIdentitySource{}, now)
	if len(got) != 1 {
		t.Fatalf("rows = %d, want 1", len(got))
	}
	view := got[0]
	if len(view.TLS) != 1 || view.TLS[0].ProfileID != "claude-capture" {
		t.Fatalf("TLS = %+v, want one merged descriptor", view.TLS)
	}
	if view.Pool.Dials != 3 || view.Pool.Reused != 7 || view.Pool.Resumed != 1 || view.Pool.Idle != 1 || view.Pool.Active != 1 {
		t.Fatalf("pool = %+v", view.Pool)
	}
	if len(view.Channels) != 2 {
		t.Fatalf("channels = %+v", view.Channels)
	}
}

// TestEgressIdentityNeverMints: 展示页只读种子与 Codex 状态。缺文件时留空, 不创建。
func TestEgressIdentityNeverMints(t *testing.T) {
	dir := t.TempDir()
	source := newEgressIdentitySource(dir)
	identity := source.account(model.Account{ID: 1, ClaudeNamespace: "alpha", CodexNamespace: "alpha"})
	if identity.ClaudeDeviceID != "" || identity.CodexInstallationID != "" {
		t.Fatalf("identity = %+v, want empty", identity)
	}
	if _, err := os.Stat(filepath.Join(dir, "claude-seed.bin")); !os.IsNotExist(err) {
		t.Fatal("reading the status page created a Claude seed")
	}
	if _, err := os.Stat(filepath.Join(dir, "codex-state.json")); !os.IsNotExist(err) {
		t.Fatal("reading the status page created Codex state")
	}

	seed, err := claude.LoadOrCreateSeed(filepath.Join(dir, "claude-seed.bin"))
	if err != nil {
		t.Fatal(err)
	}
	source = newEgressIdentitySource(dir)
	identity = source.account(model.Account{ID: 1, ClaudeNamespace: "alpha", CodexNamespace: "alpha"})
	if want := claude.ProfileDigestHex(seed, "alpha", "device", ""); identity.ClaudeDeviceID != want {
		t.Fatalf("device id = %q, want %q", identity.ClaudeDeviceID, want)
	}
	if identity.CodexInstallationID != "" {
		t.Fatalf("codex installation id = %q, want empty before the transport mints one", identity.CodexInstallationID)
	}
}
