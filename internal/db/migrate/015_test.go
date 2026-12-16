package migrate

import (
	"testing"

	"gorm.io/gorm"
)

// ompHistoryChannelRow 固定迁移所需的新列, 不让后续渠道模型改动影响这次升级的契约。
type ompHistoryChannelRow struct {
	ID                      int  `gorm:"primaryKey"`
	OMPHistoryCompatibility bool `gorm:"not null;default:false"`
}

func (ompHistoryChannelRow) TableName() string { return "channels" }

func createOMPHistorySchema(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.AutoMigrate(&ompHistoryChannelRow{}, &ompHistoryLegacySetting{}); err != nil {
		t.Fatal(err)
	}
}

func assertNoLegacyOMPHistorySetting(t *testing.T, db *gorm.DB) {
	t.Helper()
	var count int64
	if err := db.Model(&ompHistoryLegacySetting{}).Where("key = ?", "omp_history_compatibility").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("legacy setting remains: %d rows", count)
	}
}

func TestMigrateOMPHistoryCompatibilityTrue(t *testing.T) {
	db := openTestSQLite(t)
	createOMPHistorySchema(t, db)
	rows := []ompHistoryChannelRow{{ID: 1}, {ID: 2}}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	settings := []ompHistoryLegacySetting{
		{Key: "omp_history_compatibility", Value: "true"},
		{Key: "model_filter", Value: "kept"},
	}
	if err := db.Create(&settings).Error; err != nil {
		t.Fatal(err)
	}

	if err := migrateOMPHistoryCompatibility(db); err != nil {
		t.Fatal(err)
	}
	var enabled int64
	if err := db.Model(&ompHistoryChannelRow{}).Where("omp_history_compatibility = ?", true).Count(&enabled).Error; err != nil {
		t.Fatal(err)
	}
	if enabled != 2 {
		t.Fatalf("enabled channels = %d, want all 2 existing channels", enabled)
	}
	assertNoLegacyOMPHistorySetting(t, db)
	var kept ompHistoryLegacySetting
	if err := db.Where("key = ?", "model_filter").First(&kept).Error; err != nil {
		t.Fatal(err)
	}
	if kept.Value != "kept" {
		t.Fatalf("unrelated setting changed: %+v", kept)
	}
}

func TestMigrateOMPHistoryCompatibilityFalse(t *testing.T) {
	db := openTestSQLite(t)
	createOMPHistorySchema(t, db)
	rows := []ompHistoryChannelRow{{ID: 1}, {ID: 2, OMPHistoryCompatibility: true}}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&ompHistoryLegacySetting{Key: "omp_history_compatibility", Value: "false"}).Error; err != nil {
		t.Fatal(err)
	}

	if err := migrateOMPHistoryCompatibility(db); err != nil {
		t.Fatal(err)
	}
	var stored []ompHistoryChannelRow
	if err := db.Order("id").Find(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 || stored[0].OMPHistoryCompatibility || !stored[1].OMPHistoryCompatibility {
		t.Fatalf("false legacy setting must not change channel switches: %+v", stored)
	}
	assertNoLegacyOMPHistorySetting(t, db)
}

func TestMigrateOMPHistoryCompatibilityEmptyDatabase(t *testing.T) {
	db := openTestSQLite(t)
	if err := migrateOMPHistoryCompatibility(db); err != nil {
		t.Fatalf("empty database migration: %v", err)
	}
	createOMPHistorySchema(t, db)
	if err := migrateOMPHistoryCompatibility(db); err != nil {
		t.Fatalf("fresh schema migration: %v", err)
	}
	assertNoLegacyOMPHistorySetting(t, db)

	channel := ompHistoryChannelRow{ID: 1}
	if err := db.Create(&channel).Error; err != nil {
		t.Fatal(err)
	}
	var stored ompHistoryChannelRow
	if err := db.First(&stored, channel.ID).Error; err != nil {
		t.Fatal(err)
	}
	if stored.OMPHistoryCompatibility {
		t.Fatal("new channel must default to history compatibility off")
	}
}

func TestMigrateOMPHistoryCompatibilityIdempotent(t *testing.T) {
	db := openTestSQLite(t)
	createOMPHistorySchema(t, db)
	if err := db.Create(&ompHistoryChannelRow{ID: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&ompHistoryLegacySetting{Key: "omp_history_compatibility", Value: "true"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateOMPHistoryCompatibility(db); err != nil {
		t.Fatal(err)
	}
	// 首次迁移后用户关掉旧渠道, 再新建一条默认关闭的渠道; 重跑不应重新启用任一渠道。
	if err := db.Model(&ompHistoryChannelRow{}).Where("id = ?", 1).Update("omp_history_compatibility", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&ompHistoryChannelRow{ID: 2}).Error; err != nil {
		t.Fatal(err)
	}
	if err := migrateOMPHistoryCompatibility(db); err != nil {
		t.Fatal(err)
	}
	var enabled int64
	if err := db.Model(&ompHistoryChannelRow{}).Where("omp_history_compatibility = ?", true).Count(&enabled).Error; err != nil {
		t.Fatal(err)
	}
	if enabled != 0 {
		t.Fatalf("rerun enabled %d channels", enabled)
	}
	assertNoLegacyOMPHistorySetting(t, db)
}
