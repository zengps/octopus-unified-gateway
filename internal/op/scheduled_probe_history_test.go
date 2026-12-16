package op

import (
	"context"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func initProbeHistoryDB(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := db.InitDB("sqlite", path, false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return path
}

func assertHistory(t *testing.T, got model.ScheduledProbeHistory, total, success int, rate float64, latency int64) {
	t.Helper()
	if got.Total != total || got.Success != success || got.AvgLatencyMS != latency {
		t.Fatalf("history = %+v, want total=%d success=%d latency=%d", got, total, success, latency)
	}
	if math.IsNaN(got.SuccessRate) || math.Abs(got.SuccessRate-rate) > 1e-12 {
		t.Fatalf("success rate = %v, want %v", got.SuccessRate, rate)
	}
	if got.Points == nil {
		t.Fatal("points = nil, want an empty array for no samples")
	}
}

func TestScheduledProbeHistoryRoundTrip(t *testing.T) {
	initProbeHistoryDB(t, "probe-history.db")
	now := time.Now().UnixMilli()
	points := []model.ScheduledProbePoint{
		{ProbedAt: now - 30_000, OK: true, LatencyMS: 1200},
		{ProbedAt: now - 20_000, OK: false, LatencyMS: 80_000, Message: "upstream responded 401"},
		{ProbedAt: now - 10_000, OK: true, LatencyMS: 2400},
	}
	for _, p := range points {
		if err := ScheduledProbeHistoryAppend(7, p); err != nil {
			t.Fatal(err)
		}
	}
	if err := ScheduledProbeHistoryAppend(8, model.ScheduledProbePoint{ProbedAt: now - 5_000, OK: true, LatencyMS: 300}); err != nil {
		t.Fatal(err)
	}

	histories, err := ScheduledProbeHistories([]int{7, 8, 9}, now)
	if err != nil {
		t.Fatal(err)
	}
	assertHistory(t, histories[7], 3, 2, 2.0/3.0, 1800)
	assertHistory(t, histories[8], 1, 1, 1, 300)
	assertHistory(t, histories[9], 0, 0, 0, 0)
	if len(histories[9].Points) != 0 {
		t.Fatalf("no-sample points = %+v, want []", histories[9].Points)
	}
	if got := histories[7].Points; len(got) != 3 || got[0].ProbedAt != now-30_000 || got[2].ProbedAt != now-10_000 {
		t.Fatalf("grant 7 points out of order: %+v", got)
	}
	if got := histories[7].Points[1]; got.Message != "upstream responded 401" || got.OK {
		t.Fatalf("grant 7 failure not round-tripped: %+v", got)
	}
}

func TestScheduledProbeHistoriesAggregatesBeyondPointLimit(t *testing.T) {
	initProbeHistoryDB(t, "probe-history-summary.db")
	now := time.Now().UnixMilli()
	rows := make([]model.ScheduledProbeSample, 0, 100)
	for i := range 100 {
		rows = append(rows, model.ScheduledProbeSample{
			GrantID: 5, ProbedAt: now - int64(100-i)*1_000, OK: i%2 == 0, LatencyMS: 100,
		})
	}
	if err := db.GetDB().CreateInBatches(&rows, 100).Error; err != nil {
		t.Fatal(err)
	}

	histories, err := ScheduledProbeHistories([]int{5}, now)
	if err != nil {
		t.Fatal(err)
	}
	got := histories[5]
	assertHistory(t, got, 100, 50, 0.5, 100)
	if len(got.Points) != model.ScheduledProbeSampleLimit {
		t.Fatalf("points = %d, want %d", len(got.Points), model.ScheduledProbeSampleLimit)
	}
	if got.Points[0].ProbedAt != now-int64(model.ScheduledProbeSampleLimit)*1_000 || got.Points[len(got.Points)-1].ProbedAt != now-1_000 {
		t.Fatalf("points oldest/newest = %d/%d", got.Points[0].ProbedAt, got.Points[len(got.Points)-1].ProbedAt)
	}
	for i := 1; i < len(got.Points); i++ {
		if got.Points[i-1].ProbedAt >= got.Points[i].ProbedAt {
			t.Fatalf("points out of order: %+v", got.Points)
		}
	}
}

func TestScheduledProbeHistoriesFailuresKeepZeroLatency(t *testing.T) {
	initProbeHistoryDB(t, "probe-history-failures.db")
	now := time.Now().UnixMilli()
	rows := []model.ScheduledProbeSample{
		{GrantID: 5, ProbedAt: now - 2_000, LatencyMS: 900},
		{GrantID: 5, ProbedAt: now - 1_000, LatencyMS: 950, Message: "401"},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	histories, err := ScheduledProbeHistories([]int{5}, now)
	if err != nil {
		t.Fatal(err)
	}
	assertHistory(t, histories[5], 2, 0, 0, 0)
}

func TestScheduledProbeHistoryPersistsAfterReopen(t *testing.T) {
	path := initProbeHistoryDB(t, "probe-history-reopen.db")
	now := time.Now().UnixMilli()
	if err := ScheduledProbeHistoryAppend(5, model.ScheduledProbePoint{ProbedAt: now - 1_000, OK: true, LatencyMS: 700}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.InitDB("sqlite", path, false); err != nil {
		t.Fatal(err)
	}
	histories, err := ScheduledProbeHistories([]int{5}, now)
	if err != nil {
		t.Fatal(err)
	}
	assertHistory(t, histories[5], 1, 1, 1, 700)
	if got := histories[5].Points; len(got) != 1 || got[0].ProbedAt != now-1_000 || got[0].LatencyMS != 700 || !got[0].OK {
		t.Fatalf("reopened history points = %+v", got)
	}
}

func TestScheduledProbeHistoryAppendPrunesTimeAndCount(t *testing.T) {
	initProbeHistoryDB(t, "probe-history-prune.db")
	now := time.Now().UnixMilli()
	keep := model.ScheduledProbeSamplesPerGrant
	rows := make([]model.ScheduledProbeSample, 0, keep+2)
	rows = append(rows,
		model.ScheduledProbeSample{GrantID: 3, ProbedAt: now - model.ScheduledProbeHistoryWindowMS - 1_000},
		model.ScheduledProbeSample{GrantID: 4, ProbedAt: now - model.ScheduledProbeHistoryWindowMS - 2_000},
	)
	for i := range keep {
		rows = append(rows, model.ScheduledProbeSample{GrantID: 3, ProbedAt: now - int64(keep-i)*1_000, OK: true})
	}
	if err := db.GetDB().CreateInBatches(&rows, 100).Error; err != nil {
		t.Fatal(err)
	}

	if err := ScheduledProbeHistoryAppend(3, model.ScheduledProbePoint{ProbedAt: now, OK: true, LatencyMS: 10}); err != nil {
		t.Fatal(err)
	}

	var grant3Count, grant4Count int64
	if err := db.GetDB().Model(&model.ScheduledProbeSample{}).Where("grant_id = ?", 3).Count(&grant3Count).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.GetDB().Model(&model.ScheduledProbeSample{}).Where("grant_id = ?", 4).Count(&grant4Count).Error; err != nil {
		t.Fatal(err)
	}
	if grant3Count != int64(keep) || grant4Count != 0 {
		t.Fatalf("counts = %d/%d, want %d/0", grant3Count, grant4Count, keep)
	}
	var oldest model.ScheduledProbeSample
	if err := db.GetDB().Where("grant_id = ?", 3).Order("probed_at asc, id asc").First(&oldest).Error; err != nil {
		t.Fatal(err)
	}
	if oldest.ProbedAt != now-int64(keep-1)*1_000 {
		t.Fatalf("oldest kept at %d, want %d", oldest.ProbedAt, now-int64(keep-1)*1_000)
	}
}

func TestScheduledProbeHistoryPruneByStartup(t *testing.T) {
	initProbeHistoryDB(t, "probe-history-startup.db")
	now := time.Now().UnixMilli()
	rows := []model.ScheduledProbeSample{
		{GrantID: 11, ProbedAt: now - model.ScheduledProbeHistoryWindowMS - 1_000, OK: true},
		{GrantID: 12, ProbedAt: now - 1_000, OK: true},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if err := ScheduledProbeHistoryPrune(context.Background()); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.GetDB().Model(&model.ScheduledProbeSample{}).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("samples = %d, want 1", count)
	}
}

// 相同 ProbedAt 用 ID 定序, 保证裁剪与结果条在样本同毫秒时仍确定。
func TestScheduledProbeHistoryRetentionAndPointsOrderTimestampTies(t *testing.T) {
	initProbeHistoryDB(t, "probe-history-ties.db")
	now := time.Now().UnixMilli()
	keep := model.ScheduledProbeSamplesPerGrant
	rows := make([]model.ScheduledProbeSample, 0, keep+1)
	for i := range keep + 1 {
		rows = append(rows, model.ScheduledProbeSample{GrantID: 5, ProbedAt: now - 1_000, OK: true, LatencyMS: int64(i)})
	}
	if err := db.GetDB().CreateInBatches(&rows, 100).Error; err != nil {
		t.Fatal(err)
	}
	if err := pruneScheduledProbeHistory(db.GetDB(), 5); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err := db.GetDB().Model(&model.ScheduledProbeSample{}).Where("grant_id = ?", 5).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != int64(keep) {
		t.Fatalf("tied samples = %d, want %d", count, keep)
	}
	var oldest model.ScheduledProbeSample
	if err := db.GetDB().Where("grant_id = ?", 5).Order("id asc").First(&oldest).Error; err != nil {
		t.Fatal(err)
	}
	if oldest.ID != rows[1].ID {
		t.Fatalf("oldest kept ID = %d, want %d", oldest.ID, rows[1].ID)
	}
	histories, err := ScheduledProbeHistories([]int{5, 5}, now)
	if err != nil {
		t.Fatal(err)
	}
	got := histories[5]
	assertHistory(t, got, keep, keep, 1, int64(keep+1)/2)
	if len(got.Points) != model.ScheduledProbeSampleLimit {
		t.Fatalf("tied points = %d", len(got.Points))
	}
	for i, p := range got.Points {
		if want := int64(keep-model.ScheduledProbeSampleLimit+1+i); p.LatencyMS != want {
			t.Fatalf("tied points[%d].latency = %d, want %d (ID order)", i, p.LatencyMS, want)
		}
	}
}

func TestScheduledProbeHistoryReportsDatabaseFailures(t *testing.T) {
	initProbeHistoryDB(t, "probe-history-errors.db")
	if err := db.GetDB().Migrator().DropTable(&model.ScheduledProbeSample{}); err != nil {
		t.Fatal(err)
	}
	histories, err := ScheduledProbeHistories([]int{5}, time.Now().UnixMilli())
	if err == nil {
		t.Fatal("missing sample table reported as successful no-data")
	}
	if histories[5].Points == nil {
		t.Fatal("error response points must remain []")
	}
	if err := ScheduledProbeHistoryAppend(5, model.ScheduledProbePoint{ProbedAt: time.Now().UnixMilli(), OK: true}); err == nil {
		t.Fatal("missing sample table append reported success")
	}
	if err := ScheduledProbeHistoryPrune(context.Background()); err == nil {
		t.Fatal("missing sample table prune reported success")
	}
	if histories, err := ScheduledProbeHistories(nil, time.Now().UnixMilli()); err != nil || len(histories) != 0 {
		t.Fatalf("empty grant request = %+v, %v", histories, err)
	}
}

func TestScheduledProbeHistoryIndexes(t *testing.T) {
	initProbeHistoryDB(t, "probe-history-indexes.db")
	for _, name := range []string{"idx_scheduled_probe_sample_grant_time", "idx_scheduled_probe_sample_time"} {
		if !db.GetDB().Migrator().HasIndex(&model.ScheduledProbeSample{}, name) {
			t.Fatalf("missing history index %s", name)
		}
	}
}

func TestScheduledProbeHistoriesWindowBoundary(t *testing.T) {
	initProbeHistoryDB(t, "probe-history-window.db")
	now := time.Now().UnixMilli()
	cutoff := now - model.ScheduledProbeHistoryWindowMS
	rows := []model.ScheduledProbeSample{
		{GrantID: 5, ProbedAt: cutoff - 1, OK: false, LatencyMS: 20_000},
		{GrantID: 5, ProbedAt: cutoff, OK: false, LatencyMS: 20_000},
		{GrantID: 5, ProbedAt: cutoff + 1, OK: true, LatencyMS: 100},
		{GrantID: 5, ProbedAt: now, OK: true, LatencyMS: 300},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	histories, err := ScheduledProbeHistories([]int{5}, now)
	if err != nil {
		t.Fatal(err)
	}
	assertHistory(t, histories[5], 2, 2, 1, 200)
	if got := histories[5].Points; len(got) != 2 || got[0].ProbedAt != cutoff+1 || got[1].ProbedAt != now {
		t.Fatalf("window points = %+v", got)
	}
}

func TestScheduledProbeHistoryKeepsFullMinuteIntervalDay(t *testing.T) {
	initProbeHistoryDB(t, "probe-history-minute-day.db")
	if model.ScheduledProbeSamplesPerGrant < 2048 {
		t.Fatalf("retention cap = %d, want at least 2048", model.ScheduledProbeSamplesPerGrant)
	}
	now := time.Now().UnixMilli()
	rows := make([]model.ScheduledProbeSample, 0, 1439)
	for i := 1; i < 1440; i++ {
		rows = append(rows, model.ScheduledProbeSample{GrantID: 5, ProbedAt: now - int64(i)*60_000, OK: true, LatencyMS: 100})
	}
	if err := db.GetDB().CreateInBatches(&rows, 100).Error; err != nil {
		t.Fatal(err)
	}
	if err := ScheduledProbeHistoryAppend(5, model.ScheduledProbePoint{ProbedAt: now, OK: true, LatencyMS: 100}); err != nil {
		t.Fatal(err)
	}
	histories, err := ScheduledProbeHistories([]int{5}, now)
	if err != nil {
		t.Fatal(err)
	}
	assertHistory(t, histories[5], 1440, 1440, 1, 100)
	if len(histories[5].Points) != model.ScheduledProbeSampleLimit {
		t.Fatalf("minute-day points = %d", len(histories[5].Points))
	}
}

func TestTruncateScheduledProbeMessage(t *testing.T) {
	if got := truncateScheduledProbeMessage("401 Unauthorized"); got != "401 Unauthorized" {
		t.Fatalf("short message changed: %q", got)
	}
	long := strings.Repeat("错", model.ScheduledProbeSampleMessageLimit+10)
	got := truncateScheduledProbeMessage(long)
	runes := []rune(got)
	if len(runes) != model.ScheduledProbeSampleMessageLimit+1 || runes[len(runes)-1] != '…' {
		t.Fatalf("truncated runes = %d", len(runes))
	}
}
