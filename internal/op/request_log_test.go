package op

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
)

func setupRequestLogTest(t *testing.T) context.Context {
	t.Helper()
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "request-log.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		StopRequestLogWriter()
		_ = RequestLogFlush(context.Background())
		_ = db.Close()
	})
	return context.Background()
}

func requestLogRow(id uint64, finished time.Time) model.RequestLog {
	return model.RequestLog{ID: id, StartedAt: finished.Add(-time.Second), FinishedAt: finished, Payload: `{"id":0}`}
}

func requestLogIDs(t *testing.T, ctx context.Context, before uint64, limit int) []uint64 {
	t.Helper()
	rows, err := RequestLogList(ctx, before, limit)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]uint64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	return ids
}

// 清空之前已结束、还在队列或待写批次里的行属于被清空的历史, 不能在下一次攒批时被写回去;
// 清空之后结束的请求照常落库。
func TestRequestLogClearDropsRowsQueuedBeforeIt(t *testing.T) {
	ctx := setupRequestLogTest(t)
	now := time.Now()
	if err := persistRequestLogs(ctx, []model.RequestLog{requestLogRow(1, now)}); err != nil {
		t.Fatal(err)
	}
	StartRequestLogWriter()
	RequestLogAppend(requestLogRow(2, now))
	RequestLogAppend(requestLogRow(3, now))
	if err := RequestLogClear(ctx); err != nil {
		t.Fatal(err)
	}
	RequestLogAppend(requestLogRow(4, now))
	StopRequestLogWriter() // 退出前写完手上的批次。

	if got := requestLogIDs(t, ctx, 0, 10); len(got) != 1 || got[0] != 4 {
		t.Fatalf("rows after clear = %v, want only [4]", got)
	}
}

func TestRequestLogPruneKeepsSixtyTwoDays(t *testing.T) {
	ctx := setupRequestLogTest(t)
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.Local)
	cutoff := now.AddDate(0, 0, -model.RequestLogRetentionDays)
	rows := []model.RequestLog{
		requestLogRow(1, cutoff.Add(-time.Minute)), // 超出保留期。
		requestLogRow(2, cutoff.Add(time.Minute)),  // 刚在保留期内。
		requestLogRow(3, now),
	}
	if err := persistRequestLogs(ctx, rows); err != nil {
		t.Fatal(err)
	}
	if err := RequestLogPrune(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := requestLogIDs(t, ctx, 0, 10); len(got) != 2 || got[0] != 3 || got[1] != 2 {
		t.Fatalf("rows after prune = %v, want [3 2]", got)
	}
}

// 翻页按 ID 倒序、before 不含自身: 相邻两页既不重复也不漏行; 最大 ID 供重启后接上自增序号。
func TestRequestLogPagesHaveNoGapsAndMaxIDResumes(t *testing.T) {
	ctx := setupRequestLogTest(t)
	if id, err := RequestLogMaxID(ctx); err != nil || id != 0 {
		t.Fatalf("empty table max id = %d, err = %v", id, err)
	}
	now := time.Now()
	rows := make([]model.RequestLog, 0, 5)
	for id := uint64(1); id <= 5; id++ {
		rows = append(rows, requestLogRow(id, now))
	}
	if err := persistRequestLogs(ctx, rows); err != nil {
		t.Fatal(err)
	}

	first := requestLogIDs(t, ctx, 0, 2)
	second := requestLogIDs(t, ctx, first[len(first)-1], 2)
	third := requestLogIDs(t, ctx, second[len(second)-1], 2)
	got := append(append(first, second...), third...)
	want := []uint64{5, 4, 3, 2, 1}
	if len(got) != len(want) {
		t.Fatalf("pages = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("pages = %v, want %v", got, want)
		}
	}
	if id, err := RequestLogMaxID(ctx); err != nil || id != 5 {
		t.Fatalf("max id = %d, err = %v, want 5", id, err)
	}
}
