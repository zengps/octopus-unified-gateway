package op

import (
	"fmt"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/charmbracelet/log"
)

// ChannelKeyAutoDisable 停用命中额度规则的那一把凭据, 并在它身上记下命中的规则与上游原文。
// 只动这一把 key: 同一渠道下的凭据各自对应一份额度, 一把耗尽不代表别家也耗尽。
//
// 记录与启用状态一并落库, 转发链路随即可从缓存读到停用状态, 下一个请求就会绕过这把凭据。
// 重开只由人工触发: 人把凭据拨回启用时 ChannelUpdate 会清掉这两个字段,
// 于是"自动停用"与"人工停用"在库里是两种可区分的事实, 不会互相覆盖。
func ChannelKeyAutoDisable(channelKey model.ChannelKey, rule model.QuotaRule, status int, body string) error {
	reason := rule.Reason(body)
	now := time.Now().Truncate(time.Second)

	if err := db.GetDB().Model(&model.ChannelKey{}).Where("id = ?", channelKey.ID).
		Updates(map[string]any{
			"enabled":              false,
			"auto_disabled_reason": reason,
			"auto_disabled_at":     now,
		}).Error; err != nil {
		return fmt.Errorf("failed to disable channel key: %w", err)
	}

	channelKeyStatsNeedUpdateLock.Lock()
	defer channelKeyStatsNeedUpdateLock.Unlock()

	if cached, ok := channelKeyCache.Get(channelKey.ID); ok {
		// 统计是转发链路在缓存里累加的, 比库里的行新; 只改启停与停用记录, 不整行覆盖。
		cached.Enabled = false
		cached.AutoDisabledReason = reason
		cached.AutoDisabledAt = &now
		channelKeyCache.Set(cached.ID, cached)
	}
	log.Warnf("channel key %d (%s) disabled by quota rule [%d %q]: %s",
		channelKey.ID, channelKey.Name, status, rule.BodyContains, reason)
	return nil
}