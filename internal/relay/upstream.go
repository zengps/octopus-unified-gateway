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

	"github.com/bestruirui/octopus/internal/egress/plainstats"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/rhttp"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// upstreamHTTPError 是一条非 2xx 上游响应, 保留状态码与正文: 额度规则要按这两样判定,
// 转成一句话之后只剩给人看的措辞, 认不出是哪条规则该管的事。
type upstreamHTTPError struct {
	Status int
	Body   []byte
}

// Error 保持改动前的措辞, 客户端与请求状态里读到的仍是 "upstream responded ..."。
func (e *upstreamHTTPError) Error() string {
	return fmt.Sprintf("upstream responded %d %s: %s", e.Status, http.StatusText(e.Status), e.Body)
}

// traceChannel 给走普通 Go 传输的渠道挂上连接事实统计(ctx 上挂 httptrace), 供出口页的明文 TLS 一节使用。
// 伪装渠道的 ClientHello 来自抓包 profile, 不走这条线, 挂了也只会多一份与它们无关的计数。
func traceChannel(ctx context.Context, channel model.Channel) context.Context {
	if channel.Persona == "" || channel.Persona == model.PersonaNone {
		return plainstats.Trace(ctx, channel.ID)
	}
	return ctx
}

// promptCacheKeyField 是 OpenAI 的缓存粘性提示字段名: 它自己的 Chat 与 Responses 都有, 别家兼容端点未必认。
const promptCacheKeyField = "prompt_cache_key"

// upstreamResponse 是已验证但尚未写给客户端的上游成功响应; events 为 nil 表示非流式响应。
// 透传响应保留上游响应头; 跨协议响应由客户端协议决定响应头。失败一律以 error 返回。
type upstreamResponse struct {
	body        []byte                                  // 非流式响应的完整正文。
	header      http.Header                             // 同协议透传时需要原样返回的上游响应头。
	events      streams.Stream[*httpclient.StreamEvent] // 流式响应中首个事件之后的剩余事件。
	first       *httpclient.StreamEvent                 // 已预读并验证的首个事件。
	last        bool                                    // 首个事件已经终止整个响应流。
	usage       *llm.Usage                              // 上游本次可确认的用量。
	streamUsage func() *llm.Usage                       // 跨协议流读取完成后，取得上游而非客户端合成的用量。
	// closeIdle 非 nil 时为渠道专用代理独占客户端的空闲连接归还入口, 消费方读完事件流后必须调用。
	// 仅流式响应会带上它: 非流式响应返回时连接已经用完, 由发起方就地归还。
	closeIdle func()
}

// resolveUpstreamClient 按渠道代理配置取得本轮上游请求使用的客户端。
// 第二个返回值非 nil 时说明客户端是为渠道专用代理新建的独占实例, 不进共享连接池, 用完须调用它归还空闲连接。
func resolveUpstreamClient(channel model.Channel, key model.ChannelKey) (*http.Client, func(), error) {
	if usesEgress(channel) {
		// 伪装与严格隔离渠道只走账号出口; 返回的归还入口释放所持传输代际, 调用方与独占代理客户端同样处理。
		client, release, err := resolveEgressClient(channel, key)
		return withoutDefaultUserAgent(client, channel.CustomHeader), release, err
	}
	switch {
	case !channel.Proxy:
		client, err := rhttp.Direct()
		return withoutDefaultUserAgent(client, channel.CustomHeader), nil, err
	case channel.ChannelProxy == "":
		client, err := rhttp.Proxy()
		return withoutDefaultUserAgent(client, channel.CustomHeader), nil, err
	default:
		client, err := rhttp.New(channel.ChannelProxy)
		if err != nil {
			return nil, nil, err
		}
		return withoutDefaultUserAgent(client, channel.CustomHeader), client.CloseIdleConnections, nil
	}
}

