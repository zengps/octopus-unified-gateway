package handlers

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
)

// 数据库汇总进入行响应后仍保持前端协议, 不遗漏零值字段或结果条字段。
func TestScheduledProbeRowHistoryJSON(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "probe-history-json.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Now().UnixMilli()
	rows := []model.ScheduledProbeSample{
		{GrantID: 5, ProbedAt: now - 4_000, OK: true, LatencyMS: 1200},
		{GrantID: 5, ProbedAt: now - 3_000, OK: false, LatencyMS: 800, Message: "upstream responded 401 Unauthorized"},
		{GrantID: 5, ProbedAt: now - 2_000, OK: true, LatencyMS: 1800},
		{GrantID: 5, ProbedAt: now - 1_000, OK: true, LatencyMS: 2400},
	}
	if err := db.GetDB().Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	histories, err := op.ScheduledProbeHistories([]int{5}, now)
	if err != nil {
		t.Fatal(err)
	}
	row := model.ScheduledProbeRow{GrantID: 5, History: histories[5]}
	decoded := decodeRow(t, row)

	history, ok := decoded["history"].(map[string]any)
	if !ok {
		t.Fatalf("history 缺失或形状不对: %#v", decoded["history"])
	}
	for key, want := range map[string]any{
		"total":          float64(4),
		"success":        float64(3),
		"success_rate":   0.75,
		"avg_latency_ms": float64(1800),
	} {
		if history[key] != want {
			t.Fatalf("history.%s = %#v, want %#v", key, history[key], want)
		}
	}
	points, ok := history["points"].([]any)
	if !ok || len(points) != 4 {
		t.Fatalf("history.points = %#v, want 4 格", history["points"])
	}
	second, _ := points[1].(map[string]any)
	if second["ok"] != false || second["message"] != "upstream responded 401 Unauthorized" || second["probed_at"] != float64(now-3_000) || second["latency_ms"] != float64(800) {
		t.Fatalf("history.points[1] = %#v", second)
	}
	first, _ := points[0].(map[string]any)
	last, _ := points[3].(map[string]any)
	if first["probed_at"] != float64(now-4_000) || last["probed_at"] != float64(now-1_000) {
		t.Fatalf("JSON points not oldest-first: %#v", points)
	}
}

// 没有样本时 history 仍是一个带全部键的对象, points 是空数组而不是 null:
// 前端按固定形状读数, null 会让"没测过"和"字段丢失"在界面上长得一模一样。
// 空汇总由 op.ScheduledProbeHistories 造出(与列表同一来源), 不是手工拼一个空结构体。
func TestScheduledProbeRowHistoryJSONEmpty(t *testing.T) {
	if err := db.InitDB("sqlite", filepath.Join(t.TempDir(), "probe-history-json.db"), false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	histories, err := op.ScheduledProbeHistories([]int{99}, 1_700_000_000_000)
	if err != nil {
		t.Fatal(err)
	}
	summary := histories[99]

	empty := decodeRow(t, model.ScheduledProbeRow{History: summary})
	history, ok := empty["history"].(map[string]any)
	if !ok {
		t.Fatalf("history 缺失: %#v", empty["history"])
	}
	for _, key := range []string{"total", "success", "success_rate", "avg_latency_ms", "points"} {
		if _, present := history[key]; !present {
			t.Fatalf("history 缺少键 %q: %#v", key, history)
		}
	}
	if points, ok := history["points"].([]any); !ok || len(points) != 0 {
		t.Fatalf("history.points = %#v, want 空数组", history["points"])
	}
}

func decodeRow(t *testing.T, row model.ScheduledProbeRow) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatal(err)
	}
	return decoded
}
