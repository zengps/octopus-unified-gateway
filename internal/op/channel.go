package op

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bestruirui/octopus/internal/db"
	"github.com/bestruirui/octopus/internal/model"
	"github.com/bestruirui/octopus/internal/utils/cache"
	"github.com/charmbracelet/log"
	"gorm.io/gorm"
)

var (
	channelCache      = cache.New[int, model.Channel](16)      // 渠道配置的进程内副本。
	channelKeyCache   = cache.New[int, model.ChannelKey](16)   // 渠道凭据的进程内副本。
	channelModelCache = cache.New[int, model.ChannelModel](16) // 渠道模型的进程内副本。
	channelGrantCache = cache.New[int, model.ChannelGrant](16) // 渠道授权的进程内副本。
)

// 已定义的全部协议位, 用于校验提交的协议掩码。
const definedProtocols = model.ProtocolOpenAIChatCompletion | model.ProtocolOpenAIResponse |
	model.ProtocolAnthropicMessage | model.ProtocolOpenAIImage

// ChannelDetailGet 返回指定渠道的完整配置, 供编辑表单读取。
func ChannelDetailGet(id int) (model.ChannelDetail, error) {
	channel, ok := channelCache.Get(id)
	if !ok {
		return model.ChannelDetail{}, fmt.Errorf("channel not found")
	}
	return channelDetail(channel), nil
}

// ChannelStatsList 返回全部渠道及其模型的累计统计, 自带名称与启停状态, 同时充当列表页的渠道列表。
// 不带整份配置: 路径, 代理与凭据明文只在编辑时用得上, 由 ChannelDetailGet 按主键单独给出。
// 另带进程内运行态(在途数, 每把凭据的启停与自动停用记录, 最近一小时的健康格): 列表页与统计弹窗都读这一条。
func ChannelStatsList() []model.ChannelStats {
	stats := channelStatsFromCache(
		func(channel model.Channel) model.StatsMetrics { return channel.StatsMetrics },
		func(channelModel model.ChannelModel) model.StatsMetrics { return channelModel.StatsMetrics },
	)
	fillChannelRuntime(stats, time.Now())
	return stats
}

// ChannelStatsListSince 返回全部渠道及其模型在 since 当天及其之后的统计, since 为 20060102 格式。
// 渠道与模型的集合仍取自缓存而非按日明细: 该响应同时充当列表页的渠道列表, 周期内没有请求的渠道也要列出,
// 只是统计各项为零。
// 运行态不按周期切换: 在途数与健康格描述的是此刻, 读一个月的窗口时它们仍是此刻的值, 不是那一月的累计。
func ChannelStatsListSince(ctx context.Context, since string) ([]model.ChannelStats, error) {
	channelTotals, modelTotals, err := StatsChannelDailyRange(ctx, since)
	if err != nil {
		return nil, err
	}
	stats := channelStatsFromCache(
		func(channel model.Channel) model.StatsMetrics { return channelTotals[channel.ID] },
		func(channelModel model.ChannelModel) model.StatsMetrics { return modelTotals[channelModel.ID] },
	)
	fillChannelRuntime(stats, time.Now())
	return stats, nil
}

// channelStatsFromCache 组装每个渠道的模型列表与累计统计; 两份累计由调用方按周期给出。
// 两个列表接口共用这一处: 唯一的差别是统计取自缓存还是按日明细, 其余形状必须完全一致。
func channelStatsFromCache(
	channelMetrics func(model.Channel) model.StatsMetrics,
	channelModelMetrics func(model.ChannelModel) model.StatsMetrics,
) []model.ChannelStats {
	modelsByChannel := make(map[int][]model.ChannelModelStats, channelCache.Len())
	for _, channelModel := range channelModelCache.GetAll() {
		modelsByChannel[channelModel.ChannelID] = append(modelsByChannel[channelModel.ChannelID], model.ChannelModelStats{
			ModelID:      channelModel.ID,
			ModelName:    channelModel.Name,
			StatsMetrics: channelModelMetrics(channelModel),
		})
	}
	stats := make([]model.ChannelStats, 0, channelCache.Len())
	for _, channel := range channelCache.GetAll() {
		models := modelsByChannel[channel.ID]
		if models == nil {
			models = []model.ChannelModelStats{}
		}
		stats = append(stats, model.ChannelStats{
			ChannelID:    channel.ID,
			ChannelName:  channel.Name,
			Enabled:      channel.Enabled,
			Models:       models,
			StatsMetrics: channelMetrics(channel),
		})
	}
	return stats
}