// sendPassthrough 以同协议透传方式请求上游, 取得的响应无需转换即可回给客户端。
func sendPassthrough(ctx context.Context, format llm.APIFormat, raw *httpclient.Request, channel model.Channel, key model.ChannelKey, outbound transformer.Outbound, streaming bool, modelName string) (*upstreamResponse, error) {
	request, err := buildPassthroughRequest(format, raw, channel, outbound, modelName, streaming)
	if err != nil {
		return nil, err
	}
	// 取不到客户端(代理地址不合法、出口代际缺失、助手装不起来)发生在任何字节出站之前, 重试同一份配置不会变好。
	httpClient, closeIdle, err := resolveUpstreamClient(channel, key)
	if err != nil {
		return nil, markLocalSetup(err)
	}
	ctx = traceChannel(ctx, channel)
	if streaming {
		// 流式响应返回后仍在读上游连接, 归还入口随响应交给消费方; 取不到响应时就地归还。
		result, err := sendPassthroughStream(ctx, format, request, httpClient)
		if err != nil {
			if closeIdle != nil {
				closeIdle()
			}
			return nil, err
		}
		result.closeIdle = closeIdle
		return result, nil
	}
	// 非流式响应在 Do 返回时正文已读完, 连接可以立即归还。
	if closeIdle != nil {
		defer closeIdle()
	}

	response, err := httpclient.NewHttpClientWithClient(httpClient).Do(ctx, request)
	if err != nil {
		var failure *httpclient.Error
		if errors.As(err, &failure) && len(failure.Body) > 0 {
			return nil, fmt.Errorf("%w: %s", err, failure.Body)
		}
		return nil, err
	}
	// 同协议下响应可原样回给客户端, 仍需解析一次以取得用量并识别以 200 下发的失败终态。
	if format == llm.APIFormatOpenAIResponse {
		var original responses.Response
		if err := json.Unmarshal(response.Body, &original); err != nil {
			return nil, err
		}
		if err := validateResponsesOutcome(&original); err != nil {
			partial := &upstreamResponse{}
			if original.Usage != nil {
				partial.usage = original.Usage.ToUsage()
			}
			return partial, err
		}
	}
	parsed, err := outbound.TransformResponse(ctx, response)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, response.Body)
	}
	if err := validateResponse(format, parsed); err != nil {
		return nil, fmt.Errorf("%w: %s", err, response.Body)
	}
	return &upstreamResponse{body: slices.Clone(response.Body), header: response.Headers.Clone(), usage: parsed.Usage}, nil
}

