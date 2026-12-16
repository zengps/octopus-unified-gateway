package op

import (
	"testing"
	"time"

	"github.com/bestruirui/octopus/internal/model"
)

// TestChannelRuntimeViewBuckets 固定健康条的形状: 12 格五分钟 = 最近一小时, 按五分钟对齐,
// 最旧的在最左, 当前一格在最右; 没有请求的格子补空, 有请求的格子给出成功数、平均首字与吞吐。
func TestChannelRuntimeViewBuckets(t *testing.T) {
	const channelID = 987654
	t.Cleanup(func() { dropChannelRuntime(channelID, nil) })

	now := time.Date(2026, 10, 30, 12, 7, 31, 0, time.Local)
	current := now.UnixMilli() / channelHealthSlotMS * channelHealthSlotMS
	channelRuntime.mu.Lock()
	channelRuntime.health[channelID] = []channelHealthSlot{
		// 已滑出一小时窗口的旧格子: 视图里不该再出现。
		{start: current - 12*channelHealthSlotMS, total: 9, success: 9},
		// 十分钟前那一格: 两次请求一次成功, 首字 3 秒, 40 个输出 Token 用了 2 秒生成。
		{start: current - 2*channelHealthSlotMS, total: 2, success: 1, firstTokenSumMS: 3000, firstTokenSamples: 1, outputTokens: 40, generationMS: 2000},
	}
	channelRuntime.mu.Unlock()

	_, points := channelRuntimeView(channelID, now)
	if len(points) != channelHealthSlotCount || channelHealthSlotCount != 12 {
		t.Fatalf("got %d points, want 12", len(points))
	}
	if points[len(points)-1].Timestamp != current {
		t.Fatalf("newest bucket starts at %d, want the current 5-minute bucket %d", points[len(points)-1].Timestamp, current)
	}
	for i := 1; i < len(points); i++ {
		if step := points[i].Timestamp - points[i-1].Timestamp; step != int64(5*time.Minute/time.Millisecond) {
			t.Fatalf("buckets %d→%d are %d ms apart, want 5 minutes oldest first", i-1, i, step)
		}
	}
	for i, point := range points {
		if i == 9 {
			continue
		}
		if point.Total != 0 || point.Success != 0 {
			t.Fatalf("bucket %d = %+v, want an empty bucket", i, point)
		}
	}
	tenMinutesAgo := points[9]
	if tenMinutesAgo.Total != 2 || tenMinutesAgo.Success != 1 || tenMinutesAgo.AvgFirstTokenMS != 3000 || tenMinutesAgo.AvgTokensPerSecond != 20 {
		t.Fatalf("bucket ten minutes ago = %+v", tenMinutesAgo)
	}
}

// TestChannelHealthSlotThroughput 吞吐与 AxonHub 同一口径: 流式按首字之后的生成时长算, 非流式按总耗时算;
// 失败请求只计入总数, 不贡献首字与吞吐样本。
func TestChannelHealthSlotThroughput(t *testing.T) {
	var slot channelHealthSlot
	// 流式: 首字 1 秒, 总 3 秒, 生成 40 个 Token → 40 / 2s。
	slot.add(model.StatsMetrics{RequestSuccess: 1, TimedRequests: 1, FirstTokenTime: 1000, TotalTime: 3000, OutputToken: 40})
	// 非流式: 首字与总耗时同一时刻(2 秒), 生成 20 个 Token → 按总耗时算。
	slot.add(model.StatsMetrics{RequestSuccess: 1, TimedRequests: 1, FirstTokenTime: 2000, TotalTime: 2000, OutputToken: 20})
	// 失败: 只算一次请求。
	slot.add(model.StatsMetrics{RequestFailed: 1, OutputToken: 999})

	if slot.total != 3 || slot.success != 2 {
		t.Fatalf("total/success = %d/%d, want 3/2", slot.total, slot.success)
	}
	if slot.firstTokenSamples != 2 || slot.firstTokenSumMS != 3000 {
		t.Fatalf("first token samples = %d sum = %d", slot.firstTokenSamples, slot.firstTokenSumMS)
	}
	if slot.outputTokens != 60 || slot.generationMS != 4000 {
		t.Fatalf("throughput inputs = %d tokens over %d ms, want 60 over 4000", slot.outputTokens, slot.generationMS)
	}
}