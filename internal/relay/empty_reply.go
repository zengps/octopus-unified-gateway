package relay

import (
	"bytes"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/tidwall/gjson"
)

// 空回复拦截: 上游以 200 走完了协议终态, 却一个内容都没给(没有文本, 工具调用, 思维内容或签名)。
// 这样的回复提交给客户端就是一条"成功"的空回合, 客户端会把它当作完整答复存进会话。
// 判定口径与 AxonHub 的 hasResponseContent 一致: 文本, 工具调用, 思维内容, 思维签名, 拒答与音频都算内容。
// 在提交前识别出来就按一次成员失败处理(重试或换成员, 占用同一份发送预算), 永远不记成功。

// maxRawEventBytes 是失败事件原文保留进错误文本与响应体的上限: 足够看清站方给的 message/code, 又不至于撑大日志快照。
const maxRawEventBytes = 2048

// trimRawEvent 把上游原文截到 maxRawEventBytes 以内, 截断点退到 UTF-8 字符边界, 并注明原长。
func trimRawEvent(data []byte) string {
	data = bytes.TrimSpace(data)
	if len(data) <= maxRawEventBytes {
		return string(data)
	}
	cut := maxRawEventBytes
	for cut > 0 && !utf8.RuneStart(data[cut]) {
		cut--
	}
	return fmt.Sprintf("%s…(%d bytes total)", data[:cut], len(data))
}

// errOutputLimitBeforeContent 标出一种特殊的空回复: 上游停在输出长度上限, 此前一个可见内容都没写 ——
// 推理模型把整份输出额度花在了不下发的思考上。转发照样把它当空回复换成员(客户端拿到空回合同样没用),
// 测活则据此认定链路与模型都在工作: 测活给的额度很小, 装不下思考不等于渠道坏了。
var errOutputLimitBeforeContent = errors.New("output limit reached before any visible content")

// emptyReplyError 是空回复的失败原因: 包着 llm.ErrEmptyResponse 以便按类型识别, 并带上触发判定的终态事件原文。
// outputLimited 表示上游是因为输出长度上限才停下的, 此时错误同时包着 errOutputLimitBeforeContent。
func emptyReplyError(event []byte, outputLimited bool) error {
	cause := llm.ErrEmptyResponse
	if outputLimited {
		cause = fmt.Errorf("%w (%w)", llm.ErrEmptyResponse, errOutputLimitBeforeContent)
	}
	if len(event) == 0 {
		return fmt.Errorf("%w: upstream reached its terminal event without any content", cause)
	}
	return fmt.Errorf("%w: upstream reached its terminal event without any content: %s", cause, trimRawEvent(event))
}

// finishedAtOutputLimit 判断非流式统一响应是否停在输出长度上限: 各协议的出站转换器都把它映射成 "length"
// (Messages 的 stop_reason=max_tokens, Responses 的 incomplete/max_output_tokens, Chat 本身的 length)。
func finishedAtOutputLimit(response *llm.Response) bool {
	for _, choice := range response.Choices {
		if choice.FinishReason != nil && *choice.FinishReason == "length" {
			return true
		}
	}
	return false
}

// endsAtOutputLimit 判断一个原始流事件是否宣告上游停在了输出长度上限, 按上游协议各自的写法识别。
func endsAtOutputLimit(format llm.APIFormat, event *httpclient.StreamEvent) bool {
	parsed := gjson.ParseBytes(event.Data)
	switch format {
	case llm.APIFormatAnthropicMessage:
		return parsed.Get("type").String() == "message_delta" && parsed.Get("delta.stop_reason").String() == "max_tokens"
	case llm.APIFormatOpenAIChatCompletion:
		for _, choice := range parsed.Get("choices").Array() {
			if choice.Get("finish_reason").String() == "length" {
				return true
			}
		}
		return false
	case llm.APIFormatOpenAIResponse:
		return parsed.Get("type").String() == "response.incomplete" &&
			parsed.Get("response.incomplete_details.reason").String() == "max_output_tokens"
	}
	return false
}

// streamEventError 把上游自己下发的失败事件与它的原始正文绑在一起:
// 协议解析只保留整理过的 message/code/type, 站方塞在其他字段里的话(非标准错误形状, 附加说明)就会丢;
// 错误文本, 失败轮次历史与请求日志的响应体统一用同一段原文, 日志页读到的就是站方原话。
type streamEventError struct {
	err error  // inspectStreamEvent 给出的带类型判定, isUpstreamFailureEvent 经 Unwrap 仍能认出它。
	raw string // trimRawEvent 截断后的事件原文。
}

func (e *streamEventError) Error() string { return fmt.Sprintf("%s: %s", e.err, e.raw) }
func (e *streamEventError) Unwrap() error { return e.err }

// streamEventFailure 把流事件的错误与触发它的事件原文包成 streamEventError。
func streamEventFailure(err error, event *httpclient.StreamEvent) error {
	if err == nil || event == nil || len(event.Data) == 0 {
		return err
	}
	return &streamEventError{err: err, raw: trimRawEvent(event.Data)}
}

// rawStreamEventError 取出错误里保留的上游事件原文, 没有保留时返回空串。
func rawStreamEventError(err error) string {
	var failure *streamEventError
	if errors.As(err, &failure) {
		return failure.raw
	}
	return ""
}