// sendPassthroughStream 发起同协议流式请求; 空启动事件暂存到输出开始或成功结束, 期间失败仍可重试。
func sendPassthroughStream(ctx context.Context, format llm.APIFormat, request *httpclient.Request, client *http.Client) (*upstreamResponse, error) {
	rawRequest, err := httpclient.BuildHttpRequest(ctx, request)
	if err != nil {
		return nil, err
	}

	response, err := client.Do(rawRequest)
	if err != nil {
		return nil, err
	}
	if response.StatusCode >= http.StatusBadRequest {
		failure, readErr := io.ReadAll(response.Body)
		response.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		// 带上状态码与正文而非只拼一句文字: 额度规则要按这两样判定, 客户端与界面读到的仍是同一句话。
		return nil, &upstreamHTTPError{Status: response.StatusCode, Body: failure}
	}

	events := httpclient.NewDefaultSSEDecoder(ctx, response.Body)
	var buffered []*httpclient.StreamEvent // 尚未提交的原始启动事件, 确认输出后按原顺序回放。
	for events.Next() {
		event := events.Current()
		if event == nil || len(event.Data) == 0 {
			continue
		}
		last, err := inspectStreamEvent(format, event)
		if err != nil {
			events.Close()
			// 失败事件原文随错误保留(截断到上限): 站方自己下发的错误里, 解析结果的措辞未必是站方原话。
			return nil, streamEventFailure(err, event)
		}
		startup := false // 仅确认不含输出的启动事件继续暂存, 其余事件保持透传。
		if !last {
			switch format {
			case llm.APIFormatOpenAIChatCompletion:
				parsed := gjson.ParseBytes(event.Data)
				startup = parsed.Get("choices").IsArray() && len(parsed.Get("citations").Array()) == 0
				for _, choice := range parsed.Get("choices").Array() {
					if !startup || choice.Get("finish_reason").String() != "" || choice.Get("message").Type != gjson.Null ||
						len(choice.Get("logprobs.content").Array()) > 0 || len(choice.Get("logprobs.refusal").Array()) > 0 {
						startup = false
						break
					}
					// role 仅为启动信息; 其他非空增量均提交, 保留工具, 音频及扩展字段的透传。
					choice.Get("delta").ForEach(func(key, value gjson.Result) bool {
						if key.Str == "role" {
							return true
						}
						startup = value.Type == gjson.Null || (value.Type == gjson.String && value.Str == "") ||
							(value.IsArray() && len(value.Array()) == 0)
						return startup
					})
					if !startup {
						break
					}
				}
			case llm.APIFormatOpenAIResponse:
				var parsed responses.StreamEvent
				if err := json.Unmarshal(event.Data, &parsed); err != nil {
					events.Close()
					return nil, fmt.Errorf("decode responses stream event: %w", err)
				}
				switch parsed.Type {
				case responses.StreamEventTypeResponseCreated, responses.StreamEventTypeResponseInProgress, responses.StreamEventTypeResponseQueued:
					startup = parsed.Response == nil || len(parsed.Response.Output) == 0
				case responses.StreamEventTypeOutputItemAdded:
					// 工具调用从 item.added 起即属于输出; 这里只暂存空的消息和推理占位。
					if parsed.Item != nil && (parsed.Item.Type == "message" || parsed.Item.Type == "reasoning") {
						startup = (parsed.Item.Content == nil ||
							((parsed.Item.Content.Text == nil || *parsed.Item.Content.Text == "") && len(parsed.Item.Content.Items) == 0)) &&
							len(parsed.Item.Summary) == 0 && parsed.Item.ReasoningContent == nil &&
							(parsed.Item.EncryptedContent == nil || *parsed.Item.EncryptedContent == "")
					}
				case responses.StreamEventTypeContentPartAdded:
					startup = parsed.Part != nil &&
						(parsed.Part.Type == "output_text" || parsed.Part.Type == "reasoning_text" || parsed.Part.Type == "refusal") &&
						parsed.Part.Text == "" && (parsed.Part.Refusal == nil || *parsed.Part.Refusal == "")
				case responses.StreamEventTypeReasoningSummaryPartAdded:
					startup = parsed.Part != nil && parsed.Part.Text == ""
				case responses.StreamEventTypeOutputTextDelta, responses.StreamEventTypeReasoningSummaryTextDelta, responses.StreamEventTypeReasoningTextDelta, "response.refusal.delta":
					startup = parsed.Delta == ""
				}
			case llm.APIFormatAnthropicMessage:
				var parsed anthropic.StreamEvent
				if err := json.Unmarshal(event.Data, &parsed); err != nil {
					events.Close()
					return nil, fmt.Errorf("decode anthropic stream event: %w", err)
				}
				switch parsed.Type {
				case "message_start":
					startup = parsed.Message == nil || len(parsed.Message.Content) == 0
				case "ping", "content_block_stop":
					startup = true
				case "content_block_start":
					// 工具和其他内容块立即提交, 仅空文本或空思考块属于启动占位。
					if parsed.ContentBlock != nil && (parsed.ContentBlock.Type == "text" || parsed.ContentBlock.Type == "thinking") {
						startup = (parsed.ContentBlock.Text == nil || *parsed.ContentBlock.Text == "") &&
							(parsed.ContentBlock.Thinking == nil || *parsed.ContentBlock.Thinking == "") &&
							(parsed.ContentBlock.Signature == nil || *parsed.ContentBlock.Signature == "") && len(parsed.ContentBlock.Citations) == 0
					}
				case "content_block_delta":
					if parsed.Delta != nil && parsed.Delta.Type != nil {
						switch *parsed.Delta.Type {
						case "text_delta":
							startup = parsed.Delta.Text == nil || *parsed.Delta.Text == ""
						case "thinking_delta":
							startup = parsed.Delta.Thinking == nil || *parsed.Delta.Thinking == ""
						case "signature_delta":
							startup = parsed.Delta.Signature == nil || *parsed.Delta.Signature == ""
						case "input_json_delta":
							startup = parsed.Delta.PartialJSON == nil || *parsed.Delta.PartialJSON == ""
						}
					}
				case "message_delta":
					startup = parsed.Delta == nil || parsed.Delta.StopReason == nil || *parsed.Delta.StopReason == ""
				}
			}
		}
		// 提交前遇到宣告回复结束的事件: 循环一遇到内容就提交, 走到这里说明此前没有任何内容, 即空回复。
		// 按一次成员失败返回(可重试, 占用同一份发送预算), 不能把它当作首个输出提交出去再记成功。
		if endsWithoutContent(format, event, last) {
			events.Close()
			return nil, emptyReplyError(event.Data, endsAtOutputLimit(format, event))
		}
		// Responses 给空占位收尾的 done 事件同样不是输出, 与启动事件一起暂存。
		if !startup && format == llm.APIFormatOpenAIResponse && responsesDoneIsEmpty(event) {
			startup = true
		}
		if startup {
			buffered = append(buffered, event)
			continue
		}
		if len(buffered) > 0 {
			buffered = append(buffered, event)
			return &upstreamResponse{header: response.Header.Clone(), events: streams.PrependStream(events, buffered[1:]...), first: buffered[0]}, nil
		}
		return &upstreamResponse{header: response.Header.Clone(), events: events, first: event, last: last}, nil
	}

	err = events.Err()
	events.Close()
	if err == nil {
		err = errors.New("upstream stream ended before first event")
		if len(buffered) > 0 {
			err = llm.ErrStreamIncomplete
		}
	}
	return nil, err
}