// ChannelCreate 创建渠道及其凭据, 模型与授权, 返回创建后的完整配置。
// 三者在同一事务内落库: 授权按名称引用两侧, 待凭据与模型拿到主键后由 syncChannelGrants 解析,
// 由此建一个带授权的渠道只需一趟请求。
func ChannelCreate(detail *model.ChannelDetail, ctx context.Context) (*model.ChannelDetail, error) {
	accountWriteMu.Lock()
	defer accountWriteMu.Unlock()
	if err := normalizeChannelDetail(detail); err != nil {
		return nil, err
	}

	channel := model.Channel{ChannelConfig: detail.ChannelConfig}
	if err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := prepareChannelSave(tx, detail); err != nil {
			return err
		}
		channel.ChannelConfig = detail.ChannelConfig
		if err := tx.Create(&channel).Error; err != nil {
			return fmt.Errorf("failed to create channel: %w", err)
		}
		// GORM's default:true also fills an explicitly disabled new channel.
		// Shadow imports must remain disabled in both the database and cache.
		channel.Enabled = detail.Enabled
		if err := tx.Model(&model.Channel{}).Where("id = ?", channel.ID).Update("enabled", detail.Enabled).Error; err != nil {
			return err
		}
		_, err := syncChannelChildren(tx, channel.ID, detail)
		return err
	}); err != nil {
		return nil, err
	}

	if err := accountRefreshCache(ctx); err != nil {
		return nil, err
	}
	channelCache.Set(channel.ID, channel)
	// 凭据, 模型与授权的主键都在事务内分配, 此刻只在库里; 重载子表缓存以让授权候选与转发都能查到。
	if err := reloadChannelChildren(ctx, channel.ID); err != nil {
		return nil, err
	}
	created := channelDetail(channel)
	return &created, nil
}

// ChannelUpdate 按提交的完整配置整体替换渠道及其凭据, 模型与授权, 返回刷新后的配置。
// 提交即全量而非按字段比对增量: 渠道是人工编辑的十几个字段, 表单本就一次给出完整配置,
// 未列出的凭据与模型会被删除并级联删除其授权。
func ChannelUpdate(detail *model.ChannelDetail, ctx context.Context) (*model.ChannelDetail, error) {
	accountWriteMu.Lock()
	defer accountWriteMu.Unlock()
	if _, ok := channelCache.Get(detail.ID); !ok {
		return nil, fmt.Errorf("channel not found")
	}
	if err := normalizeChannelDetail(detail); err != nil {
		return nil, err
	}

	renamed := false
	if err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := prepareChannelSave(tx, detail); err != nil {
			return err
		}
		// 逐列点名而不整行覆盖: 全量提交下 enabled 置假与被清空的可选字段都必须落库, 按零值跳过会写不进去;
		// 而统计列由转发累加, 不在提交范围内, 整行覆盖会把它抹回提交时的旧值。
		if err := tx.Model(&model.Channel{}).Where("id = ?", detail.ID).
			Select("name", "dialect", "enabled", "base_url",
				"openai_chat_completion_path", "openai_response_path", "anthropic_message_path",
				"openai_image_generation_path", "openai_image_edit_path",
				"proxy", "channel_proxy", "custom_header", "param_override", "match_regex",
				"persona", "persona_profile", "persona_gate", "persona_auth",
				"persona_instructions", "isolation", "body_operations", "omp_history_compatibility", "quota_rules").
			Updates(&model.Channel{ChannelConfig: detail.ChannelConfig}).Error; err != nil {
			return fmt.Errorf("failed to update channel: %w", err)
		}
		var err error
		renamed, err = syncChannelChildren(tx, detail.ID, detail)
		return err
	}); err != nil {
		return nil, err
	}
	if err := accountRefreshCache(ctx); err != nil {
		return nil, err
	}

	// 缓存条目由提交的配置重建, 统计从原条目搬过来: 它含本轮尚未落库的累加, 比库内的行更新。
	channelStatsNeedUpdateLock.Lock()
	channel := model.Channel{ID: detail.ID, ChannelConfig: detail.ChannelConfig}
	if cached, ok := channelCache.Get(detail.ID); ok {
		channel.StatsMetrics = cached.StatsMetrics
	}
	channelCache.Set(detail.ID, channel)
	channelStatsNeedUpdateLock.Unlock()

	// 凭据, 模型与授权的增删都会改变可选路由集合, 重载该渠道的三类缓存并刷新分组。
	if err := reloadChannelChildren(ctx, detail.ID); err != nil {
		return nil, err
	}
	if err := groupRefreshCache(ctx); err != nil {
		return nil, fmt.Errorf("failed to refresh groups: %w", err)
	}
	if renamed {
		if err := scheduledProbeRefreshCache(ctx); err != nil {
			return nil, fmt.Errorf("failed to refresh scheduled probes: %w", err)
		}
	}
	updated := channelDetail(channel)
	return &updated, nil
}

