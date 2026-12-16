package model

import "encoding/json"

// 本文件定义模型监控的测活历史: 一张落库的样本表, 加一个给界面用的汇总/结果条形状。
//
// 为什么要另存一份: 请求日志只保留最近 50 条且全在进程内(见 relay.state), 网关一重启就没了;
// 而卡片上要回答的是"最近 24 小时通不通、多快", 那必须跨重启地留住样本。
// 样本只回答展示问题, 不参与选路与额度, 因此与 route.Probes 那份实时结论完全分开:
// 一份是"此刻通不通", 一份是"这 24 小时怎么样", 两者各管一段。

// ScheduledProbeHistoryWindowMS 是历史样本保留的时间跨度: 24 小时。
// 卡片上的成功率与平均延迟都按这个窗口算, 库里也只留这么久 —— 再长的历史没有展示出口,
// 留着只会让表随运行时长无限增长。
const ScheduledProbeHistoryWindowMS int64 = 24 * 60 * 60 * 1000

// ScheduledProbeSampleLimit 是结果条的格子数, 也是下发给界面的样本条长度。
//
// 取最近 48 次结论, 不是等间隔的时间桶; 只截结果条, 24 小时汇总仍按库里窗口内全部样本计算。
// 界面没有逐条全量历史的展示出口, 多发只会撑大响应。
const ScheduledProbeSampleLimit = 48

// ScheduledProbeSamplesPerGrant 是单条授权在库里最多保留的样本数。
//
// 2048 条能容纳最短定时间隔(1 分钟)的一整天 1440 条, 并给手动测活留出余量。
// 多条任务共用授权或密集手动测活仍可能超量; 此时只保留最新 2048 条,
// 24 小时汇总也只计算保留下来的样本。这是防止单条授权无限膨胀的安全上限, 不是展示条数。
const ScheduledProbeSamplesPerGrant = 2048

// ScheduledProbeSampleMessageLimit 是落库前对失败原因保留的字符数(按 rune 计)。
// 上游的报错正文可能很长(整页 HTML), 而界面上只有一个悬停提示在用这段文字;
// 截断在这里做, 界面拿到的就是可直接显示的长度, 不必再各自截一次。
const ScheduledProbeSampleMessageLimit = 240

// ScheduledProbeSample 是一次测活的历史样本, 每条结论一行。
//
// 按授权主键索引而不是按任务: 同一条授权可以被多条任务监控, 历史属于"这条通道",
// 不属于哪一条任务 —— 按任务存会在任务删掉时把有用的历史一并抹掉。
type ScheduledProbeSample struct {
	ID      int `gorm:"primaryKey;index:idx_scheduled_probe_sample_grant_time,priority:3"`
	GrantID int `gorm:"not null;index:idx_scheduled_probe_sample_grant_time,priority:1"` // 渠道授权主键。
	// ProbedAt 是结论产生的时刻(Unix 毫秒), 与 ProbeResult.ProbedAt 同源。
	// 与 GrantID 组成联合索引: 读最近样本与按条数裁剪走这一条; 独立时间索引用于全表过期删除。
	ProbedAt  int64  `gorm:"not null;index:idx_scheduled_probe_sample_grant_time,priority:2;index:idx_scheduled_probe_sample_time"`
	OK        bool   `gorm:"not null"`                  // 这一发是否调通。
	LatencyMS int64  `gorm:"not null"`                  // 从发起到收到有效响应的耗时毫秒数。
	Message   string `gorm:"not null;default:''"`       // 失败原因; 成功时为空, 已按 ScheduledProbeSampleMessageLimit 截断。
}

// TableName 固定表名, 不随结构体重命名而漂移。
func (ScheduledProbeSample) TableName() string { return "scheduled_probe_samples" }

// ScheduledProbePoint 是结果条上的一格, 也是界面悬停提示的全部素材。
//
// 与 ScheduledProbeSample 分开: 样本行带着库里的主键与索引细节, 而界面只需要"什么时候、通没通、多快、为什么"。
type ScheduledProbePoint struct {
	ProbedAt int64  `json:"probed_at"`  // 结论产生时间, Unix 毫秒。
	OK       bool   `json:"ok"`         // 这一发是否调通。
	LatencyMS int64 `json:"latency_ms"` // 耗时毫秒数。
	Message  string `json:"message"`    // 失败原因; 成功时为空。
}

// ScheduledProbeHistory 是一条授权最近 24 小时的汇总加最近若干次结论。
//
// 汇总是服务端算好的而不是把全量样本丢给界面自己算: 24 小时的样本可以上千条,
// 而下发体积只该跟结果条一样长。
type ScheduledProbeHistory struct {
	Total        int                  `json:"total"`         // 窗口内的样本数; 0 表示这 24 小时没测过。
	Success      int                  `json:"success"`       // 其中调通的条数。
	// SuccessRate 是窗口内的成功率(0-1), Total 为 0 时为 0。
	// 下发比例而不是百分数: 界面要按它配色(≥90% 绿、≥50% 黄), 换算口径只该在前端一处。
	SuccessRate  float64              `json:"success_rate"`
	// AvgLatencyMS 是窗口内**成功**样本的平均耗时。
	// 失败样本的耗时是"多久之后报错", 把它算进"多快"会让一条 401 把平均延迟拉得很快 ——
	// 与渠道统计里"只对成功请求计时"同一口径。
	AvgLatencyMS int64                `json:"avg_latency_ms"`
	Points       []ScheduledProbePoint `json:"points"` // 最近的样本, 旧的在前、最新的在右(结果条直接按序画)。
}

// MarshalJSON 让没测过的授权把 Points 发成 `[]` 而不是 null:
// 卡片直接对 points 取长度与切片, null 会让整页渲染中断(与出口页列表字段同一约定)。
func (h ScheduledProbeHistory) MarshalJSON() ([]byte, error) {
	type plain ScheduledProbeHistory
	if h.Points == nil {
		h.Points = []ScheduledProbePoint{}
	}
	return json.Marshal(plain(h))
}