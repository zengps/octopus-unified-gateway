package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/ingress/omp"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/gin-contrib/sse"
	"github.com/gin-gonic/gin"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
	"github.com/tidwall/sjson"
)

// Forward 按客户端协议承载一个请求的完整转发过程: 解析请求, 定位分组, 循环选目标请求上游, 直至提交响应或请求结束。
func Forward(format llm.APIFormat) gin.HandlerFunc {
	// 客户端协议同时定出入站转换器和请求协议位: 后者随请求状态推给界面, 也是每轮选择上游协议的首选。
	var inbound transformer.Inbound
	requestProtocol := model.ProtocolOpenAIChatCompletion
	switch format {
	case llm.APIFormatOpenAIResponse:
		inbound = responses.NewInboundTransformer()
		requestProtocol = model.ProtocolOpenAIResponse
	case llm.APIFormatAnthropicMessage:
		inbound = anthropic.NewInboundTransformer()
		requestProtocol = model.ProtocolAnthropicMessage
	default:
		inbound = openai.NewInboundTransformer()
	}

	return func(c *gin.Context) {
		// 完整读取客户端请求, 正文先登记到请求状态, 后续每轮直接改写为当前目标请求。
		raw, err := httpclient.ReadHTTPRequest(c.Request)
		if err != nil {
			rejectRequest(c, inbound, err)
			return
		}

		// 此处只读取选组和分流所需字段; 完整协议校验由同协议上游或跨协议 pipeline 完成。
		var metadata struct {
			Model     string `json:"model"`  // 客户端请求的分组名称。
			Streaming bool   `json:"stream"` // 客户端是否请求流式响应。
		}
		if err := json.Unmarshal(raw.Body, &metadata); err != nil {
			rejectRequest(c, inbound, err)
			return
		}

		// API Key 限定了模型范围时只放行范围内的模型, 为空表示不限制。
		if allowed, ok := c.Get("supported_models"); ok {
			if names, _ := allowed.([]string); len(names) > 0 && !slices.Contains(names, metadata.Model) {
				rejectRequest(c, inbound, errors.New("model not supported by this api key"))
				return
			}
		}

		// 客户端请求的模型名称即分组名称; 分组不存在说明模型名错误, 等待也不会出现该分组。
		// 分组主键随请求状态一并登记, 界面由此可直接按主键取分组而不必按名称回查。
		group, err := op.GroupGetByName(metadata.Model)
		if err != nil {
			rejectRequest(c, inbound, errors.New("model not found"))
			return
		}

		// 登记进程内请求状态, 返回的记录是后续全部状态写入和前端可视化推送的入口。
		// 入站转换器统一解析各协议的思考等级; 解析失败仍由原有转发流程处理请求。
		reasoningEffort := ""
		if parsed, parseErr := inbound.TransformRequest(c.Request.Context(), raw); parseErr == nil {
			reasoningEffort = parsed.ReasoningEffort
		}
		request := newRequestState(c.Request.Context(), metadata.Model, reasoningEffort, group.ID, requestProtocol, string(raw.Body), c.GetInt("api_key_id"), RequestSourceRelay)
		ctx := request.requestCtx
		failedItemID := 0 // 当前累计连续失败次数的成员 ID。
		failures := 0     // 该成员包含首次请求的连续失败次数。
		// Original history is immutable. Legacy non-omp recovery belongs to one member only.
		ompClient := c.GetString("client_profile") == model.ClientProfileOMP
		legacyReasoningStripped := false
		var strippedBodies map[int][]byte
		var historyRejected map[int]*omp.HistoryError
		var historyFailure *omp.HistoryError
		var portableBody []byte
		var portableFailure *omp.HistoryError
		portablePrepared := false
		// attempts 记录本轮已向各成员发出的上游请求数; attemptsTotal 是合计。
		// 发送预算与成员冷却独立: 即使冷却在本轮到期, 同一成员也不能超过本轮上限。
		attempts := make(map[int]int)
		attemptsTotal := 0
		// lastFailure 保存最近一次真实失败的原因, 预算耗尽时作为终态返回给客户端。
		lastFailure := ""
		// lastFailureBody 保存最近一次失败保留的上游原文(站方自己下发的错误事件, 截断到上限),
		// 预算耗尽时存为响应体: 日志里能看到站方原话, 而不是只有解析后的一句措辞。
		lastFailureBody := ""
		// blockedRounds 是连续"一个可转发的目标都选不出来"的轮数: 没选中成员, 或选中了而它指向的授权/渠道已不可用。
		// 关闭挂起时先等一个成员重试间隔, 连续两轮选不出目标才按旧行为回 503。
		blockedRounds := 0
		// holdRounds 是本请求已挂起等待上游恢复的轮数, 决定退避档位(见 holdBackoff)。
		holdRounds := 0
		// 每次重读分组时同步开关; 分组暂时消失时保留最后一次配置。
		holdOnFailure := group.RelayConfig.HoldOnTotalFailure
		// keepaliveSent 表示已向客户端发出过 SSE 保活注释, 响应头与状态码此后已经提交。
		keepaliveSent := false

		// failBeforeOutput 以客户端协议的错误形状收尾一个尚未写出正文的请求。
		// 已发过 SSE 保活注释时状态码与响应头都已提交, 此后只能补错误事件, 不能再拼一段 JSON。
		failBeforeOutput := func(status int, failure error) {
			if !keepaliveSent {
				rejectRequestStatus(c, inbound, status, failure)
				return
			}
			event := streamErrorEvent(format, failure)
			var encoded bytes.Buffer
			if sse.Encode(&encoded, sse.Event{Event: event.Type, Data: event.Data}) == nil {
				_, _ = c.Writer.Write(encoded.Bytes())
				c.Writer.Flush()
			}
		}

		// beatKeepalive 在流式挂起期间发 SSE 注释。注释没有 data/event 字段, 各协议解析器都会忽略,
		// 因而它不会伪造 message_start, 也不会把挂起误当成一条成功回答; 非流式请求不调用它。
		beatKeepalive := func() {
			if !metadata.Streaming {
				return
			}
			if c.Writer.Header().Get("Content-Type") == "" {
				c.Header("Content-Type", "text/event-stream")
			}
			_, _ = c.Writer.WriteString(": keepalive\n\n")
			c.Writer.Flush()
			keepaliveSent = true
		}

		// hold 等待一轮上游恢复并重开本请求的发送预算。成员冷却表不改, 下一轮选路仍会跳过冷却成员。
		// 非流式请求同样挂住但不发保活, 客户端需自行保持连接或取消请求。
		hold := func(reason string) bool {
			holdRounds++
			delay := holdBackoff(holdRounds)
			request.failSelection(fmt.Sprintf("waiting for upstream recovery; retrying round %d in %s: %s", holdRounds, delay.Round(time.Millisecond), reason))
			if metadata.Streaming {
				beatKeepalive()
			}
			if !request.waitFor(ctx, delay, holdKeepaliveInterval, beatKeepalive) {
				return false
			}
			clear(attempts)
			attemptsTotal = 0
			failedItemID, failures = 0, 0
			return true
		}

		// waitSelection 挂起开启时立即进入恢复退避; 关闭时保留先等一次再回 503 的行为。
		waitSelection := func(reason string, retrySeconds int) bool {
			if holdOnFailure {
				return hold(reason)
			}
			blockedRounds++
			request.failSelection(reason)
			if blockedRounds > 1 {
				err := errors.New(reason)
				request.markFailed(err, lastFailureBody, nil)
				failBeforeOutput(http.StatusServiceUnavailable, err)
				return false
			}
			return request.wait(ctx, retrySeconds)
		}

		for {
			if ctx.Err() != nil {
				request.markCanceled(ctx.Err(), "", nil)
				return
			}

			// 分组配置和成员随时可改, 故每轮重新读取; 分组被删除时沿用上次配置的挂起开关。
			group, err = op.GroupGetByName(metadata.Model)
			if err != nil {
				if !waitSelection(fmt.Sprintf("group %q not found: it may have been deleted", metadata.Model), model.DefaultGroupRelayConfig().MemberRetryIntervalSeconds) {
					return
				}
				continue
			}
			holdOnFailure = group.RelayConfig.HoldOnTotalFailure

			// 手动模式取人工指定的成员, 故障转移模式按优先级选择未禁用且不在冷却中的成员。
			// 没有目标时先等一轮, 期间人工切换渠道, 补齐成员或成员冷却到期即可让请求继续;
			// 一整轮过去仍然选不出目标就交给 waitSelection: 关掉挂起时回 503, 开启时挂住等上游恢复。
			// 每个成员每轮的发送次数上限是 member_max_attempts, 一轮至多把全部成员轮一遍。
			maxPerMember := max(1, group.RelayConfig.MemberMaxAttempts)
			spent := func(itemID int) bool { return attempts[itemID] >= maxPerMember || historyRejected[itemID] != nil }
			item := pickGroupItemSkipping(group, spent)
			if item.ID == 0 {
				if group.Mode == model.GroupModeManual && historyRejected[group.ActiveItemID] != nil {
					failure := historyRejected[group.ActiveItemID]
					request.markFailed(failure, "", nil)
					failBeforeOutput(failure.StatusCode(), failure)
					return
				}
				// 全部成员的预算都已用完: 再等下去只会把同一个请求继续发给同一批上游。
				// 分组里一个成员都没有, 或还有成员只是在冷却, 不算预算耗尽, 那是"暂时选不出目标", 交给 waitSelection。
				if len(group.Items) > 0 && !slices.ContainsFunc(group.Items, func(member model.GroupItem) bool { return !spent(member.ID) }) {
					if historyFailure != nil && attemptsTotal == 0 {
						request.markFailed(historyFailure, "", nil)
						failBeforeOutput(historyFailure.StatusCode(), historyFailure)
						return
					}
					// 挂起开启时这只是本轮的结局: 挂一轮再开新预算, 上游恢复后同一个请求接着完成。
					if holdOnFailure {
						if !hold(fmt.Sprintf("send budget exhausted after %d attempts: %s", attemptsTotal, lastFailure)) {
							return
						}
						continue
					}
					err := fmt.Errorf("upstream send budget exhausted after %d attempts: %s", attemptsTotal, lastFailure)
					request.markFailed(err, lastFailureBody, nil)
					failBeforeOutput(http.StatusBadGateway, err)
					return
				}
				if !waitSelection(noAvailableMemberReason(group), group.RelayConfig.MemberRetryIntervalSeconds) {
					return
				}
				continue
			}
			// Channel history policy is applied below, only after the actual target is known.

			// 成员指向的授权缺失, 凭据被停用或两侧已被删除时等待, 该成员可能很快被改回可用配置。
			// ChannelGrantGet 一次校验齐这几种情况, 取到的授权必然可直接转发, 无需再逐项检查。
			// 本轮选路若占用了探测名额, 凡未走到成败定局点就换成员或结束请求的路径都要先归还,
			// 否则该成员会被一个已不存在的探测永久占用: 冷却到期也进不去, 界面之外无人能解。
			grant, err := op.ChannelGrantGet(item.ChannelGrantID)
			if err != nil {
				releaseRouteProbe(group, item.ID)
				if !waitSelection(fmt.Sprintf("member of group %q is not usable: %v", group.Name, err), group.RelayConfig.MemberRetryIntervalSeconds) {
					return
				}
				continue
			}
			channelModel := grant.ChannelModel
			channelKey := grant.ChannelKey

			// 成员指向的渠道已被删除时同样等待, 该成员可能很快被改回可用渠道。
			channel, err := op.ChannelGet(channelModel.ChannelID)
			if err != nil {
				releaseRouteProbe(group, item.ID)
				if !waitSelection(fmt.Sprintf("channel of a member in group %q is unavailable: %v", group.Name, err), group.RelayConfig.MemberRetryIntervalSeconds) {
					return
				}
				continue
			}
			// 已选出完整可转发的目标: 从这一刻起请求不再算"选不出目标", 后续失败重试重新起算。
			blockedRounds = 0

			// Use a per-attempt request copy: filtering one channel must not affect failover.
			roundRaw := *raw
			raw := &roundRaw
			if previous := strippedBodies[item.ID]; previous != nil {
				raw.Body = previous
			}
			if ompClient && channel.OMPHistoryCompatibility && requestProtocol != model.ProtocolOpenAIChatCompletion {
				if !portablePrepared {
					portableBody, portableFailure = omp.FilterHistory(raw.Body, "", requestProtocol == model.ProtocolAnthropicMessage)
					portablePrepared = true
				}
				if failure := portableFailure; failure != nil {
					if historyRejected == nil {
						historyRejected = make(map[int]*omp.HistoryError)
					}
					historyRejected[item.ID], historyFailure = failure, failure
					releaseRouteProbe(group, item.ID)
					request.failSelection(fmt.Sprintf("channel %s cannot accept portable history: %v", channel.Name, failure))
					continue
				}
				raw.Body = portableBody
			}

			// 将分组成员配置的真实模型写入本轮上游请求。
			raw.Body, err = sjson.SetBytes(raw.Body, "model", channelModel.Name)
			if err != nil {
				releaseRouteProbe(group, item.ID)
				request.markFailed(err, "", nil)
				rejectRequest(c, inbound, err)
				return
			}
			// OpenAI Chat 流式响应需显式要求上游在末尾附带用量。
			if metadata.Streaming && format == llm.APIFormatOpenAIChatCompletion {
				raw.Body, err = sjson.SetBytes(raw.Body, "stream_options.include_usage", true)
				if err != nil {
					releaseRouteProbe(group, item.ID)
					request.markFailed(err, "", nil)
					rejectRequest(c, inbound, err)
					return
				}
			}

			// 在渠道授权支持的协议内选出本轮上游协议, 按该协议的路径与授权绑定的凭据构造出站转换器。
			// 先于登记本轮目标: 选中的协议是本轮目标的一部分, 需与渠道和模型一并推给界面。
			outbound, targetProtocol, passthrough, err := buildOutbound(channel, grant, *channelKey, requestProtocol)

			// 为本轮上游调用建立独立取消入口并登记当前目标; 取消原因用于区分人工中止与响应超时。
			roundCtx, cancelRoundCause := context.WithCancelCause(ctx)
			// 人工中止和本轮完成都使用普通 canceled 原因, 超时回调则写入具体的超时错误。
			cancelRound := func() {
				cancelRoundCause(context.Canceled)
			}
			request.startRound(cancelRound, channel.Name+" · "+channelKey.Name, channelModel.Name, targetProtocol)

			// 在途计数从发起上游调用起算, 到本轮结束(完成、失败或被取消)为止: 流式响应在读事件期间仍算在途。
			// 归并不挂在各条收尾路径上 —— 本轮上下文每轮结束都会被取消, 挂在它上面即可保证恰好归还一次;
			// 本地构造出站请求就失败的那一轮没有上游调用, 故只在真的要发请求时登记。
			if err == nil {
				attempts[item.ID]++
				attemptsTotal++
				historyFailure = nil
				context.AfterFunc(roundCtx, op.ChannelInFlightEnter(channel.ID, channelKey.ID))
			}

			roundStartedAt := time.Now() // 本轮上游调用的开始时间, 用于统计首个有效响应耗时。

			// 请求上游并等待首个有效响应: 非流式等待完整响应, 流式暂存启动事件直到输出开始或成功结束。
			// 同协议渠道原样直通, 跨协议渠道经转换后请求; 此时尚未写给客户端, 失败仍可换目标重试。
			var result *upstreamResponse
			// 只有真正发起上游调用后返回的快速错误才可能是思维凭据问题。
			// buildOutbound 失败属于本地配置/协议错误, 不应触发剥离重试。
			upstreamAttempted := err == nil
			if err == nil {
				timeoutSeconds := group.RelayConfig.MemberNonStreamResponseTimeoutSeconds // 非流式等待完整响应, 流式分支限制首个可提交响应的等待时间。
				timeoutErr := errors.New("upstream non-stream response timeout")          // 具体错误用于区分超时与人工中止。
				if metadata.Streaming {
					timeoutSeconds = group.RelayConfig.MemberStreamFirstEventTimeoutSeconds
					timeoutErr = errors.New("upstream stream first event timeout")
				}
				// 计时器取消本轮上下文, 让等待 HTTP 响应或暂存启动事件的调用及时返回。
				timeoutTimer := time.AfterFunc(time.Duration(timeoutSeconds)*time.Second, func() {
					cancelRoundCause(timeoutErr)
				})
				// 客户端与渠道协议一致时直接透传, 其余组合通过 pipeline 转换。
				if passthrough {
					result, err = sendPassthrough(roundCtx, format, raw, channel, *channelKey, outbound, metadata.Streaming, channelModel.Name)
				} else {
					result, err = sendConverted(roundCtx, format, raw, channel, *channelKey, outbound, metadata.Streaming)
				}
				// 上游调用返回即结束首响应等待; Stop 失败说明已到期, 主动取消可避免等待异步回调完成。
				if !timeoutTimer.Stop() {
					cancelRoundCause(timeoutErr)
				}
				if context.Cause(roundCtx) == timeoutErr {
					err = timeoutErr
					// 超时与响应返回同时发生时舍弃尚未提交的流结果, 避免把超时误记为成功。
					if result != nil && result.events != nil {
						result.events.Close()
						if result.closeIdle != nil {
							result.closeIdle()
						}
					}
				}
			}

			if err != nil {
				// 父上下文结束说明客户端已经取消, 归还探测占用并以取消终态结束请求; 主动取消不记为供应商失败。
				if ctx.Err() != nil {
					releaseRouteProbe(group, item.ID)
					request.markCanceled(ctx.Err(), "", nil)
					return
				}
				// 仅人工中止本轮时不记录失败、不计入失败历史也不等待; 响应超时属于真实失败并记录。
				// 人工中止的这一发也不占发送预算: 那是操作者要求换目标, 不是上游的失败。
				if context.Cause(roundCtx) == context.Canceled {
					attempts[item.ID]--
					attemptsTotal--
					releaseRouteProbe(group, item.ID)
					continue
				}
				// 真实上游/转换错误在进入剥离思维凭据或换目标前保留, 供日志页展示。
				request.finishRound(err.Error())
				lastFailure = err.Error()
				lastFailureBody = rawStreamEventError(err)

				// 本地协议能力或请求格式不匹配，重试同一请求不会恢复，且不应惩罚渠道。
				if !passthrough {
					if failure := conversionClientError(err); failure != nil {
						cancelRound()
						releaseRouteProbe(group, item.ID)
						request.markFailed(failure, "", nil)
						response := inbound.TransformError(ctx, failure)
						c.Data(http.StatusBadRequest, "application/json", response.Body)
						return
					}
				}
				// 命中额度规则说明这把凭据的额度已经耗尽, 重试同一把与剥掉思维凭据都救不回来:
				// 停用该凭据, 本轮也不再等重试间隔 —— 分组下一轮重新读取成员时它已经不在可选之列。
				quotaDisabled := applyQuotaRule(channel, *channelKey, err)
				// 上游快速报错(不是超时, 故上下文没有取消原因)时才值得剥掉思维凭据再试:
				// 凭据只有签发它的账号认, 换账号或换密钥都会被拒, 这是转发的锅不该记在成员头上。
				// 不计失败也不等待, 也就不会把它推进冷却; 少了这一步, 坏凭据会让成员接连冷却, 整个分组停摆。
				// 超时不在此列: 那说明账号本身没响应, 剥掉凭据也救不回来, 再试只是让客户端多等一个超时。
				// 开启思维凭据过滤的分组按可移植标准一次清净(记录 id, 服务端引用, store):
				// 加密思维链绑定签发账号, 同一供应商下并非每个模型都签发, 只剥凭据救不回这些字段引来的后续报错。
				// 资源归属类报错同样按可移植标准清洗, 与分组开关无关 —— 那句话字面就是"你的引用不属于这个资源",
				// 只剥凭据重试必然再撞一次(实测会一路重试到客户端超时), 而这些字段本就是被拒的原因。
				if !ompClient && !quotaDisabled && upstreamAttempted && !legacyReasoningStripped && context.Cause(roundCtx) == nil && shouldStripReasoning(err) {
					scrub := stripSignedReasoning
					if group.RelayConfig.ReasoningFilter || needsPortabilityScrub(err) {
						scrub = scrubSignedReasoning
					}
					if stripped, ok := scrub(raw.Body, requestProtocol); ok {
						if strippedBodies == nil {
							strippedBodies = make(map[int][]byte)
						}
						strippedBodies[item.ID] = stripped
						legacyReasoningStripped = true
						// Keep the legacy single-retry limit without mutating another channel's input.
						attempts[item.ID]--
						attemptsTotal--
						// 重选路要能再次选中同一个成员才能重试: 本轮若占着它的探测名额,
						// 不换成员的单成员分组会因名额未释放而永远选不出目标。
						releaseRouteProbe(group, item.ID)
						cancelRound()
						continue
					}
				}
				cancelRound()
				// 本轮真实失败只计入当前渠道和成员, 客户端取消与人工中止不计为渠道故障。
				var failedUsage *llm.Usage
				if result != nil {
					failedUsage = result.usage
				}
				metrics := usageMetrics(channelModel.Name, failedUsage)
				metrics.WaitTime = time.Since(roundStartedAt).Milliseconds()
				metrics.RequestFailed = 1
				_ = op.ChannelStatsUpdate(channel.ID, metrics)
				_ = op.ChannelModelStatsUpdate(channelModel.ID, metrics)
				_ = op.ChannelKeyStatsUpdate(channelKey.ID, metrics)
				if quotaDisabled {
					// 凭据已停用, 本轮不再累计该成员的连续失败次数, 也不必等待重试间隔。
					continue
				}
				// 重发也不会变好的失败: 记满该成员的预算并冷却它, 让下一轮只能选别的成员;
				// 只开一张单程票而不是等待退避 —— 等待只会让同一份配置再失败一次。
				permanent := !upstreamAttempted || permanentUpstreamError(err)
				if permanent {
					attempts[item.ID] = maxPerMember
					recordRouteFailure(group, item.ID, group.RelayConfig.MemberMaxAttempts)
					continue
				}

				// 成员改变时重新开始累计该成员在本请求内的连续失败次数。
				if failedItemID == item.ID {
					failures++
				} else {
					failedItemID = item.ID
					failures = 1
				}
				// 达到总尝试次数时成员进入冷却并立即重新选路, 否则等待后重试。
				if recordRouteFailure(group, item.ID, failures) {
					continue
				}
				if !request.wait(ctx, group.RelayConfig.MemberRetryIntervalSeconds) {
					return
				}
				continue
			}
			// 记录本轮已经取得可提交的上游响应。
			request.finishRound("")
			// 请求级取消可能与上游成功同时到达, 此时不应提交响应或继续重试。
			if ctx.Err() != nil {
				if result.events != nil {
					result.events.Close()
				}
				if result.closeIdle != nil {
					result.closeIdle()
				}
				cancelRound()
				releaseRouteProbe(group, item.ID)
				request.markCanceled(ctx.Err(), "", result.usage)
				return
			}
			roundWaitTime := time.Since(roundStartedAt).Milliseconds() // 流式响应统计到启动事件可以提交为止。
			// 同协议透传时原样返回上游响应头; 跨协议响应没有需要透传的响应头。
			// 长度与逐跳头不透传: 正文由本层重新编码(流式按事件重写), 上游的 Content-Length 不再对应写出的字节。
			for key, values := range result.header {
				if strings.EqualFold(key, "Content-Length") ||
					strings.EqualFold(key, "Transfer-Encoding") ||
					strings.EqualFold(key, "Connection") {
					continue
				}
				c.Writer.Header()[key] = values
			}

			// 非流式响应已经完整取得, 提交后一次写给客户端。
			if !metadata.Streaming {
				cancelRound()
				if c.Writer.Header().Get("Content-Type") == "" {
					c.Header("Content-Type", "application/json")
				}
				// 非流式响应已有完整用量, 本轮渠道和成员统计可在提交前一次完成。
				metrics := usageMetrics(channelModel.Name, result.usage)
				metrics.WaitTime = roundWaitTime
				metrics.RequestSuccess = 1
				// A non-streaming body arrives whole: first token and total are the same moment.
				metrics.FirstTokenTime, metrics.TotalTime, metrics.TimedRequests = roundWaitTime, roundWaitTime, 1
				_ = op.ChannelStatsUpdate(channel.ID, metrics)
				_ = op.ChannelModelStatsUpdate(channelModel.ID, metrics)
				_ = op.ChannelKeyStatsUpdate(channelKey.ID, metrics)
				recordRouteSuccess(group, item.ID)
				n, err := c.Writer.Write(result.body)
				if err == nil && n != len(result.body) {
					err = io.ErrShortWrite
				}
				if err != nil {
					if ctx.Err() != nil {
						request.markCanceled(ctx.Err(), string(result.body), result.usage)
					} else {
						request.markFailed(err, string(result.body), result.usage)
					}
					return
				}
				request.markCommitted(false)
				request.markSucceeded(string(result.body), result.usage)
				return
			}
			// 首帧提交后仍需逐个事件判断协议终态: 上游发出结束事件后未必立即关闭响应体, 继续读取会一直阻塞到
			// 客户端断开, 从而把已完整交付的响应误判为 context canceled。
			if c.Writer.Header().Get("Content-Type") == "" {
				c.Header("Content-Type", "text/event-stream")
			}
			// 首事件超时只保到首帧: 首帧之后上游仍可能迟迟不发下一个事件, 或挂着连接既不结束也不关闭,
			// 此时本轮既没有失败也没有终态, 客户端只能一直等。故为整轮流式响应再设一道总时长闸门:
			// 预算从本轮发起时算起(首帧等待也占用它), 到点即取消本轮上下文, 阻塞中的 Next 随之返回。
			// 取消原因单独一个错误值, 便于与人工中止, 客户端断开区分, 并作为本请求的失败原因如实记录。
			streamTotalErr := errors.New("upstream stream total timeout")
			streamTotalBudget := time.Duration(group.RelayConfig.MemberStreamTotalTimeoutSeconds) * time.Second
			// 预算为非正值说明该分组没配这项(存量分组的配置里没有该键): 此时不设总时长闸门。
			// 不按"0 秒预算"处理: 那等于闸门在本轮发起瞬间到期, 会掐断每一轮流式响应,
			// 而这既没有失败原因也没有终态, 客户端只会看到响应中途断掉。
			// 读取路径已在 groupSnapshot 里补齐默认值, 这里是第二道保险: 转发侧不再依赖调用方补过值。
			var streamTotalTimer *time.Timer
			if streamTotalBudget > 0 {
				// 首帧已耗掉一部分预算, 余额不足时给一个极小的正值: 交给计时器立即到期, 而不是用非正时长导致永不触发。
				streamTotalRemaining := streamTotalBudget - time.Since(roundStartedAt)
				if streamTotalRemaining <= 0 {
					streamTotalRemaining = time.Millisecond
				}
				streamTotalTimer = time.AfterFunc(streamTotalRemaining, func() {
					cancelRoundCause(streamTotalErr)
				})
			}
			var encoded bytes.Buffer
			var chunks []*httpclient.StreamEvent
			event := result.first
			last := result.last // 已转发的最后一个事件是否已按客户端协议结束整个响应流。
			committed := false
			streamFailure := false
			failureRaw := "" // 原始失败事件优先存入请求日志, 不用跨协议聚合正文覆盖它。
			// ended 表示写出的最后一个事件已按协议结束了整条流: 正常终态, 或上游自己下发的错误事件。
			// 此后不能再追加任何事件; 反之流在终态之前断掉时, 要由本层补一个协议错误事件(见循环之后)。
			ended := false
			for {
				if event != nil {
					chunks = append(chunks, event)
					// 每个事件计一个输出字符供日志页展示, 按节流间隔发布。
					request.addOutput()
					encoded.Reset()
					if encodeErr := sse.Encode(&encoded, sse.Event{Id: event.LastEventID, Event: event.Type, Data: event.Data}); encodeErr != nil {
						err = encodeErr
						break
					}
					n, writeErr := c.Writer.Write(encoded.Bytes())
					if writeErr == nil && n != encoded.Len() {
						writeErr = io.ErrShortWrite
					}
					if writeErr != nil {
						err = writeErr
						break
					}
					if !committed {
						request.markCommitted(true)
						committed = true
					}
					c.Writer.Flush()
				}
				if last {
					ended = err == nil || isUpstreamFailureEvent(err)
					break
				}
				if !result.events.Next() {
					err = result.events.Err()
					if err == nil {
						err = errors.New("upstream stream ended before terminal event")
					}
					streamFailure = true
					break
				}
				event = result.events.Current()
				last, err = inspectStreamEvent(format, event)
				if err != nil {
					streamFailure = true
					// 失败事件原文留作日志: 转换路径的源错误比生成后的客户端帧更可靠, 取不到时保留这一帧本身。
					if sourceErr := result.events.Err(); sourceErr != nil {
						if err = sourceErr; rawStreamEventError(sourceErr) != "" {
							failureRaw = rawStreamEventError(sourceErr)
						}
					}
					if failureRaw == "" {
						err = streamEventFailure(err, event)
						failureRaw = rawStreamEventError(err)
					}
				}
			}
			// 循环已结束, 总时长闸门到此不再需要; Stop 失败说明已到期, 下面按取消原因认定本轮结果。
			// 没配这项的分组没有装闸门, 此处按空定时器跳过。
			if streamTotalTimer != nil {
				streamTotalTimer.Stop()
			}
			// 预算耗尽时上游读取是被本轮上下文掐断的, 取消带来的错误(甚至读到一半的正常返回)都要改判为超时:
			// 否则这类请求会以 context canceled 收尾, 看起来像客户端主动断开, 成员也就不会因此进入冷却。
			if context.Cause(roundCtx) == streamTotalErr {
				err = streamTotalErr
				streamFailure = true
			}
			// 已提交的流在终态之前断掉(读失败, 上游提前结束, 总时长到点, 事件解析失败)且客户端还在:
			// 补一个客户端协议的错误事件再结束, 客户端据此把这一回合记为失败, 而不是把截断的流当作正常结束。
			// 只发错误本身: 不补 content_block_stop, 不补签名, 不补工具结果, 已写出的部分内容不追加任何伪造的收尾。
			if committed && streamFailure && !ended && ctx.Err() == nil {
				failure := streamErrorEvent(format, err)
				encoded.Reset()
				if sse.Encode(&encoded, sse.Event{Event: failure.Type, Data: failure.Data}) == nil {
					_, _ = c.Writer.Write(encoded.Bytes())
					c.Writer.Flush()
				}
			}
			request.finishStream()
			result.events.Close()
			// 事件流已读完, 渠道专用代理的独占连接池到此归还。
			if result.closeIdle != nil {
				result.closeIdle()
			}
			cancelRound()
			// 使用客户端协议转换器聚合已转发事件, 统一取得最终响应正文和用量。
			responseBody, meta, aggregateErr := inbound.AggregateStreamChunks(context.WithoutCancel(ctx), chunks)
			if aggregateErr != nil && err == nil {
				// 已经写出客户端的事件无法重试, 但聚合失败仍必须以失败终态记录, 不能污染成功统计。
				err = aggregateErr
				streamFailure = true
			}
			if result.streamUsage != nil {
				// 不使用转换器为缺失 usage 合成的占位值；未知用量保持未知。
				result.usage = result.streamUsage()
			} else if aggregateErr == nil {
				result.usage = meta.Usage
			}
			// 流式响应结束并聚合出用量后, 按最终结果完成本轮渠道和成员统计。
			metrics := usageMetrics(channelModel.Name, result.usage)
			metrics.WaitTime = roundWaitTime
			if err == nil {
				metrics.RequestSuccess = 1
				// Streaming: first token is when the start event was committed, total is the end of the stream.
				metrics.FirstTokenTime, metrics.TotalTime, metrics.TimedRequests = roundWaitTime, time.Since(roundStartedAt).Milliseconds(), 1
			} else {
				metrics.RequestFailed = 1
			}
			_ = op.ChannelStatsUpdate(channel.ID, metrics)
			_ = op.ChannelModelStatsUpdate(channelModel.ID, metrics)
			_ = op.ChannelKeyStatsUpdate(channelKey.ID, metrics)
			if err != nil {
				request.finishRound(err.Error())
				if failureRaw == "" {
					failureRaw = rawStreamEventError(err)
				}
				if failureRaw != "" {
					responseBody = []byte(failureRaw)
				}
				if streamFailure && ctx.Err() == nil {
					// 流已提交后不能在本请求内重试, 异常终态直接让该成员进入冷却, 供下一请求切换。
					recordRouteFailure(group, item.ID, group.RelayConfig.MemberMaxAttempts)
				}
				if ctx.Err() != nil {
					request.markCanceled(ctx.Err(), string(responseBody), result.usage)
				} else {
					request.markFailed(err, string(responseBody), result.usage)
				}
				return
			}
			// 流式响应只有完整收到正常终态后才算成员成功; 首帧成功不代表本轮成功。
			recordRouteSuccess(group, item.ID)
			request.markSucceeded(string(responseBody), result.usage)
			return
		}
	}
}