// normalizeChannelConfig 补齐提交配置中的默认值并校验协议路径。
// 路径留空会与地址拼成错误的上游地址, 故一律回退到协议默认路径; Header 恒为数组, 免得落库后读出 null。
// 全部字段在此去空白: 落库后的配置被读侧无条件信任, 空白与空串都不会再传到转发链路。
func normalizeChannelConfig(config model.ChannelConfig) (model.ChannelConfig, error) {
	config = defaultChannelConfig(config)
	config.Name = strings.TrimSpace(config.Name)
	if config.Name == "" {
		return config, fmt.Errorf("channel name is required")
	}
	config.BaseURL = strings.TrimSpace(config.BaseURL)
	if config.BaseURL == "" {
		return config, fmt.Errorf("channel base url is required")
	}
	if config.Dialect == "" {
		config.Dialect = model.DialectGeneric
	}
	var err error
	if config.OpenAIChatCompletionPath, err = normalizedPath(config.OpenAIChatCompletionPath, "/v1/chat/completions"); err != nil {
		return config, err
	}
	if config.OpenAIResponsePath, err = normalizedPath(config.OpenAIResponsePath, "/v1/responses"); err != nil {
		return config, err
	}
	if config.AnthropicMessagePath, err = normalizedPath(config.AnthropicMessagePath, "/v1/messages"); err != nil {
		return config, err
	}
	if config.OpenAIImageGenerationPath, err = normalizedPath(config.OpenAIImageGenerationPath, "/v1/images/generations"); err != nil {
		return config, err
	}
	if config.OpenAIImageEditPath, err = normalizedPath(config.OpenAIImageEditPath, "/v1/images/edits"); err != nil {
		return config, err
	}
	if config.CustomHeader == nil {
		config.CustomHeader = []model.CustomHeader{}
	}
	for i, header := range config.CustomHeader {
		header.HeaderKey = strings.TrimSpace(header.HeaderKey)
		switch header.Op = strings.ToLower(strings.TrimSpace(header.Op)); header.Op {
		case "", model.CustomHeaderOpSet:
			header.Op = ""
		case model.CustomHeaderOpDelete:
			header.HeaderValue = ""
		default:
			return config, fmt.Errorf("custom header %q: unsupported op %q", header.HeaderKey, header.Op)
		}
		config.CustomHeader[i] = header
	}

	// 额度规则随提交整体替换: 规则是人工按序写的判定, 一条一条比对增量只会把顺序关系弄丢。
	if config.QuotaRules, err = model.NormalizeQuotaRules(config.QuotaRules); err != nil {
		return config, err
	}

	config.ChannelProxy = strings.TrimSpace(config.ChannelProxy)
	config.ParamOverride = strings.TrimSpace(config.ParamOverride)
	config.MatchRegex = strings.TrimSpace(config.MatchRegex)
	return config, nil
}

// normalizeChannelDetail 规范化整份提交配置; 渠道自身的字段交由 normalizeChannelConfig 处理。
// 凭据, 模型与授权的名称在此去空白并校验非空: 名称是三者的匹配与引用依据, 集中在入口清理后,
// 下游三个同步函数拿到的即是干净数据, 无需各自再 trim 一遍。
func normalizeChannelDetail(detail *model.ChannelDetail) error {
	config, err := normalizeChannelConfig(detail.ChannelConfig)
	if err != nil {
		return err
	}
	detail.ChannelConfig = config

	for i := range detail.Keys {
		detail.Keys[i].Name = strings.TrimSpace(detail.Keys[i].Name)
		if detail.Keys[i].Name == "" {
			return fmt.Errorf("channel key name is required")
		}
		// 凭据两端的空白会被原样拼进认证 Header, 一并去掉。
		detail.Keys[i].Key = strings.TrimSpace(detail.Keys[i].Key)
	}
	for i := range detail.Models {
		detail.Models[i] = strings.TrimSpace(detail.Models[i])
		if detail.Models[i] == "" {
			return fmt.Errorf("channel model name is required")
		}
	}
	for i := range detail.Grants {
		detail.Grants[i].ModelName = strings.TrimSpace(detail.Grants[i].ModelName)
		detail.Grants[i].KeyName = strings.TrimSpace(detail.Grants[i].KeyName)
	}
	return nil
}

// syncChannelChildren 按提交的完整配置整体替换渠道下的凭据, 模型与授权。
// 凭据与模型必须先落库: 授权引用两者的主键, 新增的两者在同一事务内才拿得到。
// 返回值 renamed 表示有凭据改了名: 模型监控按凭据名称记排除项与顺序, 已在本事务内同步, 调用方提交后要刷新监控缓存。
func syncChannelChildren(tx *gorm.DB, channelID int, detail *model.ChannelDetail) (renamed bool, err error) {
	renames, err := syncChannelKeys(tx, channelID, detail.Keys)
	if err != nil {
		return false, err
	}
	if err := syncChannelModels(tx, channelID, detail.Models); err != nil {
		return false, err
	}
	if err := syncChannelGrants(tx, channelID, detail.Grants); err != nil {
		return false, err
	}
	if len(renames) == 0 {
		return false, nil
	}
	return true, renameProbeCredentials(tx, channelID, renames)
}

