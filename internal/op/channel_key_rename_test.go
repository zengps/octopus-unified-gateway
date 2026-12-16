package op

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

// 凭据改名后, 模型监控里按名称记的排除项与顺序要跟着改: 否则删掉的凭据会悄悄回到监控里, 拖好的顺序也会失效。
func TestChannelKeyRenameCarriesProbeExclusionsAndOrder(t *testing.T) {
	ctx := context.Background()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "key-rename.db"), false); err != nil {
		t.Fatal(err)
	}
	clear := func() {
		groupCache.Clear()
		groupNameIndex.Clear()
		channelCache.Clear()
		channelKeyCache.Clear()
		channelModelCache.Clear()
		channelGrantCache.Clear()
		scheduledProbeCache.Clear()
	}
	clear()
	t.Cleanup(func() { _ = db.Close(); clear() })

	detail := &model.ChannelDetail{
		ChannelConfig: model.ChannelConfig{Name: "renamed", Dialect: model.DialectGeneric, Enabled: true, BaseURL: "https://example.invalid"},
		Keys:          []model.ChannelKeyConfig{{Name: "key-1", Key: "sk-a", Enabled: true}, {Name: "default", Key: "sk-b", Enabled: true}},
		Models:        []string{"m"},
		Grants: []model.ChannelGrantConfig{
			{ModelName: "m", KeyName: "key-1", Protocols: model.ProtocolOpenAIResponse},
			{ModelName: "m", KeyName: "default", Protocols: model.ProtocolOpenAIResponse},
		},
	}
	created, err := ChannelCreate(detail, ctx)
	if err != nil {
		t.Fatal(err)
	}
	probe := model.ScheduledProbe{
		Name:        "probe",
		CreditOrder: []string{CreditKey(created.ID, "m", "default"), CreditKey(created.ID, "m", "key-1"), CreditKey(created.ID+1, "m", "key-1")},
	}
	if err := db.GetDB().Omit("Targets").Create(&probe).Error; err != nil {
		t.Fatal(err)
	}
	target := model.ScheduledProbeTarget{ProbeID: probe.ID, ChannelID: created.ID, ModelName: "m", ExcludedKeys: []string{"default"}}
	if err := db.GetDB().Create(&target).Error; err != nil {
		t.Fatal(err)
	}
	if err := scheduledProbeRefreshCache(ctx); err != nil {
		t.Fatal(err)
	}

	// 两把凭据都改名; 名称对不上时按凭据串认出是同一把, 主键与授权保留。
	update := &model.ChannelDetail{
		ID:            created.ID,
		ChannelConfig: detail.ChannelConfig,
		Keys:          []model.ChannelKeyConfig{{Name: "号1", Key: "sk-a", Enabled: true}, {Name: "号2", Key: "sk-b", Enabled: true}},
		Models:        []string{"m"},
		Grants: []model.ChannelGrantConfig{
			{ModelName: "m", KeyName: "号1", Protocols: model.ProtocolOpenAIResponse},
			{ModelName: "m", KeyName: "号2", Protocols: model.ProtocolOpenAIResponse},
		},
	}
	if _, err := ChannelUpdate(update, ctx); err != nil {
		t.Fatal(err)
	}

	got, ok := ScheduledProbeGet(probe.ID)
	if !ok || len(got.Targets) != 1 {
		t.Fatalf("probe after rename = %+v, ok = %v", got, ok)
	}
	if excluded := got.Targets[0].ExcludedKeys; len(excluded) != 1 || excluded[0] != "号2" {
		t.Fatalf("excluded keys after rename = %v, want [号2]", excluded)
	}
	want := []string{CreditKey(created.ID, "m", "号2"), CreditKey(created.ID, "m", "号1"), CreditKey(created.ID+1, "m", "key-1")}
	if len(got.CreditOrder) != len(want) {
		t.Fatalf("credit order after rename = %q, want %q", got.CreditOrder, want)
	}
	for i := range want {
		if got.CreditOrder[i] != want[i] {
			t.Fatalf("credit order after rename = %q, want %q (other channels untouched)", got.CreditOrder, want)
		}
	}
	var stored model.ScheduledProbeTarget
	if err := db.GetDB().First(&stored, target.ID).Error; err != nil || len(stored.ExcludedKeys) != 1 || stored.ExcludedKeys[0] != "号2" {
		t.Fatalf("stored exclusions = %v, err = %v", stored.ExcludedKeys, err)
	}
}
