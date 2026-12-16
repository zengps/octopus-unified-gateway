package relay

import (
	"testing"
	"time"
)

// resetBodyStore 清空正文仓库并把时钟钉在固定时刻; 返回的指针用来推进时间。
func resetBodyStore(t *testing.T) *time.Time {
	t.Helper()
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	oldNow, oldLimit := nowFunc, bodyTotalLimit
	mu.Lock()
	bodies, bodyOrder, bodyBytes = make(map[uint64]*bodyEntry), nil, 0
	mu.Unlock()
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() {
		nowFunc, bodyTotalLimit = oldNow, oldLimit
		mu.Lock()
		bodies, bodyOrder, bodyBytes = make(map[uint64]*bodyEntry), nil, 0
		mu.Unlock()
	})
	return &now
}

func storeBody(id uint64, request, response string, finished bool) {
	mu.Lock()
	defer mu.Unlock()
	registerBodyLocked(id, request)
	setResponseBodyLocked(id, response)
	if finished {
		finishBodyLocked(id, nowFunc())
	}
}

func TestBodiesExpireThirtyMinutesAfterFinish(t *testing.T) {
	now := resetBodyStore(t)
	storeBody(1, "req-1", "resp-1", true)
	storeBody(2, "req-2", "", false) // 仍在进行: 没有结束时刻, 不会过期。

	*now = now.Add(bodyRetention - time.Second)
	if body, ok := RequestBody(1); !ok || body != "req-1" {
		t.Fatalf("before retention: request body = %q, ok = %v", body, ok)
	}
	if body, ok := ResponseBody(1); !ok || body != "resp-1" {
		t.Fatalf("before retention: response body = %q, ok = %v", body, ok)
	}

	*now = now.Add(time.Second)
	if body, ok := RequestBody(1); ok {
		t.Fatalf("at retention: request body still readable: %q", body)
	}
	if body, ok := ResponseBody(1); ok {
		t.Fatalf("at retention: response body still readable: %q", body)
	}

	*now = now.Add(24 * time.Hour)
	if body, ok := RequestBody(2); !ok || body != "req-2" {
		t.Fatalf("in-flight request body = %q, ok = %v", body, ok)
	}
	// 尚无响应体与已过期要分得开: 前者是空串且 ok, 界面显示"无内容"而不是"已过期"。
	if body, ok := ResponseBody(2); !ok || body != "" {
		t.Fatalf("in-flight response body = %q, ok = %v", body, ok)
	}
}

func TestBodyCapEvictsOldestFinishedFirst(t *testing.T) {
	now := resetBodyStore(t)
	bodyTotalLimit = 30
	storeBody(9, "inflight", "", false) // 8 字节, 在途: 超限也不挤出。
	storeBody(1, "aaaa", "aaaa", true)  // 8 字节, 最早结束。
	*now = now.Add(time.Second)
	storeBody(2, "bbbb", "bbbb", true) // 合计 24。
	*now = now.Add(time.Second)
	storeBody(3, "cccc", "cccc", true) // 合计 32 > 30: 只挤出最早结束的 1。

	if _, ok := RequestBody(1); ok {
		t.Fatal("oldest finished body survived the cap")
	}
	for _, id := range []uint64{2, 3, 9} {
		if _, ok := RequestBody(id); !ok {
			t.Fatalf("body %d evicted, want only the oldest finished body evicted", id)
		}
	}
	mu.Lock()
	total := bodyBytes
	mu.Unlock()
	if total != 24 {
		t.Fatalf("body bytes = %d, want 24 after evicting one 8-byte entry", total)
	}
}
