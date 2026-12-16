package op

import (
	"sort"
	"sync"
	"time"

	"github.com/bestruirui/octopus/internal/model"
)

// channelRuntimeState 保存转发链路的进程内运行态: 在途调用数与健康格。
// 只放在内存里: 两者都是"此刻"的观测, 重启之后归零比从库里读一份过期快照更诚实;
// 需要跨重启的累计统计另有一套落库的 StatsMetrics, 两者不混在一起。
type channelRuntimeState struct {
	mu              sync.Mutex
	channelInFlight map[int]int                 // 渠道主键 → 在途上游调用数, 归零即删除。
	keyInFlight     map[int]int                 // 凭据主键 → 在途上游调用数, 归零即删除。
	health          map[int][]channelHealthSlot // 渠道主键 → 最近若干个时间段桶, 旧的在前。
}

// channelHealthSlot 是一个时间段桶的累加器; 平均首字与吞吐按桶内样本现算, 不存均值,
// 免得"先有 1 个样本再乘权重"这类增量均值的精度损失。
type channelHealthSlot struct {
	start             int64 // 桶起点, Unix 毫秒。
	total             int   // 该时间段内已有结论的上游调用数。
	success           int   // 其中成功数。
	firstTokenSumMS   int64 // 成功请求的首字耗时合计。
	firstTokenSamples int   // 带计时样本的成功请求数。
	outputTokens      int64 // 成功请求的输出 Token 合计。
	generationMS      int64 // 成功请求"首字之后到收完"的耗时合计, 吞吐的分母。
}

// channelHealthSlotCount 是健康条上格子的数量, 与前端 12 根柱子一一对应。
const channelHealthSlotCount = 12

// channelHealthSlotDuration 是每格覆盖的时长: 12 格 × 5 分钟 = 最近一小时, 与 AxonHub 的健康条同一口径。
// 一分钟一格太密(请求少时几乎全是空格), 一小时一格又太粗(刚过去的故障看不出是哪一段)。
const channelHealthSlotDuration = 5 * time.Minute

const channelHealthSlotMS = int64(channelHealthSlotDuration / time.Millisecond)

var channelRuntime = channelRuntimeState{
	channelInFlight: make(map[int]int),
	keyInFlight:     make(map[int]int),
	health:          make(map[int][]channelHealthSlot),
}

// ChannelInFlightEnter 登记一次即将发往上游的调用, 返回幂等的归还函数。
// 调用方在真正发起请求之前登记, 本轮结束(完成、失败或被取消)时归还;
// 返回值可以重复调用, 只减一次 —— 正常收尾与上下文取消两条路都会走到它。
func ChannelInFlightEnter(channelID, keyID int) func() {
	channelRuntime.mu.Lock()
	channelRuntime.channelInFlight[channelID]++
	channelRuntime.keyInFlight[keyID]++
	channelRuntime.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			channelRuntime.mu.Lock()
			defer channelRuntime.mu.Unlock()

			decrementInFlight(channelRuntime.channelInFlight, channelID)
			decrementInFlight(channelRuntime.keyInFlight, keyID)
		})
	}
}

// decrementInFlight 把计数减一, 归零即删除: 空闲渠道不该在表里留一行零。
func decrementInFlight(counts map[int]int, id int) {
	switch counts[id] {
	case 0, 1:
		delete(counts, id)
	default:
		counts[id]--
	}
}

// recordChannelHealth 把一轮已有结论的上游调用记进它所在的那一格。
// 由 ChannelStatsUpdate 调用: 那一处恰好是"本轮上游调用已有结论"的唯一收敛点,
// 成功与失败各走一次, 客户端取消则哪次都不走 —— 取消不是上游的表现, 不该算进健康度。
// 测活与转发同样经过这里: 两者都是真实、计费的上游请求, 健康条没有理由把它们分开算。
func recordChannelHealth(channelID int, metrics model.StatsMetrics) {
	start := time.Now().UnixMilli() / channelHealthSlotMS * channelHealthSlotMS

	channelRuntime.mu.Lock()
	defer channelRuntime.mu.Unlock()

	slots := channelRuntime.health[channelID]
	// 时钟回拨或跨格时, 末尾的桶与当前格对不上: 只有"同一格"才累加, 否则新开一格。
	if len(slots) > 0 && slots[len(slots)-1].start == start {
		slots[len(slots)-1].add(metrics)
		channelRuntime.health[channelID] = slots
		return
	}
	if len(slots) > 0 && slots[len(slots)-1].start > start {
		return
	}
	slot := channelHealthSlot{start: start}
	slot.add(metrics)
	slots = append(slots, slot)
	if len(slots) > channelHealthSlotCount {
		slots = slots[len(slots)-channelHealthSlotCount:]
	}
	channelRuntime.health[channelID] = slots
}

