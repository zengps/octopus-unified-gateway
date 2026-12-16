package op

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

// setupQuotaChannel 建一个带两把凭据的渠道并返回渠道主键, 两把凭据各有一条授权。
func setupQuotaChannel(t *testing.T) (int, []model.ChannelGrant) {
	t.Helper()
	channel, err := ChannelCreate(&model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{
			Name:       "agent-router",
			Enabled:    true,
			BaseURL:    "https://upstream.test",
			QuotaRules: model.QuotaRulePresets()[0].Rules,
		},
		Keys: []model.ChannelKeyConfig{
			{Name: "primary", Key: "key-primary", Enabled: true},
			{Name: "backup", Key: "key-backup", Enabled: true},
		},
		Models: []string{"claude-sonnet"},
		Grants: []model.ChannelGrantConfig{
			{ModelName: "claude-sonnet", KeyName: "primary", Protocols: model.ProtocolAnthropicMessage},
			{ModelName: "claude-sonnet", KeyName: "backup", Protocols: model.ProtocolAnthropicMessage},
		},
	}, context.Background())
	if err != nil {
		t.Fatal(err)
	}

	grants := make([]model.ChannelGrant, 0, 2)
	for _, candidate := range ChannelGrantCandidates() {
		if candidate.ChannelID != channel.ID {
			continue
		}
		grant, err := ChannelGrantGet(candidate.ID)
		if err != nil {
			t.Fatal(err)
		}
		grants = append(grants, grant)
	}
	if len(grants) != 2 {
		t.Fatalf("got %d grants, want 2", len(grants))
	}
	return channel.ID, grants
}

// keyNamed 在渠道统计里按名称取一把凭据的运行态。
func keyNamed(t *testing.T, channelID int, name string) model.ChannelStatsKey {
	t.Helper()
	for _, channel := range ChannelStatsList() {
		if channel.ChannelID != channelID {
			continue
		}
		for _, key := range channel.Keys {
			if key.Name == name {
				return key
			}
		}
	}
	t.Fatalf("channel %d has no key %q", channelID, name)
	return model.ChannelStatsKey{}
}

// TestChannelKeyAutoDisableStopsRouting 是额度规则的落地面:
// 停用只作用于命中的那把 key, 该 key 此后既不能转发也不再被分组选路, 另一把不受影响。
func TestChannelKeyAutoDisableStopsRouting(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "quota.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := InitCache(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	channelID, grants := setupQuotaChannel(t)
	t.Cleanup(func() { _ = ChannelDel(channelID, ctx) })

	group, err := GroupCreate(&model.GroupCreateRequest{
		Name: "quota-group",
		Mode: model.GroupModeFailover,
		Items: []model.GroupItemInput{
			{ChannelGrantID: grants[0].ID},
			{ChannelGrantID: grants[1].ID},
		},
	}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = GroupDel(group.ID, ctx) })

	disabled := *grants[0].ChannelKey
	rule, matched := model.MatchQuotaRule(model.QuotaRulePresets()[0].Rules, 402,
		`{"error":{"message":"Budget pool quota has been exhausted"}}`)
	if !matched {
		t.Fatal("the preset did not match the quota body")
	}
	if err := ChannelKeyAutoDisable(disabled, rule, 402, `{"error":{"message":"Budget pool quota has been exhausted"}}`); err != nil {
		t.Fatal(err)
	}

	key := keyNamed(t, channelID, disabled.Name)
	if key.Enabled {
		t.Fatal("the matched key is still enabled")
	}
	if key.AutoDisabledReason == "" || key.AutoDisabledAt == nil {
		t.Fatalf("auto-disable record missing: %+v", key)
	}
	if other := keyNamed(t, channelID, grants[1].ChannelKey.Name); !other.Enabled || other.AutoDisabledReason != "" {
		t.Fatalf("the other key was touched: %+v", other)
	}

	// 选路只看得见可用成员: 被停用的那把凭据的成员已从分组里消失, 请求不会再落到它身上。
	routed, err := GroupGetByName(group.Name)
	if err != nil {
		t.Fatal(err)
	}
	if len(routed.Items) != 1 || routed.Items[0].ChannelGrantID != grants[1].ID {
		t.Fatalf("routed members = %+v, want only the enabled key", routed.Items)
	}
	if _, err := ChannelGrantGet(grants[0].ID); err == nil {
		t.Fatal("a disabled key is still forwardable")
	}
	for _, candidate := range ChannelGrantCandidates() {
		if candidate.ID == grants[0].ID && candidate.Available {
			t.Fatal("candidate list still marks the disabled member available")
		}
	}

	// 人工重新启用: 停用记录一并清掉, 该成员回到选路之列。
	detail, err := ChannelDetailGet(channelID)
	if err != nil {
		t.Fatal(err)
	}
	for i := range detail.Keys {
		if detail.Keys[i].Name == disabled.Name {
			detail.Keys[i].Enabled = true
		}
	}
	if _, err := ChannelUpdate(&detail, ctx); err != nil {
		t.Fatal(err)
	}
	key = keyNamed(t, channelID, disabled.Name)
	if !key.Enabled {
		t.Fatal("re-enabled key is still disabled")
	}
	if key.AutoDisabledReason != "" || key.AutoDisabledAt != nil {
		t.Fatalf("manual re-enable left the auto-disable record behind: %+v", key)
	}

	// 记录是落库的: 重新从库里装载缓存后仍是"已启用且没有停用原因"。
	if err := InitCache(); err != nil {
		t.Fatal(err)
	}
	if key = keyNamed(t, channelID, disabled.Name); !key.Enabled || key.AutoDisabledReason != "" || key.AutoDisabledAt != nil {
		t.Fatalf("reloaded key = %+v, want enabled without a reason", key)
	}
}

// TestChannelStatsCarryQuotaRulesAndRuntime 验证列表响应的形状:
// 额度规则随配置读写, 统计里带在途数, 每把凭据带启停与自动停用记录, 健康格恒为 12 个五分钟桶。
func TestChannelStatsCarryQuotaRulesAndRuntime(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "quota-stats.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := InitCache(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	channelID, _ := setupQuotaChannel(t)
	t.Cleanup(func() { _ = ChannelDel(channelID, ctx) })

	detail, err := ChannelDetailGet(channelID)
	if err != nil {
		t.Fatal(err)
	}
	if len(detail.QuotaRules) != len(model.QuotaRulePresets()[0].Rules) {
		t.Fatalf("detail quota rules = %+v", detail.QuotaRules)
	}

	release := ChannelInFlightEnter(channelID, 0)
	defer release()

	for _, channel := range ChannelStatsList() {
		if channel.ChannelID != channelID {
			continue
		}
		if channel.InFlight != 1 {
			t.Fatalf("in_flight = %d, want 1", channel.InFlight)
		}
		if len(channel.Keys) != 2 || len(channel.Health) != channelHealthSlotCount {
			t.Fatalf("keys = %d, health = %d", len(channel.Keys), len(channel.Health))
		}
		if channel.Health[channelHealthSlotCount-1].Timestamp == 0 {
			t.Fatal("the newest health bucket has no timestamp")
		}
		return
	}
	t.Fatalf("channel %d missing from the stats list", channelID)
}