package migrate

import (
	"fmt"

	"gorm.io/gorm"
)

func init() {
	RegisterAfterAutoMigration(Migration{
		Version: 15,
		Up:      migrateOMPHistoryCompatibility,
	})
}

// ompHistoryLegacySetting 只描述迁移要消费的旧设置, 不依赖仍在演进的 model 包。
type ompHistoryLegacySetting struct {
	Key   string `gorm:"primaryKey"`
	Value string
}

func (ompHistoryLegacySetting) TableName() string { return "settings" }

// migrateOMPHistoryCompatibility 把旧全局开关搬到所有既有渠道, 随后删除旧设置。
// 新列由 AutoMigrate 建出并默认 false; 只有旧值恰为 true 才启用既有渠道。
// 更新与删键在同一事务里完成, 删键后重跑不会再改渠道或影响后来新增的渠道。
func migrateOMPHistoryCompatibility(db *gorm.DB) error {
	if db == nil {
		return fmt.Errorf("db is nil")
	}
	if !db.Migrator().HasTable("settings") {
		return nil
	}

	return db.Transaction(func(tx *gorm.DB) error {
		var setting ompHistoryLegacySetting
		result := tx.Where(&ompHistoryLegacySetting{Key: "omp_history_compatibility"}).Find(&setting)
		if result.Error != nil {
			return fmt.Errorf("failed to read legacy omp history setting: %w", result.Error)
		}
		if result.RowsAffected == 0 {
			return nil
		}
		if setting.Value == "true" && tx.Migrator().HasTable("channels") {
			if err := tx.Table("channels").Where("1 = 1").Update("omp_history_compatibility", true).Error; err != nil {
				return fmt.Errorf("failed to migrate omp history compatibility to channels: %w", err)
			}
		}
		if err := tx.Where(&ompHistoryLegacySetting{Key: setting.Key}).Delete(&ompHistoryLegacySetting{}).Error; err != nil {
			return fmt.Errorf("failed to delete legacy omp history setting: %w", err)
		}
		return nil
	})
}
