package relay

import (
	"context"
	"errors"
	"time"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
)

// probeTarget 是一次测活的落点: 发往哪条渠道的哪把凭据与哪个模型, 走哪个协议, 日志记在哪个名下。
type probeTarget struct {
	groupID      int    // 承载这次测活的分组; 模型页测活与模型监控按授权测, 没有分组, 记 0。
	logModel     string // 日志标题里的模型名: 分组成员记分组名(与客户端请求同一口径), 按授权测记上游模型名。
	channel      model.Channel
	channelKey   model.ChannelKey
	channelModel model.ChannelModel
	protocol     model.Protocol // 本次测活实际请求上游的协议。
}

// runProbe 发一次测活并像转发一样留下痕迹, 返回上游响应; 流式时事件流已关闭, 只证明上游开始响应。
//
// 测活打的是真实、计费的上游请求: 每一发都登记一条来源为 probe 的日志(时间, 渠道, 凭据, 模型, 状态,
// 首字/总耗时, 用量, 费用, 错误), 并与转发同一口径计入渠道/凭据/模型统计、在途数与健康格。
// 两样刻意不做: 不跑额度规则 —— 测活只回答"通不通", 停用凭据不该由它顺手完成;
// 也不碰路由状态 —— 结论如何落点(健康分, 冷却, 判定)仍由调用方决定, 与记日志之前完全一致。
func runProbe(ctx context.Context, target probeTarget, outbound transformer.Outbound, request *httpclient.Request, passthrough, streaming bool) (*upstreamResponse, error) {
	entry := probeLogEntry(target, request)
	leaveInFlight := op.ChannelInFlightEnter(target.channel.ID, target.channelKey.ID)
	startedAt := time.Now()
	result, err := sendProbeUpstream(ctx, outbound, target, request, passthrough, streaming)
	// 停在输出上限、还没写出可见内容: 测活额度只够一句问候, 推理模型会把它全花在思考上。
	// 上游已经正常走到终态并计了用量, 链路与模型都在工作, 测活记成功; 转发不受影响, 照样当空回复换成员。
	if errors.Is(err, errOutputLimitBeforeContent) {
		err = nil
		if result == nil {
			result = &upstreamResponse{}
		}
	}
	latency := time.Since(startedAt).Milliseconds()
	leaveInFlight()

	// 调用方取消(关掉了测活页面, 或网关正在退出)不是上游的表现: 与转发同一口径, 只记日志, 不计渠道失败。
	if err != nil && errors.Is(ctx.Err(), context.Canceled) {
		entry.finishRound(err.Error())
		entry.markCanceled(err, "", probeUsage(result))
		return result, err
	}
	metrics := probeMetrics(target, result, latency, err)
	recordProbeStats(target, metrics)

	if err != nil {
		entry.finishRound(err.Error())
		entry.markFailed(err, "", probeUsage(result))
		return result, err
	}
	entry.finishRound("")
	entry.markCommitted(false)
	entry.markSucceeded(probeBody(result), probeUsage(result))
	return result, nil
}

// probeLogEntry 为一次测活登记日志记录。
// 保存的上下文解耦自本次发送: 测活超时是一次真实失败, 若记录跟着超时一起被取消, 就会被定稿成"已取消"。
func probeLogEntry(target probeTarget, request *httpclient.Request) *RequestState {
	entry := newRequestState(context.WithoutCancel(context.Background()), target.logModel, "", target.groupID, target.protocol, string(request.Body), 0, RequestSourceProbe)
	entry.startRound(nil, target.channel.Name+" · "+target.channelKey.Name, target.channelModel.Name, target.protocol)
	return entry
}

// probeUsage 取一次测活可确认的用量; 流式测活在首事件处即关流, 上游通常还没报用量, 留空。
func probeUsage(result *upstreamResponse) *llm.Usage {
	if result == nil {
		return nil
	}
	return result.usage
}

// probeBody 是日志里保留的响应正文; 测活正文很短, 仍截断一次, 免得异常上游把长文写进内存日志。
func probeBody(result *upstreamResponse) string {
	if result == nil {
		return ""
	}
	const limit = 8 << 10
	if len(result.body) > limit {
		return string(result.body[:limit]) + "…"
	}
	return string(result.body)
}

// probeMetrics 是一次测活要计入的统计: 与非流式转发同一记法 —— 一问一答, 首字与总耗时是同一时刻,
// 成功计一个计时样本, 失败只计失败。用量与费用按上游模型的价格换算, 测活是计费请求, 不因它短就免掉。
func probeMetrics(target probeTarget, result *upstreamResponse, latency int64, err error) model.StatsMetrics {
	metrics := usageMetrics(target.channelModel.Name, probeUsage(result))
	metrics.WaitTime = latency
	if err != nil {
		metrics.RequestFailed = 1
		return metrics
	}
	metrics.RequestSuccess = 1
	metrics.FirstTokenTime, metrics.TotalTime, metrics.TimedRequests = latency, latency, 1
	return metrics
}

// recordProbeStats 把测活计入渠道、渠道模型与凭据三处, 与转发落在同一批累加器上:
// 累计统计、当日明细、在途计数与五格健康条都由这些入口维护, 测活不该另走一条。
func recordProbeStats(target probeTarget, metrics model.StatsMetrics) {
	_ = op.ChannelStatsUpdate(target.channel.ID, metrics)
	_ = op.ChannelModelStatsUpdate(target.channelModel.ID, metrics)
	_ = op.ChannelKeyStatsUpdate(target.channelKey.ID, metrics)
}

// runProbeBody 与 runProbe 走同一条发送与记录路径, 但把非流式响应的正文带回来, 供智商探针判分。
// 流式时返回 nil 正文: 要拼齐整个事件流才有完整回答, 调用方据此把结论记为"未问出答案"而不是判错。
func runProbeBody(ctx context.Context, target probeTarget, outbound transformer.Outbound, request *httpclient.Request, passthrough, streaming bool) ([]byte, error) {
	result, err := runProbe(ctx, target, outbound, request, passthrough, streaming)
	if err != nil || streaming {
		return nil, err
	}
	return result.body, nil
}

// sendProbeUpstream 按是否同协议透传选择发送路径; 两条路都与转发共用同一份实现, 测的正是转发会走的那条:
// 地址与认证的拼接、渠道参数覆盖, 以及"HTTP 200 但正文是错误终态"的识别都在那里。
func sendProbeUpstream(ctx context.Context, outbound transformer.Outbound, target probeTarget, request *httpclient.Request, passthrough, streaming bool) (*upstreamResponse, error) {
	var (
		result *upstreamResponse
		err    error
	)
	if passthrough {
		result, err = sendPassthrough(ctx, outbound.APIFormat(), request, target.channel, target.channelKey, outbound, streaming, target.channelModel.Name)
	} else {
		result, err = sendConverted(ctx, outbound.APIFormat(), request, target.channel, target.channelKey, outbound, streaming)
	}
	if err != nil || !streaming {
		return result, err
	}
	// 流式测活首事件到手即证上游在正常响应: 关掉事件流并归还独占客户端, 测活不消费后续正文。
	if result.events != nil {
		result.events.Close()
	}
	if result.closeIdle != nil {
		result.closeIdle()
	}
	return result, nil
}