// ChannelEnabled 更新渠道启用状态。
func ChannelEnabled(id int, enabled bool, ctx context.Context) error {
	channel, ok := channelCache.Get(id)
	if !ok {
		return fmt.Errorf("channel not found")
	}
	if err := db.GetDB().WithContext(ctx).Model(&model.Channel{}).Where("id = ?", id).Update("enabled", enabled).Error; err != nil {
		return err
	}
	channel.Enabled = enabled
	channelCache.Set(id, channel)
	return nil
}

// ChannelDel 删除渠道及其凭据, 模型与渠道授权, 关联分组项由数据库外键级联删除。
func ChannelDel(id int, ctx context.Context) error {
	if _, ok := channelCache.Get(id); !ok {
		return fmt.Errorf("channel not found")
	}
	grantIDs := channelGrantIDs(id)
	if err := db.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if len(grantIDs) > 0 {
			if err := clearActiveItems(tx, grantIDs); err != nil {
				return err
			}
		}
		if err := tx.Delete(&model.Channel{}, id).Error; err != nil {
			return fmt.Errorf("failed to delete channel: %w", err)
		}
		return nil
	}); err != nil {
		return err
	}

	channelStatsNeedUpdateLock.Lock()
	channelCache.Del(id)
	delete(channelStatsNeedUpdate, id)
	channelStatsNeedUpdateLock.Unlock()

	channelKeyStatsNeedUpdateLock.Lock()
	deletedKeyIDs := make([]int, 0)
	for _, channelKey := range channelKeyCache.GetAll() {
		if channelKey.ChannelID == id {
			deletedKeyIDs = append(deletedKeyIDs, channelKey.ID)
			channelKeyCache.Del(channelKey.ID)
			delete(channelKeyStatsNeedUpdate, channelKey.ID)
		}
	}
	channelKeyStatsNeedUpdateLock.Unlock()

	channelModelStatsNeedUpdateLock.Lock()
	for _, channelModel := range channelModelCache.GetAll() {
		if channelModel.ChannelID == id {
			channelModelCache.Del(channelModel.ID)
			delete(channelModelStatsNeedUpdate, channelModel.ID)
		}
	}
	channelModelStatsNeedUpdateLock.Unlock()

	// 运行态随渠道一起丢弃: 同名重建的渠道不该继承上一条的在途数与健康格。
	dropChannelRuntime(id, deletedKeyIDs)

	channelGrantCache.Del(grantIDs...)
	if err := groupRefreshCache(ctx); err != nil {
		return fmt.Errorf("failed to refresh groups: %w", err)
	}
	return nil
}

// ChannelGet 返回指定渠道的缓存副本, 供转发按地址, 路径与代理构造上游请求。
// 不补齐凭据, 模型与授权: 转发所需的授权由 ChannelGrantGet 按主键单独取, 那里已连带给出两侧。
func ChannelGet(id int) (model.Channel, error) {
	channel, ok := channelCache.Get(id)
	if !ok {
		return model.Channel{}, fmt.Errorf("channel not found")
	}
	return channel, nil
}

// ChannelGrantGet 返回可用于转发的渠道授权, 并补齐其模型与凭据。
// 凭据被停用, 以及模型, 凭据缺失时一律返回错误, 使调用方拿到的授权必然可直接转发, 无需再逐项检查。
// 授权本身没有停用状态: 不再授权就删掉该组合, 无需保留一行停用记录。
func ChannelGrantGet(id int) (model.ChannelGrant, error) {
	grant, err := ChannelGrantLookup(id)
	if err != nil {
		return model.ChannelGrant{}, err
	}
	if !grant.ChannelKey.Enabled {
		return model.ChannelGrant{}, fmt.Errorf("channel key %d is disabled", grant.ChannelKey.ID)
	}
	return grant, nil
}

// ChannelGrantLookup 按主键取渠道授权并补齐模型与凭据, 不看渠道与凭据的启用开关。
// 只给测活用: 开关决定转发用不用它, 测活恰恰是为了判断该不该打开它, 不能先被开关挡住。转发一律走 ChannelGrantGet。
func ChannelGrantLookup(id int) (model.ChannelGrant, error) {
	grant, ok := channelGrantCache.Get(id)
	if !ok {
		return model.ChannelGrant{}, fmt.Errorf("channel grant not found")
	}
	channelModel, ok := channelModelCache.Get(grant.ChannelModelID)
	if !ok {
		return model.ChannelGrant{}, fmt.Errorf("channel model %d not found", grant.ChannelModelID)
	}
	channelKey, ok := channelKeyCache.Get(grant.ChannelKeyID)
	if !ok {
		return model.ChannelGrant{}, fmt.Errorf("channel key %d not found", grant.ChannelKeyID)
	}
	grant.ChannelModel = &channelModel
	grant.ChannelKey = &channelKey
	return grant, nil
}

