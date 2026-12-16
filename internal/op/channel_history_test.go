package op

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func openOMPHistoryTestDB(t *testing.T) {
	t.Helper()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "omp_history.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = db.Close()
		channelCache.Clear()
		channelKeyCache.Clear()
		channelModelCache.Clear()
		channelGrantCache.Clear()
	})
	if err := channelRefreshCache(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestChannelOMPHistoryCompatibilityUpdateFalse(t *testing.T) {
	openOMPHistoryTestDB(t)
	ctx := context.Background()
	detail := model.ChannelDetail{ChannelConfig: model.ChannelConfig{
		Name: "history-channel", BaseURL: "https://station.invalid",
	}}
	created, err := ChannelCreate(&detail, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if created.OMPHistoryCompatibility {
		t.Fatal("new channel must default to history compatibility off")
	}

	for _, enabled := range []bool{true, false} {
		created.OMPHistoryCompatibility = enabled
		updated, err := ChannelUpdate(created, ctx)
		if err != nil {
			t.Fatal(err)
		}
		if updated.OMPHistoryCompatibility != enabled {
			t.Fatalf("returned history compatibility = %v, want %v", updated.OMPHistoryCompatibility, enabled)
		}
		var stored model.Channel
		if err := db.GetDB().First(&stored, created.ID).Error; err != nil {
			t.Fatal(err)
		}
		if stored.OMPHistoryCompatibility != enabled {
			t.Fatalf("stored history compatibility = %v, want %v", stored.OMPHistoryCompatibility, enabled)
		}
		cached, err := ChannelGet(created.ID)
		if err != nil {
			t.Fatal(err)
		}
		if cached.OMPHistoryCompatibility != enabled {
			t.Fatalf("cached history compatibility = %v, want %v", cached.OMPHistoryCompatibility, enabled)
		}
		created = updated
	}
}

func TestBackupImportsLegacyOMPHistoryCompatibility(t *testing.T) {
	for _, value := range []string{"true", "false", ""} {
		t.Run(value, func(t *testing.T) {
			openOMPHistoryTestDB(t)
			ctx := context.Background()
			// 同主键渠道配置保留本地值; 不在备份里的渠道也不得受旧全局键影响。
			local := []model.Channel{
				{ID: 1, ChannelConfig: model.ChannelConfig{Name: "local-off", BaseURL: "https://station.invalid"}},
				{ID: 2, ChannelConfig: model.ChannelConfig{Name: "local-on", BaseURL: "https://station.invalid", OMPHistoryCompatibility: true}},
			}
			if err := db.GetDB().Create(&local).Error; err != nil {
				t.Fatal(err)
			}
			dump := &model.DBDump{
				Version: dbDumpVersion,
				Channels: []model.Channel{
					{ID: 1, ChannelConfig: model.ChannelConfig{Name: "backup-conflict", BaseURL: "https://backup.invalid"}},
					{ID: 3, ChannelConfig: model.ChannelConfig{Name: "new-from-backup", BaseURL: "https://station.invalid"}},
					{ID: 4, ChannelConfig: model.ChannelConfig{Name: "new-explicit-on", BaseURL: "https://station.invalid", OMPHistoryCompatibility: true}},
				},
				Settings: []model.Setting{{Key: model.SettingKeyModelFilter, Value: "kept"}},
			}
			if value != "" {
				dump.Settings = append(dump.Settings, model.Setting{Key: "omp_history_compatibility", Value: value})
			}

			for round := range 2 {
				if _, err := DBImportIncremental(ctx, dump); err != nil {
					t.Fatal(err)
				}
				var stored []model.Channel
				if err := db.GetDB().Order("id").Find(&stored).Error; err != nil {
					t.Fatal(err)
				}
				if len(stored) != 4 || stored[0].Name != "local-off" || stored[0].OMPHistoryCompatibility ||
					!stored[1].OMPHistoryCompatibility || stored[2].OMPHistoryCompatibility != (value == "true") ||
					!stored[3].OMPHistoryCompatibility {
					t.Fatalf("round %d imported unexpected channel configuration: %+v", round, stored)
				}
				var count int64
				if err := db.GetDB().Model(&model.Setting{}).Where("key = ?", "omp_history_compatibility").Count(&count).Error; err != nil {
					t.Fatal(err)
				}
				if count != 0 {
					t.Fatalf("round %d resurrected legacy setting", round)
				}
			}
			var setting model.Setting
			if err := db.GetDB().Where("key = ?", model.SettingKeyModelFilter).First(&setting).Error; err != nil {
				t.Fatal(err)
			}
			if setting.Value != "kept" {
				t.Fatalf("unrelated backup setting changed: %+v", setting)
			}
			for _, setting := range dump.Settings {
				if setting.Key == "omp_history_compatibility" {
					t.Fatal("legacy setting was not consumed from the dump")
				}
			}
		})
	}
}
