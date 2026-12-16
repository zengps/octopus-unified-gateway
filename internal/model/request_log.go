package model

import "time"

// 本文件定义落库的请求日志: 只存展示用的元数据, 不存请求与响应正文。
//
// 为什么要把元数据分开存: 进程内的日志窗口只留最近几十条, 关掉网关就全没了,
// 而日志页需要按时间往回翻 —— 那必须有跨重启的存储。正文是真正占空间的部分,
// 只有"刚才这条请求到底发了什么"这种临时需求, 因此正文留在内存里单独过期(见 relay.logStore)。

// RequestLogRetentionDays 是请求日志的保留天数。
//
// 62 天与统计按日明细同一口径: 两个月的窗口足够跨月对比, 更早的请求没有展示出口,
// 留着只会让表随运行时长无限增长。
const RequestLogRetentionDays = 62

// RequestLog 是一条已结束请求的元数据快照。
//
// 除主键与两个时间列外, 其余元数据整体存成 RequestState 的 JSON: 历史卡片与实时卡片
// 用的是同一份形状, 逐列映射会在 RequestState 增删字段时悄悄漂移, 而这里存的就是界面拿到的那份。
// 单独列出 StartedAt 与 FinishedAt 是因为它们要进索引: 分页按主键倒序(主键即时间序),
// 保留期按结束时间裁剪, 两者都不该去解析 JSON。
type RequestLog struct {
	ID         uint64    `gorm:"primaryKey;autoIncrement:false"`              // 进程内请求 ID, 启动时接上库里最大值, 因而跨重启唯一。
	StartedAt  time.Time `gorm:"not null;index:idx_request_logs_started_at"`  // 请求到达时间, 与快照里的 started_at 同源。
	FinishedAt time.Time `gorm:"not null;index:idx_request_logs_finished_at"` // 请求结束时间, 保留期按此列裁剪。
	Payload    string    `gorm:"not null;type:text"`                          // RequestState 的 JSON 快照; 正文不在其中。
}

// TableName 固定表名, 不随结构体重命名而漂移。
func (RequestLog) TableName() string { return "request_logs" }