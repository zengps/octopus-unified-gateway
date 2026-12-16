package op

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"gorm.io/gorm"
)

// ScheduledProbeHistoryAppend 记录样本, 按当前时钟清掉所有授权的过期数据, 再限制该授权的条数。
// 历史是展示旁路; 错误交给调用方记录, 不改变实际测活结论。
func ScheduledProbeHistoryAppend(grantID int, point model.ScheduledProbePoint) error {
	conn := db.GetDB()
	if conn == nil {
		return fmt.Errorf("append scheduled probe sample: database is not initialized")
	}
	sample := model.ScheduledProbeSample{
		GrantID:   grantID,
		ProbedAt:  point.ProbedAt,
		OK:        point.OK,
		LatencyMS: point.LatencyMS,
		Message:   truncateScheduledProbeMessage(point.Message),
	}
	if err := conn.Create(&sample).Error; err != nil {
		return fmt.Errorf("append scheduled probe sample: %w", err)
	}
	if err := conn.Where("probed_at <= ?", time.Now().UnixMilli()-model.ScheduledProbeHistoryWindowMS).
		Delete(&model.ScheduledProbeSample{}).Error; err != nil {
		return fmt.Errorf("prune expired scheduled probe samples: %w", err)
	}
	return pruneScheduledProbeHistory(conn, grantID)
}

// ScheduledProbeHistories 用分组汇总加批量有界查询读取历史, 每个授权最多加载 48 个点。
// now 固定窗口边界; 无样本的授权返回 points: [], 查询失败则保留已读汇总并返回错误。
func ScheduledProbeHistories(grantIDs []int, now int64) (map[int]model.ScheduledProbeHistory, error) {
	histories := make(map[int]model.ScheduledProbeHistory, len(grantIDs))
	ids := make([]int, 0, len(grantIDs))
	for _, grantID := range grantIDs {
		if _, exists := histories[grantID]; exists {
			continue
		}
		ids = append(ids, grantID)
		histories[grantID] = model.ScheduledProbeHistory{Points: []model.ScheduledProbePoint{}}
	}
	if len(ids) == 0 {
		return histories, nil
	}
	conn := db.GetDB()
	if conn == nil {
		return histories, fmt.Errorf("load scheduled probe histories: database is not initialized")
	}
	cutoff := now - model.ScheduledProbeHistoryWindowMS
	var totals []struct {
		GrantID    int
		Total      int
		Success    int
		LatencySum int64
	}
	if err := conn.Model(&model.ScheduledProbeSample{}).
		Select("grant_id, COUNT(*) AS total, SUM(CASE WHEN ok THEN 1 ELSE 0 END) AS success, SUM(CASE WHEN ok THEN latency_ms ELSE 0 END) AS latency_sum").
		Where("grant_id IN ? AND probed_at > ?", ids, cutoff).
		Group("grant_id").Scan(&totals).Error; err != nil {
		return histories, fmt.Errorf("summarize scheduled probe histories: %w", err)
	}
	var query strings.Builder
	args := make([]any, 0, len(totals)*3)
	for _, total := range totals {
		history := histories[total.GrantID]
		history.Total, history.Success = total.Total, total.Success
		if total.Total > 0 {
			history.SuccessRate = float64(total.Success) / float64(total.Total)
		}
		if total.Success > 0 {
			history.AvgLatencyMS = total.LatencySum / int64(total.Success)
		}
		histories[total.GrantID] = history
		if query.Len() > 0 {
			query.WriteString(" UNION ALL ")
		}
		// 每个子查询按 grant/time 索引取最近 48 行, UNION 避免逐卡片往返数据库。
		query.WriteString("SELECT id, grant_id, probed_at, ok, latency_ms, message FROM (SELECT id, grant_id, probed_at, ok, latency_ms, message FROM scheduled_probe_samples WHERE grant_id = ? AND probed_at > ? ORDER BY probed_at DESC, id DESC LIMIT ?) AS recent_points")
		args = append(args, total.GrantID, cutoff, model.ScheduledProbeSampleLimit)
	}
	if len(totals) == 0 {
		return histories, nil
	}
	query.WriteString(" ORDER BY grant_id ASC, probed_at DESC, id DESC")
	var samples []model.ScheduledProbeSample
	if err := conn.Raw(query.String(), args...).Scan(&samples).Error; err != nil {
		return histories, fmt.Errorf("load scheduled probe history points: %w", err)
	}
	for _, sample := range samples {
		history := histories[sample.GrantID]
		history.Points = append(history.Points, model.ScheduledProbePoint{
			ProbedAt:  sample.ProbedAt,
			OK:        sample.OK,
			LatencyMS: sample.LatencyMS,
			Message:   sample.Message,
		})
		histories[sample.GrantID] = history
	}
	for grantID, history := range histories {
		for left, right := 0, len(history.Points)-1; left < right; left, right = left+1, right-1 {
			history.Points[left], history.Points[right] = history.Points[right], history.Points[left]
		}
		histories[grantID] = history
	}
	return histories, nil
}

// ScheduledProbeHistoryPrune 补清停机期间过期的样本; 运行期间每次写入也做全局时间清理。
func ScheduledProbeHistoryPrune(ctx context.Context) error {
	conn := db.GetDB()
	if conn == nil {
		return fmt.Errorf("prune scheduled probe samples: database is not initialized")
	}
	cutoff := time.Now().UnixMilli() - model.ScheduledProbeHistoryWindowMS
	if err := conn.WithContext(ctx).
		Where("probed_at <= ?", cutoff).
		Delete(&model.ScheduledProbeSample{}).Error; err != nil {
		return fmt.Errorf("prune scheduled probe samples: %w", err)
	}
	return nil
}

// pruneScheduledProbeHistory 只读最新保留区间的边界, 删除更早的样本, 不把整条授权历史搬进内存。
func pruneScheduledProbeHistory(conn *gorm.DB, grantID int) error {
	var boundary model.ScheduledProbeSample
	err := conn.Select("id, probed_at").Where("grant_id = ?", grantID).
		Order("probed_at desc, id desc").Offset(model.ScheduledProbeSamplesPerGrant - 1).
		Limit(1).Take(&boundary).Error
	if err == gorm.ErrRecordNotFound {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load scheduled probe retention boundary: %w", err)
	}
	if err := conn.Where("grant_id = ? AND (probed_at < ? OR (probed_at = ? AND id < ?))",
		grantID, boundary.ProbedAt, boundary.ProbedAt, boundary.ID).
		Delete(&model.ScheduledProbeSample{}).Error; err != nil {
		return fmt.Errorf("prune excess scheduled probe samples: %w", err)
	}
	return nil
}

// truncateScheduledProbeMessage 按 rune 截断失败原因, 避免整页 HTML 被写进历史表。
func truncateScheduledProbeMessage(message string) string {
	runes := []rune(message)
	if len(runes) <= model.ScheduledProbeSampleMessageLimit {
		return message
	}
	return string(runes[:model.ScheduledProbeSampleMessageLimit]) + "…"
}