// ChannelGrantCandidates 返回全部渠道授权及其展示字段, 供分组页选取成员。
// 可用性与 GroupList 补齐成员时同一口径: 渠道与凭据均启用即可用, 由此候选与已选成员不会各判一套。
// 两侧任一缺失的授权直接跳过: 它无法转发, 也无从展示名称。
func ChannelGrantCandidates() []model.ChannelGrantCandidate {
	candidates := make([]model.ChannelGrantCandidate, 0, channelGrantCache.Len())
	for _, grant := range channelGrantCache.GetAll() {
		channelModel, modelOK := channelModelCache.Get(grant.ChannelModelID)
		channelKey, keyOK := channelKeyCache.Get(grant.ChannelKeyID)
		if !modelOK || !keyOK {
			continue
		}
		channel, channelOK := channelCache.Get(channelModel.ChannelID)
		if !channelOK {
			continue
		}
		candidates = append(candidates, model.ChannelGrantCandidate{
			ID:          grant.ID,
			ChannelID:   channel.ID,
			ChannelName: channel.Name,
			ModelName:   channelModel.Name,
			KeyName:     channelKey.Name,
			Protocols:   grant.Protocols,
			Available:   channel.Enabled && channelKey.Enabled,
		})
	}
	// 按渠道, 模型, 凭据三级定序: 分组页按这三级组织候选且不提供排序开关, 顺序须由此处定稿。
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].ChannelID != candidates[j].ChannelID {
			return candidates[i].ChannelID < candidates[j].ChannelID
		}
		if candidates[i].ModelName != candidates[j].ModelName {
			return candidates[i].ModelName < candidates[j].ModelName
		}
		return candidates[i].KeyName < candidates[j].KeyName
	})
	return candidates
}

// channelRefreshCache 从数据库刷新渠道, 凭据, 模型与渠道授权缓存。
func channelRefreshCache(ctx context.Context) error {
	conn := db.GetDB().WithContext(ctx)
	channels := []model.Channel{}
	if err := conn.Find(&channels).Error; err != nil {
		log.Warnf("failed to get channels: %v", err)
		return err
	}
	channelKeys := []model.ChannelKey{}
	if err := conn.Find(&channelKeys).Error; err != nil {
		return err
	}
	channelModels := []model.ChannelModel{}
	if err := conn.Find(&channelModels).Error; err != nil {
		return err
	}
	channelGrants := []model.ChannelGrant{}
	if err := conn.Find(&channelGrants).Error; err != nil {
		return err
	}

	channelCache.Clear()
	channelKeyCache.Clear()
	channelModelCache.Clear()
	channelGrantCache.Clear()
	for _, channel := range channels {
		channelCache.Set(channel.ID, channel)
	}
	for _, channelKey := range channelKeys {
		channelKeyCache.Set(channelKey.ID, channelKey)
	}
	for _, channelModel := range channelModels {
		channelModelCache.Set(channelModel.ID, channelModel)
	}
	for _, grant := range channelGrants {
		channelGrantCache.Set(grant.ID, grant)
	}
	return nil
}

// reloadChannelChildren 重新加载单个渠道的凭据, 模型与渠道授权缓存。
// 存活目标保留缓存中尚未落库的统计, 避免刷新丢失本轮累加。
func reloadChannelChildren(ctx context.Context, channelID int) error {
	conn := db.GetDB().WithContext(ctx)
	channelKeys := []model.ChannelKey{}
	if err := conn.Where("channel_id = ?", channelID).Find(&channelKeys).Error; err != nil {
		return fmt.Errorf("failed to load channel keys: %w", err)
	}
	channelModels := []model.ChannelModel{}
	if err := conn.Where("channel_id = ?", channelID).Find(&channelModels).Error; err != nil {
		return fmt.Errorf("failed to load channel models: %w", err)
	}
	modelIDs := make([]int, 0, len(channelModels))
	for _, channelModel := range channelModels {
		modelIDs = append(modelIDs, channelModel.ID)
	}
	grants := []model.ChannelGrant{}
	if len(modelIDs) > 0 {
		if err := conn.Where("channel_model_id IN ?", modelIDs).Find(&grants).Error; err != nil {
			return fmt.Errorf("failed to load channel grants: %w", err)
		}
	}

	// 先按库内行覆盖再清理消失的行: 配置以库内为准, 统计以缓存为准。
	// 存活行的缓存值含尚未落库的累加, 比库内的行更新, 不能被库内的统计覆盖。
	channelKeyStatsNeedUpdateLock.Lock()
	liveKeys := make(map[int]struct{}, len(channelKeys))
	for _, channelKey := range channelKeys {
		liveKeys[channelKey.ID] = struct{}{}
		if cached, ok := channelKeyCache.Get(channelKey.ID); ok {
			channelKey.StatsMetrics = cached.StatsMetrics
		}
		channelKeyCache.Set(channelKey.ID, channelKey)
	}
	for _, cached := range channelKeyCache.GetAll() {
		if _, live := liveKeys[cached.ID]; cached.ChannelID == channelID && !live {
			channelKeyCache.Del(cached.ID)
		}
	}
	channelKeyStatsNeedUpdateLock.Unlock()

	channelModelStatsNeedUpdateLock.Lock()
	liveModels := make(map[int]struct{}, len(channelModels))
	for _, channelModel := range channelModels {
		liveModels[channelModel.ID] = struct{}{}
		if cached, ok := channelModelCache.Get(channelModel.ID); ok {
			channelModel.StatsMetrics = cached.StatsMetrics
		}
		channelModelCache.Set(channelModel.ID, channelModel)
	}
	for _, cached := range channelModelCache.GetAll() {
		if _, live := liveModels[cached.ID]; cached.ChannelID == channelID && !live {
			channelModelCache.Del(cached.ID)
		}
	}
	channelModelStatsNeedUpdateLock.Unlock()

	// 授权不带统计, 直接按库内行整体替换。
	for _, grantID := range channelGrantIDs(channelID) {
		channelGrantCache.Del(grantID)
	}
	for _, grant := range grants {
		channelGrantCache.Set(grant.ID, grant)
	}
	return nil
}

