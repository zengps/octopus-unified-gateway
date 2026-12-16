package model

import (
	"encoding/json"
	"strings"
	"testing"
)

// 没测过的授权也必须把结果条发成数组: 卡片直接对 points 取长度, null 会让整页渲染中断。
func TestScheduledProbeHistoryMarshalsEmptyPoints(t *testing.T) {
	raw, err := json.Marshal(ScheduledProbeRow{History: ScheduledProbeHistory{}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	body := string(raw)
	if strings.Contains(body, `"points":null`) || !strings.Contains(body, `"points":[]`) {
		t.Fatalf("points should marshal as [], got %s", body)
	}
	var back struct {
		History struct {
			Points []ScheduledProbePoint `json:"points"`
		} `json:"history"`
	}
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if back.History.Points == nil || len(back.History.Points) != 0 {
		t.Fatalf("round trip should give an empty slice, got %#v", back.History.Points)
	}
}