// endsWithoutContent 判断一个尚未提交的流事件是否宣告了回复结束。
// 只在提交前调用: 提交前的循环一遇到内容就提交, 走到这里的结束事件之前必然没有任何内容, 即为空回复。
// last 是 inspectStreamEvent 的判定(协议级流终态); Messages 的 message_delta 带 stop_reason, Chat 只带 finish_reason
// 的分片都已宣告结束, 但不是流的最后一个事件, 需要单独认出来。
func endsWithoutContent(format llm.APIFormat, event *httpclient.StreamEvent, last bool) bool {
	parsed := gjson.ParseBytes(event.Data)
	switch format {
	case llm.APIFormatAnthropicMessage:
		switch parsed.Get("type").String() {
		case "message_stop":
			return true
		case "message_delta":
			return parsed.Get("delta.stop_reason").String() != ""
		}
		return false
	case llm.APIFormatOpenAIChatCompletion:
		if last {
			return true // [DONE]
		}
		choices := parsed.Get("choices").Array()
		if len(choices) == 0 || len(parsed.Get("citations").Array()) > 0 {
			return false
		}
		for _, choice := range choices {
			if choice.Get("finish_reason").String() == "" || choice.Get("message").Type != gjson.Null ||
				len(choice.Get("logprobs.content").Array()) > 0 || len(choice.Get("logprobs.refusal").Array()) > 0 ||
				chatDeltaHasContent(choice.Get("delta")) {
				return false
			}
		}
		return true
	case llm.APIFormatOpenAIResponse:
		switch parsed.Get("type").String() {
		case "response.completed", "response.incomplete":
			return !responsesOutputHasContent(parsed.Get("response.output"))
		}
		return false
	}
	return false
}

// chatDeltaHasContent 判断 Chat 增量里除 role 之外是否有非空字段: 文本, 工具调用, 思维内容, 拒答, 音频都算。
func chatDeltaHasContent(delta gjson.Result) bool {
	content := false
	delta.ForEach(func(key, value gjson.Result) bool {
		if key.Str == "role" {
			return true
		}
		empty := value.Type == gjson.Null || (value.Type == gjson.String && value.Str == "") ||
			(value.IsArray() && len(value.Array()) == 0) || (value.IsObject() && len(value.Map()) == 0)
		content = !empty
		return !content
	})
	return content
}

// responsesOutputHasContent 判断 Responses 终态里的 output 是否带内容:
// 消息要有非空文本或拒答, 推理要有加密内容或非空摘要/正文, 其余条目(函数调用, 工具调用等)本身即内容。
func responsesOutputHasContent(output gjson.Result) bool {
	for _, item := range output.Array() {
		switch item.Get("type").String() {
		case "message":
			for _, part := range item.Get("content").Array() {
				if part.Get("text").String() != "" || part.Get("refusal").String() != "" {
					return true
				}
			}
		case "reasoning":
			if item.Get("encrypted_content").String() != "" {
				return true
			}
			for _, part := range append(item.Get("summary").Array(), item.Get("content").Array()...) {
				if part.Get("text").String() != "" {
					return true
				}
			}
		default:
			return true
		}
	}
	return false
}

// responsesDoneIsEmpty 认出 Responses 流里不带内容的收尾事件: 空文本的 done, 空的 part.done 与空消息/推理条目的 done。
// 这些事件只是给空占位收尾, 提交前与启动事件一样暂存, 不能因为它们不是 added/delta 就把一条空回复提交出去。
func responsesDoneIsEmpty(event *httpclient.StreamEvent) bool {
	parsed := gjson.ParseBytes(event.Data)
	switch parsed.Get("type").String() {
	case "response.output_text.done", "response.reasoning_summary_text.done", "response.reasoning_text.done":
		return parsed.Get("text").String() == ""
	case "response.refusal.done":
		return parsed.Get("refusal").String() == ""
	case "response.content_part.done", "response.reasoning_summary_part.done":
		part := parsed.Get("part")
		return part.Get("text").String() == "" && part.Get("refusal").String() == ""
	case "response.output_item.done":
		item := parsed.Get("item")
		switch item.Get("type").String() {
		case "message", "reasoning":
			return !responsesOutputHasContent(gjson.Parse("[" + item.Raw + "]"))
		}
	}
	return false
}

// responseHasContent 是非流式响应的空回复判定, 规则同 AxonHub hasResponseContent 中与对话相关的部分。
func responseHasContent(response *llm.Response) bool {
	if response == nil {
		return false
	}
	for _, choice := range response.Choices {
		if messageHasContent(choice.Message) || messageHasContent(choice.Delta) {
			return true
		}
	}
	return false
}

func messageHasContent(message *llm.Message) bool {
	if message == nil {
		return false
	}
	return (message.Content.Content != nil && *message.Content.Content != "") ||
		len(message.Content.MultipleContent) > 0 ||
		len(message.ToolCalls) > 0 ||
		(message.ReasoningContent != nil && *message.ReasoningContent != "") ||
		(message.Reasoning != nil && *message.Reasoning != "") ||
		(message.ReasoningSignature != nil && *message.ReasoningSignature != "") ||
		message.Refusal != "" ||
		(message.Audio != nil && (message.Audio.Data != "" || message.Audio.Transcript != ""))
}