// channelDetail 把渠道缓存与其凭据, 模型和授权合并为编辑表单所需的完整配置。
// 授权按名称给出而不给主键: 名称在渠道内唯一, 提交时也按名称引用, 读写同一种寻址界面才无需翻译。
// 三个集合字段恒为数组, 空集合也给出, 免得各消费方各自兜底 null; Header 由写入侧保证已是数组。
// 三者均按名称定序: 缓存遍历顺序随机, 而编辑表单不提供排序开关, 顺序须由此处定稿。
func channelDetail(channel model.Channel) model.ChannelDetail {
	detail := model.ChannelDetail{ID: channel.ID, ChannelConfig: defaultChannelConfig(channel.ChannelConfig)}

	detail.Keys = make([]model.ChannelKeyConfig, 0)
	keyNameByID := make(map[int]string)
	for _, channelKey := range channelKeyCache.GetAll() {
		if channelKey.ChannelID == channel.ID {
			detail.Keys = append(detail.Keys, channelKey.ChannelKeyConfig)
			keyNameByID[channelKey.ID] = channelKey.Name
		}
	}
	sort.Slice(detail.Keys, func(i, j int) bool { return detail.Keys[i].Name < detail.Keys[j].Name })

	detail.Models = make([]string, 0)
	modelNameByID := make(map[int]string)
	for _, channelModel := range channelModelCache.GetAll() {
		if channelModel.ChannelID == channel.ID {
			detail.Models = append(detail.Models, channelModel.Name)
			modelNameByID[channelModel.ID] = channelModel.Name
		}
	}
	sort.Strings(detail.Models)

	// 授权按模型主键归属本渠道, 两侧主键在此翻译成名称。
	grants := make([]model.ChannelGrantConfig, 0)
	for _, grant := range channelGrantCache.GetAll() {
		modelName, ok := modelNameByID[grant.ChannelModelID]
		if !ok {
			continue
		}
		keyName, ok := keyNameByID[grant.ChannelKeyID]
		if !ok {
			continue
		}
		grants = append(grants, model.ChannelGrantConfig{ModelName: modelName, KeyName: keyName, Protocols: grant.Protocols})
	}
	sort.Slice(grants, func(i, j int) bool {
		if grants[i].ModelName != grants[j].ModelName {
			return grants[i].ModelName < grants[j].ModelName
		}
		return grants[i].KeyName < grants[j].KeyName
	})
	detail.Grants = grants
	return detail
}

// channelGrantIDs 返回指定渠道下全部渠道授权的主键。
func channelGrantIDs(channelID int) []int {
	grantIDs := make([]int, 0)
	for _, grant := range channelGrantCache.GetAll() {
		if channelModel, ok := channelModelCache.Get(grant.ChannelModelID); ok && channelModel.ChannelID == channelID {
			grantIDs = append(grantIDs, grant.ID)
		}
	}
	return grantIDs
}