// rejectRequest 以客户端协议的错误形状拒绝请求: 400 用于请求本身有误, 重试也不会变好。
// 尚未登记请求状态时用它收尾: 这类拒绝发生在任何状态定稿之前, 不会留下半截记录。
func rejectRequest(c *gin.Context, inbound transformer.Inbound, err error) {
	rejectRequestStatus(c, inbound, http.StatusBadRequest, err)
}

// rejectRequestStatus 同 rejectRequest 但可指定状态码: 目标暂时不可用属于可重试的临时状态, 用 503 更贴近实情,
// 客户端据此重试得到的结果会与"请求写错了"区分开。
func rejectRequestStatus(c *gin.Context, inbound transformer.Inbound, status int, err error) {
	errType := "invalid_request_error"
	if status >= http.StatusInternalServerError {
		errType = "api_error"
	}
	response := inbound.TransformError(c.Request.Context(), &llm.ResponseError{
		StatusCode: status,
		Detail:     llm.ErrorDetail{Message: err.Error(), Type: errType},
	})
	c.Data(response.StatusCode, "application/json", response.Body)
	c.Abort()
}

// noAvailableMemberReason 说明此刻为什么一个成员都选不出来: 成员总数、冷却中的数量与最早恢复时间。
// 全部成员只是冷却时这是可等待的临时状态, 报文里给出恢复时间, 客户端据此决定什么时候重试。
func noAvailableMemberReason(group model.Group) string {
	if len(group.Items) == 0 {
		return fmt.Sprintf("group %q has no enabled member", group.Name)
	}

	state := RouteStateOf(group)
	now := time.Now().UnixMilli()
	cooling := 0
	var earliest int64
	for _, item := range group.Items {
		deadline, ok := state.Cooldowns[item.ID]
		if !ok || deadline <= now {
			continue
		}
		cooling++
		if earliest == 0 || deadline < earliest {
			earliest = deadline
		}
	}

	switch {
	case group.Mode == model.GroupModeManual:
		return fmt.Sprintf("group %q has no active member in manual mode (%d member(s) configured)", group.Name, len(group.Items))
	case cooling > 0:
		// 向上取整, 避免把 0.4 秒说成"0 秒后恢复"。
		return fmt.Sprintf("group %q has no available member: %d of %d member(s) cooling down, earliest recovers in %ds",
			group.Name, cooling, len(group.Items), (earliest-now+999)/1000)
	default:
		// 没有冷却中的成员却仍选不出目标: 冷却成员正被另一个请求占着探测名额。
		return fmt.Sprintf("group %q has no selectable member: %d member(s), a cooling member is being probed by another request",
			group.Name, len(group.Items))
	}
}
