package op

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

// 分组成员开关只把成员从本组选路里拿掉: 渠道与凭据的启用开关不动, 同一授权在别的组照常可选; 重载缓存后仍然停用。
func TestGroupItemDisabledLeavesOnlyThisGroupsRouting(t *testing.T) {
	ctx := context.Background()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "group-item-disabled.db"), false); err != nil {
		t.Fatal(err)
	}
	clear := func() {
		groupCache.Clear()
		groupNameIndex.Clear()
		channelCache.Clear()
		channelKeyCache.Clear()
		channelModelCache.Clear()
		channelGrantCache.Clear()
	}
	clear()
	t.Cleanup(func() { _ = db.Close(); clear() })

	channel, err := ChannelCreate(&model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{Name: "site", Dialect: model.DialectGeneric, Enabled: true, BaseURL: "https://example.invalid"},
		Keys:          []model.ChannelKeyConfig{{Name: "号1", Key: "sk-a", Enabled: true}, {Name: "号2", Key: "sk-b", Enabled: true}},
		Models:        []string{"m"},
		Grants: []model.ChannelGrantConfig{
			{ModelName: "m", KeyName: "号1", Protocols: model.ProtocolOpenAIResponse},
			{ModelName: "m", KeyName: "号2", Protocols: model.ProtocolOpenAIResponse},
		},
	}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	grantByKey := map[string]int{}
	for _, candidate := range ChannelGrantCandidates() {
		if candidate.ChannelID == channel.ID {
			grantByKey[candidate.KeyName] = candidate.ID
		}
	}
	items := []model.GroupItemInput{{ChannelGrantID: grantByKey["号1"]}, {ChannelGrantID: grantByKey["号2"]}}
	gpt, err := GroupCreate(&model.GroupCreateRequest{Name: "gpt", Mode: model.GroupModeFailover, RelayConfig: model.DefaultGroupRelayConfig(), Items: items}, ctx)
	if err != nil {
		t.Fatal(err)
	}
	other, err := GroupCreate(&model.GroupCreateRequest{Name: "other", Mode: model.GroupModeFailover, RelayConfig: model.DefaultGroupRelayConfig(), Items: items[:1]}, ctx)
	if err != nil {
		t.Fatal(err)
	}

	first := gpt.Items[0]
	if _, err := GroupItemDisabledSet(gpt.ID, first.ID, true, ctx); err != nil {
		t.Fatal(err)
	}
	routable := func(name string) []int {
		group, err := GroupGetByName(name)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]int, 0, len(group.Items))
		for _, item := range group.Items {
			ids = append(ids, item.ChannelGrantID)
		}
		return ids
	}
	if got := routable("gpt"); len(got) != 1 || got[0] != grantByKey["号2"] {
		t.Fatalf("gpt routable grants = %v, want only 号2", got)
	}
	// 另一组照常能选到同一授权: 说明开关没有去改渠道或凭据自己的启用开关。
	if got := routable("other"); len(got) != 1 || got[0] != grantByKey["号1"] {
		t.Fatalf("other routable grants = %v, want 号1 still routable there", got)
	}
	listed, err := GroupGet(gpt.ID)
	if err != nil || len(listed.Items) != 2 || !listed.Items[0].Disabled || listed.Items[0].Available {
		t.Fatalf("listed members = %+v err = %v, want both listed and the first disabled/unavailable", listed.Items, err)
	}

	// 重载缓存: 停用状态来自库里, 不是只留在进程内。
	clear()
	if err := InitCache(); err != nil {
		t.Fatal(err)
	}
	if got := routable("gpt"); len(got) != 1 || got[0] != grantByKey["号2"] {
		t.Fatalf("after reload gpt routable grants = %v, want only 号2", got)
	}
	if _, err := GroupItemDisabledSet(gpt.ID, first.ID, false, ctx); err != nil {
		t.Fatal(err)
	}
	if got := routable("gpt"); len(got) != 2 {
		t.Fatalf("after re-enable gpt routable grants = %v, want both", got)
	}
	if _, err := GroupItemDisabledSet(other.ID, first.ID, true, ctx); err == nil {
		t.Fatal("disabling a member id that belongs to another group should fail")
	}
}