type conversionMiddleware struct {
	pipeline.DummyMiddleware                 // 提供本次无需处理的其余 pipeline 中间件方法。
	channel                  model.Channel   // 本轮上游请求使用的渠道配置。
	format                   llm.APIFormat   // 上游渠道协议, 用于校验统一响应终态。
	userAgent                string          // 客户端原始 User-Agent, 转换后的请求不保留它, 需在出站请求上重建。
	clientHeaders            http.Header     // Original incoming headers for placeholders across protocol conversion.
	rawBody                  []byte          // 上游非流式响应或错误的原始正文。
	rawStatus                int             // 上游错误的状态码; 0 表示这次失败不是上游回的状态行。
	rawFailure               error           // 原始上游协议里首个失败事件, 转换后的错误可能只剩整理后的措辞。
	usage                    *llm.Usage      // 已确认的最新上游用量，失败终态也保留。
	messageUsage             anthropic.Usage // Messages 累积 usage；增量事件省略的字段不能清零。
	committed                bool            // 流式结果已移交消费方, 停止预读拦截并由消费方归还连接。
	outputLimited            bool            // 原始上游流宣告过停在输出长度上限(见 endsAtOutputLimit)。
}

// OnOutboundRawRequest 在转换后的上游请求上重建客户端 User-Agent, 并应用渠道参数和自定义 Header。
func (m *conversionMiddleware) OnOutboundRawRequest(_ context.Context, request *httpclient.Request) (*httpclient.Request, error) {
	// 客户端 UA 属于库自管头, 跨协议转换后需显式重建, 让上游按原浏览器/客户端指纹计费与限流。
	if m.userAgent != "" {
		request.Headers.Set("User-Agent", m.userAgent)
	}
	// 先清掉目标协议不认的字段, 再应用渠道参数: 顺序反过来会让渠道显式覆盖的值得不到尊重。
	dropForeignChatFields(m.format, request)
	if err := applyChannelConfig(m.channel, request, m.clientHeaders); err != nil {
		return nil, err
	}
	// 必须按最终目标协议设置；Responses / Messages 入站没有 Chat 的 stream_options。
	if m.format == llm.APIFormatOpenAIChatCompletion {
		var payload struct {
			Stream bool `json:"stream"`
		}
		if json.Unmarshal(request.Body, &payload) == nil && payload.Stream {
			body, err := sjson.SetBytes(request.Body, "stream_options.include_usage", true)
			if err != nil {
				return nil, err
			}
			request.Body = body
			if len(request.JSONBody) > 0 {
				request.JSONBody = slices.Clone(body)
			}
		}
	}
	return request, nil
}