// syncChannelKeys 按提交的凭据集合新增, 更新与删除渠道凭据。
// 凭据在渠道内按名称唯一, 名称作为匹配依据; 删除凭据会级联删除其渠道授权。
// 返回改名表(旧名 → 新名): 名称对不上而凭据串唯一对上时视为改名, 主键与授权保留, 调用方据此同步按名称记的引用。
func syncChannelKeys(tx *gorm.DB, channelID int, requested []model.ChannelKeyConfig) (map[string]string, error) {
	var existing []model.ChannelKey
	if err := tx.Where("channel_id = ?", channelID).Find(&existing).Error; err != nil {
		return nil, fmt.Errorf("failed to load channel keys: %w", err)
	}
	byName := make(map[string]model.ChannelKey, len(existing))
	requestedNames := make(map[string]bool, len(requested))
	retained := make(map[int]bool, len(requested))
	renames := make(map[string]string)
	for _, key := range existing {
		byName[key.Name] = key
	}
	for _, key := range requested {
		if requestedNames[key.Name] {
			return nil, fmt.Errorf("duplicate channel key name %q", key.Name)
		}
		requestedNames[key.Name] = true
	}
	for _, key := range requested {
		current, found := byName[key.Name]
		if !found && key.Key != "" {
			matches := 0
			for _, candidate := range existing {
				if !retained[candidate.ID] && !requestedNames[candidate.Name] && candidate.Key == key.Key {
					current = candidate
					matches++
				}
			}
			found = matches == 1
		}
		if found {
			if current.Name != key.Name {
				renames[current.Name] = key.Name
			}
			// 人工把凭据拨回启用即视为处理过这次自动停用: 停用记录随之清除,
			// 否则界面上会一直挂着一条"为何停用"的旧原因, 与当前状态矛盾。
			// 保留停用状态时不动记录: 提交表单不该顺带抹掉转发链路刚写下的证据。
			updates := map[string]any{"name": key.Name, "key": key.Key, "enabled": key.Enabled, "account_id": key.AccountID}
			if key.Enabled {
				updates["auto_disabled_reason"] = ""
				updates["auto_disabled_at"] = nil
			}
			if err := tx.Model(&model.ChannelKey{}).Where("id = ?", current.ID).
				Updates(updates).Error; err != nil {
				return nil, fmt.Errorf("failed to update channel key: %w", err)
			}
			retained[current.ID] = true
			continue
		}
		newKey := model.ChannelKey{ChannelID: channelID, ChannelKeyConfig: key}
		if err := tx.Create(&newKey).Error; err != nil {
			return nil, fmt.Errorf("failed to create channel key: %w", err)
		}
		if err := tx.Model(&model.ChannelKey{}).Where("id = ?", newKey.ID).
			Update("enabled", key.Enabled).Error; err != nil {
			return nil, err
		}
	}
	deleted := make([]int, 0, len(existing))
	for _, key := range existing {
		if !retained[key.ID] {
			deleted = append(deleted, key.ID)
		}
	}
	if len(deleted) == 0 {
		return renames, nil
	}
	if err := clearActiveItems(tx, grantsOf(tx, "channel_key_id", deleted)); err != nil {
		return nil, err
	}
	return renames, tx.Delete(&model.ChannelKey{}, deleted).Error
}

// syncChannelModels 按提交的模型名称集合新增与删除渠道模型。
// 模型在渠道内按名称唯一, 除名称外无可更新字段, 故提交侧直接给名称; 删除模型会级联删除其渠道授权。
func syncChannelModels(tx *gorm.DB, channelID int, requested []string) error {
	var existing []model.ChannelModel
	if err := tx.Where("channel_id = ?", channelID).Find(&existing).Error; err != nil {
		return fmt.Errorf("failed to load channel models: %w", err)
	}
	existingByName := make(map[string]model.ChannelModel, len(existing))
	for _, channelModel := range existing {
		existingByName[channelModel.Name] = channelModel
	}
	for _, requestedModel := range requested {
		if _, ok := existingByName[requestedModel]; ok {
			delete(existingByName, requestedModel)
			continue
		}
		if err := tx.Create(&model.ChannelModel{ChannelID: channelID, Name: requestedModel}).Error; err != nil {
			return fmt.Errorf("failed to create channel model: %w", err)
		}
	}
	deletedModelIDs := make([]int, 0, len(existingByName))
	for _, channelModel := range existingByName {
		deletedModelIDs = append(deletedModelIDs, channelModel.ID)
	}
	if len(deletedModelIDs) == 0 {
		return nil
	}
	if err := clearActiveItems(tx, grantsOf(tx, "channel_model_id", deletedModelIDs)); err != nil {
		return err
	}
	if err := tx.Delete(&model.ChannelModel{}, deletedModelIDs).Error; err != nil {
		return fmt.Errorf("failed to delete channel models: %w", err)
	}
	return nil
}