// add 把一轮结果累加到格子里; 首字与吞吐都只统计确有样本的成功请求。
// 吞吐的分母与 AxonHub 一致: 流式取"总耗时 - 首字耗时", 非流式没有首字可减, 取总耗时。
func (s *channelHealthSlot) add(metrics model.StatsMetrics) {
	s.total++
	s.success += int(metrics.RequestSuccess)
	if metrics.RequestSuccess == 0 {
		return
	}
	if metrics.TimedRequests > 0 {
		s.firstTokenSumMS += metrics.FirstTokenTime
		s.firstTokenSamples += int(metrics.TimedRequests)
		generation := metrics.TotalTime - metrics.FirstTokenTime
		if generation <= 0 {
			generation = metrics.TotalTime
		}
		if generation > 0 {
			s.generationMS += generation
			s.outputTokens += metrics.OutputToken
		}
	}
}

// channelRuntimeView 返回该渠道此刻的在途数, 以及最近 channelHealthSlotCount 格健康数据。
// 返回的格子与时间段严格对齐(缺失的格子补空): 界面按位置画格子, 少一格就会把空白误读成故障。
func channelRuntimeView(channelID int, now time.Time) (int, []model.ChannelHealthPoint) {
	end := now.UnixMilli() / channelHealthSlotMS * channelHealthSlotMS

	channelRuntime.mu.Lock()
	defer channelRuntime.mu.Unlock()

	inFlight := channelRuntime.channelInFlight[channelID]
	slots := channelRuntime.health[channelID]
	byStart := make(map[int64]channelHealthSlot, len(slots))
	for _, slot := range slots {
		byStart[slot.start] = slot
	}
	points := make([]model.ChannelHealthPoint, 0, channelHealthSlotCount)
	for i := channelHealthSlotCount - 1; i >= 0; i-- {
		start := end - int64(i)*channelHealthSlotMS
		point := model.ChannelHealthPoint{Timestamp: start}
		if slot, ok := byStart[start]; ok {
			point.Total = slot.total
			point.Success = slot.success
			if slot.firstTokenSamples > 0 {
				point.AvgFirstTokenMS = slot.firstTokenSumMS / int64(slot.firstTokenSamples)
			}
			if slot.generationMS > 0 {
				point.AvgTokensPerSecond = float64(slot.outputTokens) / (float64(slot.generationMS) / 1000)
			}
		}
		points = append(points, point)
	}
	return inFlight, points
}

// channelKeyInFlight 返回该渠道下各凭据此刻的在途数, 键为凭据主键; 没有在途的凭据不在表里。
func channelKeyInFlight() map[int]int {
	channelRuntime.mu.Lock()
	defer channelRuntime.mu.Unlock()

	counts := make(map[int]int, len(channelRuntime.keyInFlight))
	for keyID, count := range channelRuntime.keyInFlight {
		counts[keyID] = count
	}
	return counts
}

// dropChannelRuntime 丢弃一条渠道及其凭据的运行态, 用于删除渠道。
// 不清理的话, 同名重建的渠道会继承上一条的旧健康格子, 界面上看到的是别人那一格的结果。
func dropChannelRuntime(channelID int, keyIDs []int) {
	channelRuntime.mu.Lock()
	defer channelRuntime.mu.Unlock()

	delete(channelRuntime.channelInFlight, channelID)
	delete(channelRuntime.health, channelID)
	for _, keyID := range keyIDs {
		delete(channelRuntime.keyInFlight, keyID)
	}
}

// fillChannelRuntime 把在途数与健康格补进渠道列表; 累计统计由库内缓存给出, 运行态只在这里拼。
// 两个列表构建函数共用: 首页榜单与渠道列表同一条响应形状, 少填一半字段只会让消费方各写一套兜底。
func fillChannelRuntime(stats []model.ChannelStats, now time.Time) {
	keyInFlight := channelKeyInFlight()
	keysByChannel := make(map[int][]model.ChannelKey, channelCache.Len())
	for _, channelKey := range channelKeyCache.GetAll() {
		keysByChannel[channelKey.ChannelID] = append(keysByChannel[channelKey.ChannelID], channelKey)
	}
	for i := range stats {
		inFlight, health := channelRuntimeView(stats[i].ChannelID, now)
		stats[i].InFlight = inFlight
		stats[i].Health = health
		stats[i].Keys = channelStatsKeys(keysByChannel[stats[i].ChannelID], keyInFlight)
	}
}

// channelStatsKeys 把渠道下的凭据整理成列表项: 按名称定序, 空集合也给空数组。
// 凭据明文不在此列: 这份响应供列表页轮询, 明文只在打开编辑表单时单独取。
func channelStatsKeys(keys []model.ChannelKey, inFlight map[int]int) []model.ChannelStatsKey {
	statsKeys := make([]model.ChannelStatsKey, 0, len(keys))
	for _, channelKey := range keys {
		statsKeys = append(statsKeys, model.ChannelStatsKey{
			Name:               channelKey.Name,
			InFlight:           inFlight[channelKey.ID],
			Enabled:            channelKey.Enabled,
			AutoDisabledReason: channelKey.AutoDisabledReason,
			AutoDisabledAt:     channelKey.AutoDisabledAt,
		})
	}
	sort.Slice(statsKeys, func(i, j int) bool { return statsKeys[i].Name < statsKeys[j].Name })
	return statsKeys
}