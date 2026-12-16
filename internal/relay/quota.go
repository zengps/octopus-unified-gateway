package relay

import (
	"errors"

	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/op"
	"github.com/charmbracelet/log"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

// upstreamFailure 从一轮失败里取出上游状态码与响应正文; 取不到状态码时 ok 为 false。
// 各条转发路径的错误形状不同: 协议库把自己的 *httpclient.Error 转成 *llm.ResponseError,
// 本地透传与图片路径则用 upstreamHTTPError。本地构造请求失败、上下文取消与超时都没有状态码,
// 于是它们同样取不到状态码, 也就不会命中任何额度规则。
func upstreamFailure(err error) (int, string, bool) {
	var apiError *httpclient.Error
	if errors.As(err, &apiError) && apiError.StatusCode > 0 {
		return apiError.StatusCode, string(apiError.Body), true
	}
	var upstreamError *upstreamHTTPError
	if errors.As(err, &upstreamError) {
		return upstreamError.Status, string(upstreamError.Body), true
	}
	// 走到这里的协议库错误只剩它自己的正文解析结果; 转换层若保留了上游原文, 会先命中上面的分支。
	var responseError *llm.ResponseError
	if errors.As(err, &responseError) && responseError != nil && responseError.StatusCode >= 400 {
		return responseError.StatusCode, responseError.Error(), true
	}
	return 0, "", false
}

// applyQuotaRule 在一轮失败命中渠道的额度规则时停用这一把凭据, 返回是否已停用。
// 只停命中的那把凭据: 同一渠道下每把 key 各有一份额度, 一把耗尽不代表别家也耗尽, 停整条渠道等于白白关掉可用额度。
//
// 停用之后该成员在下一轮读取分组时已不可选(可用性按凭据启停现算), 本次请求无需在这里冷却它:
// 分组每轮都重新读一遍, 已停用的凭据不会再被选中。
func applyQuotaRule(channel model.Channel, channelKey model.ChannelKey, err error) bool {
	status, body, ok := upstreamFailure(err)
	if !ok {
		return false
	}
	rule, matched := model.MatchQuotaRule(channel.QuotaRules, status, body)
	if !matched {
		return false
	}
	if rule.Action != model.QuotaActionDisableKey {
		// 动作是枚举, 以后还会加停用整条渠道之类; 认不出的动作一律不动手, 免得按猜测改了别的状态。
		return false
	}
	if disableErr := op.ChannelKeyAutoDisable(channelKey, rule, status, body); disableErr != nil {
		log.Warnf("quota rule matched but the channel key could not be disabled: %v", disableErr)
		return false
	}
	return true
}