// syncChannelGrants 按提交的授权集合新增, 更新与删除渠道授权。
// 授权以 (模型, 凭据) 组合唯一, 该组合作为匹配依据; 提交方按名称引用, 名称在此解析为本渠道的主键。
// 凭据与模型已在本事务内先行同步, 故新增的两者在此都能查到, 一次提交即可完成建模型与授权。
func syncChannelGrants(tx *gorm.DB, channelID int, requested []model.ChannelGrantConfig) error {
	var channelModels []model.ChannelModel
	if err := tx.Where("channel_id = ?", channelID).Find(&channelModels).Error; err != nil {
		return fmt.Errorf("failed to load channel models: %w", err)
	}
	modelIDByName := make(map[string]int, len(channelModels))
	modelIDList := make([]int, 0, len(channelModels))
	for _, channelModel := range channelModels {
		modelIDByName[channelModel.Name] = channelModel.ID
		modelIDList = append(modelIDList, channelModel.ID)
	}
	var channelKeys []model.ChannelKey
	if err := tx.Where("channel_id = ?", channelID).Find(&channelKeys).Error; err != nil {
		return fmt.Errorf("failed to load channel keys: %w", err)
	}
	keyIDByName := make(map[string]int, len(channelKeys))
	for _, channelKey := range channelKeys {
		keyIDByName[channelKey.Name] = channelKey.ID
	}

	var existing []model.ChannelGrant
	if len(modelIDList) > 0 {
		if err := tx.Where("channel_model_id IN ?", modelIDList).Find(&existing).Error; err != nil {
			return fmt.Errorf("failed to load channel grants: %w", err)
		}
	}
	type grantKey struct {
		modelID int // 渠道模型主键。
		keyID   int // 渠道凭据主键。
	}
	existingByKey := make(map[grantKey]model.ChannelGrant, len(existing))
	for _, grant := range existing {
		existingByKey[grantKey{grant.ChannelModelID, grant.ChannelKeyID}] = grant
	}

	for _, requestedGrant := range requested {
		modelID, ok := modelIDByName[requestedGrant.ModelName]
		if !ok {
			return fmt.Errorf("channel model %q does not belong to channel %d", requestedGrant.ModelName, channelID)
		}
		keyID, ok := keyIDByName[requestedGrant.KeyName]
		if !ok {
			return fmt.Errorf("channel key %q does not belong to channel %d", requestedGrant.KeyName, channelID)
		}
		if requestedGrant.Protocols == 0 || requestedGrant.Protocols&^definedProtocols != 0 {
			return fmt.Errorf("channel grant protocols %d is empty or contains undefined bits", requestedGrant.Protocols)
		}
		key := grantKey{modelID, keyID}
		if current, ok := existingByKey[key]; ok {
			if current.Protocols != requestedGrant.Protocols {
				if err := tx.Model(&model.ChannelGrant{}).Where("id = ?", current.ID).
					Update("protocols", requestedGrant.Protocols).Error; err != nil {
					return fmt.Errorf("failed to update channel grant: %w", err)
				}
			}
			delete(existingByKey, key)
			continue
		}
		newGrant := model.ChannelGrant{
			ChannelModelID: modelID,
			ChannelKeyID:   keyID,
			Protocols:      requestedGrant.Protocols,
		}
		if err := tx.Create(&newGrant).Error; err != nil {
			return fmt.Errorf("failed to create channel grant: %w", err)
		}
	}

	deletedGrantIDs := make([]int, 0, len(existingByKey))
	for _, grant := range existingByKey {
		deletedGrantIDs = append(deletedGrantIDs, grant.ID)
	}
	if len(deletedGrantIDs) == 0 {
		return nil
	}
	if err := clearActiveItems(tx, deletedGrantIDs); err != nil {
		return err
	}
	if err := tx.Delete(&model.ChannelGrant{}, deletedGrantIDs).Error; err != nil {
		return fmt.Errorf("failed to delete channel grants: %w", err)
	}
	return nil
}

// normalizedPath 去掉协议路径两端空白, 留空时回退到默认路径, 并校验前导斜杠。
// 缺少前导斜杠会与地址拼成错误的上游地址, 在写入前拒绝。
func normalizedPath(value, fallback string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return fallback, nil
	}
	if !strings.HasPrefix(value, "/") {
		return value, fmt.Errorf("channel path %q must start with /", value)
	}
	return value, nil
}

// clearActiveItems 清理引用待删除授权的分组当前项。
// grants 既可以是授权主键切片, 也可以是筛选授权主键的子查询, 由调用方按删除的是授权, 模型还是凭据给出。
func clearActiveItems(tx *gorm.DB, grants any) error {
	itemIDs := tx.Model(&model.GroupItem{}).Select("id").Where("channel_grant_id IN (?)", grants)
	if err := tx.Model(&model.Group{}).
		Where("active_item_id IN (?)", itemIDs).
		Update("active_item_id", 0).Error; err != nil {
		return fmt.Errorf("failed to clear active items: %w", err)
	}
	return nil
}

// grantsOf 返回筛选指定列命中某组主键的授权主键子查询, 供 clearActiveItems 级联定位。
func grantsOf(tx *gorm.DB, column string, ids []int) *gorm.DB {
	return tx.Model(&model.ChannelGrant{}).Select("id").Where(column+" IN ?", ids)
}
