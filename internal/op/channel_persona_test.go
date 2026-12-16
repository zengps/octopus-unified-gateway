package op

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func TestPersonaAccountLifecycle(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "persona.db"), false); err != nil {
		t.Fatal(err)
	}
	// Caches are package state: reload them from an empty database so later
	// tests in this package do not see this test's channels and accounts.
	empty := filepath.Join(t.TempDir(), "empty.db")
	t.Cleanup(func() {
		_ = db.Close()
		if db.InitDB("sqlite", empty, false) == nil {
			_ = InitCache()
			_ = db.Close()
		}
	})
	if err := InitCache(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	account := model.Account{Name: "station-account", ProxyURL: "http://127.0.0.1:23123"}
	if err := AccountCreate(&account, ctx); err != nil {
		t.Fatal(err)
	}
	if account.ClaudeNamespace != account.CodexNamespace || len(account.ClaudeNamespace) != 36 || account.ClaudeNamespace[14] != '4' {
		t.Fatalf("new account must have one UUIDv4 namespace for both families: %+v", account)
	}
	original := account
	account.Name = "renamed-account"
	if err := AccountUpdate(&account, ctx); err != nil {
		t.Fatal(err)
	}
	account.ClaudeNamespace = "different-identity"
	if err := AccountUpdate(&account, ctx); err == nil || !strings.Contains(err.Error(), "immutable") {
		t.Fatalf("namespace change must fail: %v", err)
	}
	account = original

	detail := model.ChannelDetail{ChannelConfig: model.ChannelConfig{Name: "strict-claude", BaseURL: "https://station.invalid", Enabled: false, Persona: model.PersonaClaudeCode, Isolation: model.IsolationStrict, PersonaGate: "any", PersonaAuth: "bearer", BodyOperations: []model.BodyOperation{{Op: "array_prepend", Path: "system", Value: `[{"type":"text","text":"identity"}]`}}}, Keys: []model.ChannelKeyConfig{{Name: "primary", Key: "synthetic-a", Enabled: true, AccountID: account.ID}}, Models: []string{"m"}, Grants: []model.ChannelGrantConfig{{ModelName: "m", KeyName: "primary", Protocols: model.ProtocolAnthropicMessage}}}
	created, err := ChannelCreate(&detail, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if created.Enabled || created.Keys[0].AccountID != account.ID || created.PersonaGate != "any" || len(created.BodyOperations) != 1 {
		t.Fatalf("saved persona configuration changed: %+v", created)
	}
	var stored model.Channel
	if err := db.GetDB().First(&stored, created.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.Enabled {
		t.Fatal("disabled shadow channel was enabled by GORM's default")
	}
	var prior model.ChannelKey
	if err := db.GetDB().Where("channel_id = ?", created.ID).First(&prior).Error; err != nil {
		t.Fatal(err)
	}
	created.Keys[0].Name = "renamed-key"
	created.Keys[0].AccountID = 0 // old clients may omit the new field during rename
	created.Grants[0].KeyName = "renamed-key"
	updated, err := ChannelUpdate(created, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Keys[0].AccountID != account.ID {
		t.Fatal("key rename lost its logical account")
	}
	var renamed model.ChannelKey
	if err := db.GetDB().Where("channel_id = ?", created.ID).First(&renamed).Error; err != nil {
		t.Fatal(err)
	}
	if renamed.ID != prior.ID {
		t.Fatal("key rename rebuilt its row and lost route/statistics identity")
	}
	updated.Keys[0].Key = "synthetic-rotated"
	if _, err := ChannelUpdate(updated, ctx); err != nil {
		t.Fatal(err)
	}
	live, err := AccountGet(account.ID)
	if err != nil || live.ClaudeNamespace != original.ClaudeNamespace || live.CodexNamespace != original.CodexNamespace {
		t.Fatalf("rotation changed identity: %+v %v", live, err)
	}
	if err := AccountDel(account.ID, ctx); err == nil {
		t.Fatal("bound account deletion succeeded")
	}
	live.ProxyURL = ""
	if err := AccountUpdate(&live, ctx); err == nil {
		t.Fatal("account edit removed the exit required by a strict channel")
	}

	second := model.Account{Name: "second-account", ProxyURL: "http://127.0.0.1:23124"}
	if err := AccountCreate(&second, ctx); err != nil {
		t.Fatal(err)
	}
	// 2026-10-31: 同一把 key 按模型拆到多条渠道、各给一个账号是站点的正常用法, 不再拒绝;
	// 这里只确认新建成功且两条渠道各自记着自己的账号。
	conflict := *updated
	conflict.ID = 0
	conflict.Name = "other-channel"
	conflict.Keys = append([]model.ChannelKeyConfig(nil), updated.Keys...)
	conflict.Keys[0].AccountID = second.ID
	other, err := ChannelCreate(&conflict, ctx)
	if err != nil {
		t.Fatalf("same key on another channel with its own account must be allowed: %v", err)
	}
	if other.Keys[0].AccountID != second.ID {
		t.Fatalf("second channel kept its own account: %+v", other.Keys[0])
	}

	before := len(AccountList())
	bad := model.ChannelDetail{ChannelConfig: model.ChannelConfig{Name: "rollback", BaseURL: "https://station.invalid", Persona: model.PersonaClaudeCode}, Keys: []model.ChannelKeyConfig{{Name: "automatic", Key: "synthetic-new", Enabled: true}}, Models: []string{"m"}, Grants: []model.ChannelGrantConfig{{ModelName: "missing-model", KeyName: "automatic", Protocols: model.ProtocolAnthropicMessage}}}
	if _, err := ChannelCreate(&bad, ctx); err == nil {
		t.Fatal("invalid grant save succeeded")
	}
	var count int64
	if err := db.GetDB().Model(&model.Account{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if int(count) != before {
		t.Fatalf("failed save leaked automatically created accounts: got %d want %d", count, before)
	}

	automatic := model.ChannelDetail{ChannelConfig: model.ChannelConfig{Name: "standard-codex", BaseURL: "https://station.invalid", Persona: model.PersonaCodexCLI, PersonaInstructions: "fold"}, Keys: []model.ChannelKeyConfig{{Name: "auto", Key: "synthetic-auto", Enabled: true}}, Models: []string{"m"}, Grants: []model.ChannelGrantConfig{{ModelName: "m", KeyName: "auto", Protocols: model.ProtocolOpenAIResponse}}}
	saved, err := ChannelCreate(&automatic, ctx)
	if err != nil {
		t.Fatal(err)
	}
	auto, err := AccountGet(saved.Keys[0].AccountID)
	if err != nil || auto.Name != "standard-codex/auto" || auto.Site != "station.invalid" {
		t.Fatalf("automatic account mismatch: %+v %v", auto, err)
	}
}

func TestPersonaSaveValidation(t *testing.T) {
	base := model.ChannelDetail{ChannelConfig: model.ChannelConfig{Persona: model.PersonaClaudeCode, Isolation: model.IsolationStrict, PersonaGate: "basic", PersonaAuth: "x-api-key", PersonaInstructions: "top"}, Grants: []model.ChannelGrantConfig{{ModelName: "m", KeyName: "k", Protocols: model.ProtocolAnthropicMessage}}}
	cases := []struct {
		name   string
		change func(*model.ChannelDetail)
		want   string
	}{
		{"invalid persona", func(d *model.ChannelDetail) { d.Persona = "guess" }, "persona"},
		{"invalid isolation", func(d *model.ChannelDetail) { d.Isolation = "shared" }, "isolation"},
		{"missing target protocol", func(d *model.ChannelDetail) {
			d.Grants = []model.ChannelGrantConfig{{ModelName: "m", KeyName: "k", Protocols: model.ProtocolOpenAIResponse}}
		}, "must include"},
		{"images", func(d *model.ChannelDetail) {
			d.Grants = []model.ChannelGrantConfig{{ModelName: "m", KeyName: "k", Protocols: model.ProtocolAnthropicMessage | model.ProtocolOpenAIImage}}
		}, "image"},
		{"unknown profile", func(d *model.ChannelDetail) { d.PersonaProfile = "missing" }, "profile"},
		{"identity header", func(d *model.ChannelDetail) {
			d.CustomHeader = []model.CustomHeader{{HeaderKey: "X-Stainless-OS", HeaderValue: "fake"}}
		}, "X-Stainless-OS"},
		{"templated value", func(d *model.ChannelDetail) {
			d.BodyOperations = []model.BodyOperation{{Op: "set", Path: "system", Value: "{{account}}"}}
		}, "template"},
		{"invalid operation", func(d *model.ChannelDetail) { d.BodyOperations = []model.BodyOperation{{Op: "append", Path: "system"}} }, "invalid op"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := base
			tc.change(&d)
			err := validatePersona(&d)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q error, got %v", tc.want, err)
			}
		})
	}
	allowed := base
	allowed.CustomHeader = []model.CustomHeader{{HeaderKey: "anthropic-beta", HeaderValue: "pinned"}, {HeaderKey: "Anthropic-Version", HeaderValue: "2023-06-01"}}
	if err := validatePersona(&allowed); err != nil {
		t.Fatalf("Claude protocol pins refused: %v", err)
	}
	allowed.Persona = model.PersonaCodexCLI
	allowed.Grants = []model.ChannelGrantConfig{{ModelName: "m", KeyName: "k", Protocols: model.ProtocolOpenAIResponse}}
	if err := validatePersona(&allowed); err == nil {
		t.Fatal("Codex accepted Claude-owned protocol pins")
	}
}