// dropForeignChatFields 清掉转换到 Chat Completions 的请求体里 OpenAI 专有、别家 schema 不认的字段。
//
// 客户端按自己的协议发请求, 其中一些字段是那家协议专有的; 跨协议转换只做协议间的等价改写,
// 这类字段会"位置不变地"留在体里, 于是被上游当成未知字段整轮拒绝 —— 实测 Codex 用 Responses 协议发的
// prompt_cache_key 经转换后仍出现在 Chat 体里, DeepSeek 系端点直接 400 UNKNOWN_FIELD
// ({"code":"UNKNOWN_FIELD","message":"未知请求字段：prompt_cache_key"}), 整条链路每一轮都失败。
// 它是 OpenAI 的缓存粘性提示, 只对 OpenAI 侧有意义, 对不认它的上游删掉不影响正确性。
//
// 只在本路径(跨协议转换)删: 同协议透传仍原样转发客户端请求体, 那时字段属于发它那家自己的语义, 该不该发由客户端决定。
// 只删有实测证据的字段: 其余 OpenAI 专有字段(store / safety_identifier / verbosity 等)先留着, 等哪家上游真的报了再加。
func dropForeignChatFields(format llm.APIFormat, request *httpclient.Request) {
	if request == nil || format != llm.APIFormatOpenAIChatCompletion || len(request.Body) == 0 {
		return
	}
	if !bytes.Contains(request.Body, []byte(promptCacheKeyField)) {
		return // 绝大多数请求没有这个字段, 不做多余的解析与重编码。
	}
	next, err := sjson.DeleteBytes(request.Body, promptCacheKeyField)
	if err != nil {
		// 删不掉说明请求体不是预期形状, 宁可原样转发也不要在这里把请求改坏。
		return
	}
	request.Body = next
	if len(request.JSONBody) > 0 {
		request.JSONBody = slices.Clone(next)
	}
}

// OnOutboundRawError 保留上游错误状态码携带的原始正文与状态码。
// 协议库会把 *httpclient.Error 转成它自己的错误形状, 额度规则只看得到后者, 故两者在此各留一份。
func (m *conversionMiddleware) OnOutboundRawError(_ context.Context, err error) {
	var failure *httpclient.Error
	if errors.As(err, &failure) {
		m.rawBody = slices.Clone(failure.Body)
		m.rawStatus = failure.StatusCode
	}
}

// OnOutboundRawResponse 保留上游成功响应的原始正文, 供后续转换或终态校验失败时诊断。
func (m *conversionMiddleware) OnOutboundRawResponse(_ context.Context, response *httpclient.Response) (*httpclient.Response, error) {
	m.rawBody = slices.Clone(response.Body)
	// 200 之下的失败终态(Responses 以 200 下发 error 事件)也按一次带正文的失败记, 额度规则才看得到它。
	m.rawStatus = response.StatusCode
	if m.format == llm.APIFormatOpenAIResponse {
		var parsed responses.Response
		if err := json.Unmarshal(response.Body, &parsed); err != nil {
			return nil, err
		}
		if parsed.Usage != nil {
			m.usage = parsed.Usage.ToUsage()
		}
		if err := validateResponsesOutcome(&parsed); err != nil {
			return nil, err
		}
	}
	return response, nil
}

// OnOutboundRawStream 在预读期间确认上游协议终态并采集原始用量。
// 实现保留在 conversion_stream.go: 本地版在 validatedUpstreamStream 中同时完成终态校验与
// 原始用量采集(observeRawUsage, 含 Messages messageUsage 累积), 是上游仅做 Responses 终态拦截
// 版本的超集; 上游新增的 committed 短路语义以指针并入, 提交后不再拦截。

// markOutputLimited 给转换路径上由协议库判出的空回复补上"停在输出长度上限"的标记:
// 库的空回复检测只看有没有内容, 不看原始上游的停止原因; 非流式路径已由 validateResponse 标过, 不重复包。
func (m *conversionMiddleware) markOutputLimited(err error) error {
	if m.outputLimited && errors.Is(err, llm.ErrEmptyResponse) && !errors.Is(err, errOutputLimitBeforeContent) {
		return fmt.Errorf("%w (%w)", err, errOutputLimitBeforeContent)
	}
	return err
}

// OnOutboundLlmResponse 取得非流式用量并在回转客户端协议前校验上游终态。
func (m *conversionMiddleware) OnOutboundLlmResponse(_ context.Context, response *llm.Response) (*llm.Response, error) {
	if response == nil {
		return nil, errors.New("upstream response is empty")
	}
	m.usage = response.Usage
	if err := validateResponse(m.format, response); err != nil {
		return nil, err
	}
	return response, nil
}

// sendConverted 经 axonhub pipeline 把客户端请求转换成渠道协议后请求上游, 响应再转换回客户端协议。
func sendConverted(ctx context.Context, format llm.APIFormat, raw *httpclient.Request, channel model.Channel, key model.ChannelKey, outbound transformer.Outbound, streaming bool) (*upstreamResponse, error) {
	if err := validateConversionReferences(format, outbound.APIFormat(), raw); err != nil {
		return nil, err
	}
	var inbound transformer.Inbound
	switch format {
	case llm.APIFormatOpenAIResponse:
		inbound = responses.NewInboundTransformer()
	case llm.APIFormatAnthropicMessage:
		inbound = anthropic.NewInboundTransformer()
	default:
		inbound = openai.NewInboundTransformer()
	}

	ctx = traceChannel(ctx, channel)

	httpClient, closeIdle, err := resolveUpstreamClient(channel, key)
	if err != nil {
		return nil, markLocalSetup(err)
	}
	middleware := &conversionMiddleware{channel: channel, format: outbound.APIFormat(), userAgent: raw.Headers.Get("User-Agent"), clientHeaders: raw.Headers}
	// 流式响应要等消费方读完才能归还连接, 故只在提交流式结果那一处移交, 其余出口一律就地归还。
	if closeIdle != nil {
		defer func() {
			if !middleware.committed {
				closeIdle()
			}
		}()
	}
	processor := pipeline.NewFactory(httpclient.NewHttpClientWithClient(httpClient)).Pipeline(
		inbound,
		outbound,
		// 正重试预算启用库的输出前预读; 当前出站转换器未实现库的重试接口, 失败仍交回 Forward 重试。
		// 空回复检测让预读在"走到终态却没有任何内容"时返回 ErrEmptyResponse, 由 Forward 按成员失败换目标, 不提交空流。
		pipeline.WithRetry(1, 0, 0),
		pipeline.WithEmptyResponseDetection(),
		pipeline.WithMiddlewares(middleware),
	)
	result, err := processor.Process(ctx, raw)
	err = middleware.markOutputLimited(err)
	if err != nil {
		partial := &upstreamResponse{usage: middleware.usage}
		// 上游确实回过一条状态行时, 把状态码与原文包成与透传路径同一种错误:
		// 额度规则按这两样判定, 而协议库的转换结果只剩它自己整理过的措辞。
		if middleware.rawStatus >= http.StatusBadRequest {
			return partial, &upstreamHTTPError{Status: middleware.rawStatus, Body: middleware.rawBody}
		}
		if len(middleware.rawBody) > 0 {
			return partial, fmt.Errorf("%w: %s", err, middleware.rawBody)
		}
		return partial, err
	}
	if !streaming {
		return &upstreamResponse{body: slices.Clone(result.Response.Body), usage: middleware.usage}, nil
	}

	events := &clientErrorStream{source: result.EventStream, format: format, sourceError: func() error { return middleware.rawFailure }}
	for events.Next() {
		event := events.Current()
		if event == nil || len(event.Data) == 0 {
			continue
		}
		last, err := inspectStreamEvent(format, event)
		if err != nil {
			events.Close()
			return &upstreamResponse{usage: middleware.usage}, streamEventFailure(err, event)
		}
		middleware.committed = true
		return &upstreamResponse{events: events, first: event, last: last, closeIdle: closeIdle, streamUsage: func() *llm.Usage { return middleware.usage }}, nil
	}

	err = middleware.markOutputLimited(events.Err())
	events.Close()
	if err == nil {
		err = errors.New("upstream stream ended before first event")
	}
	return nil, err
}
