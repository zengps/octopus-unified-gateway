package model

import (
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// 渠道支持的上游线协议, 以位掩码存储, 一条渠道授权可同时支持多个协议。
type Protocol uint8

// 协议位从 1 << 1 开始, 1 << 0 保留待用; 位值会落库并与前端交互, 不可再变更。
const (
	ProtocolOpenAIChatCompletion Protocol = 1 << 1 // OpenAI Chat Completions 协议。
	ProtocolOpenAIResponse       Protocol = 1 << 2 // OpenAI Responses 协议。
	ProtocolAnthropicMessage     Protocol = 1 << 3 // Anthropic Messages 协议。
	// ProtocolOpenAIImage 是 OpenAI 图片生成与编辑协议, 覆盖 /v1/images/generations 与 /v1/images/edits。
	// 两个端点共用一个协议位: 它们收发同一族请求体与响应体, 上游要么都提供要么都不提供,
	// 分成两位只会让授权矩阵多一列而没有能分别取舍的场景。
	ProtocolOpenAIImage Protocol = 1 << 4
)

// 上游在标准协议之上的方言。
// 同一协议下不同服务商仍可能有请求体或响应体上的差异, 例如思考内容放 reasoning_content 还是 reasoning,
// 这类差异无法由地址与路径表达, 需按方言分支构造出站转换器。
// 地址与路径不属于方言范畴, 由前端按服务商预填到渠道字段上。
type Dialect string

const (
	DialectGeneric Dialect = "generic" // 标准协议, 不做任何厂商特化。
)

// 渠道对站方呈现的客户端身份, 默认不伪装。伪装固定出站协议与请求形状, 与入站客户端用什么协议无关。
const (
	PersonaNone       = "none"        // 不伪装, 行为与原版一致。
	PersonaClaudeCode = "claude-code" // 按 Claude Code 抓包形状发 Anthropic Messages。
	PersonaCodexCLI   = "codex-cli"   // 按 Codex CLI 抓包形状发 OpenAI Responses。
)

// 渠道的账号隔离档位。
const (
	IsolationStandard = "standard" // 标准: 只伪装, 出口沿用渠道或全局代理。
	IsolationStrict   = "strict"   // 严格: 每把 key 必须绑定有出口的账号; 连接与 TLS 会话按账号隔离, 出口不可用时不回落。
)

// Claude Code 伪装的网关档与凭据位置, Codex CLI 伪装的指令位置。
const (
	PersonaGateBasic = "basic" // 只换身份, 头序与正文规则。
	PersonaGateAny   = "any"   // Any Router 门禁: 工具改名, 无工具时补占位工具, 1M 上下文 beta, 上游强制流式。
	PersonaGateAG    = "ag"    // Agent Router 门禁: 工具改名, 去计费头 system 块并补 CLI 身份行, 上游强制流式。

	PersonaAuthXAPIKey = "x-api-key"
	PersonaAuthBearer  = "bearer"

	PersonaInstructionsTop  = "top"  // 系统提示放顶层 instructions。
	PersonaInstructionsFold = "fold" // 系统提示折进首条 developer 消息, 与原生 Codex 一致。
)

// 渠道的可编辑配置; 落库时平铺成 channels 的各列, 出入 JSON 时平铺成渠道读写接口的各字段。
// 单独成结构体是为了让库内实体, 读取副本与提交请求共用同一份定义: 这些字段在三处的形状本就一致,
// 各写一遍只会让加字段时漏改其中一处。
// 不带 binding 约束: 保存与探测都收这一份配置, 但两者的必填项不同 —— 探测发生在渠道尚未命名时,
// 故必填校验分别由 normalizeChannelConfig 与 fetchUpstreamModels 按各自的需要给出。
type ChannelConfig struct {
	Name                      string          `json:"name" gorm:"unique;not null"`                                                                            // 渠道名称。
	Dialect                   Dialect         `json:"dialect" gorm:"not null;default:generic"`                                                                // 上游方言, 决定出站转换器的厂商特化配置。
	Enabled                   bool            `json:"enabled" gorm:"default:true"`                                                                            // 渠道是否可用。
	BaseURL                   string          `json:"base_url"`                                                                                               // 上游地址, 各协议共用。
	OpenAIChatCompletionPath  string          `json:"openai_chat_completion_path" gorm:"column:openai_chat_completion_path;default:/v1/chat/completions"`     // OpenAI Chat Completions 请求路径; 留空由后端填默认路径。
	OpenAIResponsePath        string          `json:"openai_response_path" gorm:"column:openai_response_path;default:/v1/responses"`                          // OpenAI Responses 请求路径; 留空由后端填默认路径。
	AnthropicMessagePath      string          `json:"anthropic_message_path" gorm:"column:anthropic_message_path;default:/v1/messages"`                       // Anthropic Messages 请求路径; 留空由后端填默认路径。
	OpenAIImageGenerationPath string          `json:"openai_image_generation_path" gorm:"column:openai_image_generation_path;default:/v1/images/generations"` // OpenAI 图片生成请求路径; 留空由后端填默认路径。
	OpenAIImageEditPath       string          `json:"openai_image_edit_path" gorm:"column:openai_image_edit_path;default:/v1/images/edits"`                   // OpenAI 图片编辑请求路径; 留空由后端填默认路径。
	Proxy                     bool            `json:"proxy" gorm:"default:false"`                                                                             // 是否使用代理。
	ChannelProxy              string          `json:"channel_proxy"`                                                                                          // 渠道专用代理地址; 留空表示不用渠道专用代理。
	CustomHeader              []CustomHeader  `json:"custom_header" gorm:"serializer:json"`                                                                   // 追加到上游请求的 Header。
	ParamOverride             string          `json:"param_override"`                                                                                         // 请求参数覆盖配置; 留空表示不覆盖。
	MatchRegex                string          `json:"match_regex"`                                                                                            // 拉取模型列表时的过滤表达式; 留空表示不过滤。
	Persona                   string          `json:"persona" gorm:"not null;default:none"`                                                                   // 客户端伪装: none / claude-code / codex-cli。
	PersonaProfile            string          `json:"persona_profile"`                                                                                        // 伪装所用的抓包 profile ID; 留空取该族默认 profile。
	PersonaGate               string          `json:"persona_gate" gorm:"not null;default:basic"`                                                             // Claude Code 网关档; 其余伪装恒为 basic。
	PersonaAuth               string          `json:"persona_auth" gorm:"not null;default:x-api-key"`                                                         // Claude Code 凭据位置; 其余伪装恒为 x-api-key。
	PersonaInstructions       string          `json:"persona_instructions" gorm:"not null;default:top"`                                                       // Codex CLI 指令位置; 其余伪装恒为 top。
	Isolation                 string          `json:"isolation" gorm:"not null;default:standard"`                                                             // 账号隔离档位: standard / strict。
	BodyOperations            []BodyOperation `json:"body_operations" gorm:"serializer:json"`                                                                 // 请求体操作: 在参数覆盖之后, 自定义 Header 之前按序应用。
	OMPHistoryCompatibility   bool            `json:"omp_history_compatibility" gorm:"not null;default:false"`                                                // 仅 OMP API Key 请求按本渠道过滤不可移植的思考与压缩历史。
	QuotaRules                []QuotaRule     `json:"quota_rules" gorm:"serializer:json"`                                                                     // 额度规则: 上游报出额度耗尽时按此停用该凭据, 见 QuotaRule。
}

// 单个上游渠道的共享配置; 路径按协议分别配置, 凭据由 ChannelKey 提供。
type Channel struct {
	ID            int            `json:"id" gorm:"primaryKey"` // 渠道主键。
	ChannelConfig                // 可编辑配置, 平铺为 channels 的各列。
	Keys          []ChannelKey   `json:"-" gorm:"foreignKey:ChannelID;constraint:OnDelete:CASCADE"` // 渠道下的上游凭据; 不出 JSON, 读取走 ChannelDetail。
	Models        []ChannelModel `json:"-" gorm:"foreignKey:ChannelID;constraint:OnDelete:CASCADE"` // 渠道提供的模型; 不出 JSON, 读取走 ChannelDetail。
	StatsMetrics                 // 渠道自身的累计统计。
}

// 渠道凭据的可编辑配置; 名称在渠道内唯一, 整体替换时以它为匹配依据。
// 与 ChannelConfig 同理, 库内实体与读写接口共用这一份定义。
type ChannelKeyConfig struct {
	Name      string `json:"name" gorm:"not null;index:idx_channel_key,unique"` // 凭据名称, 界面展示与人工识别用。
	Key       string `json:"key" gorm:"not null"`                               // 上游访问凭据。
	Enabled   bool   `json:"enabled" gorm:"default:true"`                       // 是否可用, 禁用后不参与选路但保留统计。
	AccountID int    `json:"account_id" gorm:"not null;default:0;index"`        // 绑定的逻辑账号, 0 表示未绑定; 改名与轮换 key 都不改变绑定。
}

// 渠道下的一份上游凭据; 不同凭据通常对应不同的额度与计费。
// 自动停用记录只属于库内实体, 不属于可编辑配置: 提交侧从不携带它, 由转发链路写入, 由人工重新启用清除。
type ChannelKey struct {
	ID                 int        `json:"id" gorm:"primaryKey"`                                    // 凭据主键。
	ChannelID          int        `json:"channel_id" gorm:"not null;index:idx_channel_key,unique"` // 所属渠道 ID。
	ChannelKeyConfig              // 可编辑配置, 平铺为 channel_keys 的各列。
	AutoDisabledReason string     `json:"auto_disabled_reason,omitempty"` // 命中额度规则时写入的原因: 规则与上游原文摘录; 人工停用的凭据没有这条记录。
	AutoDisabledAt     *time.Time `json:"auto_disabled_at,omitempty"`     // 命中额度规则的时刻。
	StatsMetrics                  // 该凭据自身的累计统计。
}

// 渠道提供的单个上游模型。
type ChannelModel struct {
	ID           int    `json:"id" gorm:"primaryKey"`                                      // 渠道模型主键。
	ChannelID    int    `json:"channel_id" gorm:"not null;index:idx_channel_model,unique"` // 所属渠道 ID。
	Name         string `json:"name" gorm:"not null;index:idx_channel_model,unique"`       // 上游模型名称。
	StatsMetrics        // 该模型自身的累计统计。
}

// 渠道内的一条上游授权: 指定模型使用指定凭据时支持的协议集合, 也是转发的最小单位。
// 上游按凭据分组授权模型, 且同一凭据下不同模型可能位于不同协议的端点, 故协议归属于模型与凭据的组合。
type ChannelGrant struct {
	ID             int           `json:"id" gorm:"primaryKey"`                                                                               // 授权主键。
	ChannelModelID int           `json:"channel_model_id" gorm:"not null;index:idx_channel_grant,unique"`                                    // 渠道模型 ID。
	ChannelModel   *ChannelModel `json:"channel_model,omitempty" gorm:"foreignKey:ChannelModelID;references:ID;constraint:OnDelete:CASCADE"` // 授权引用的渠道模型。
	ChannelKeyID   int           `json:"channel_key_id" gorm:"not null;index:idx_channel_grant,unique"`                                      // 凭据 ID。
	ChannelKey     *ChannelKey   `json:"channel_key,omitempty" gorm:"foreignKey:ChannelKeyID;references:ID;constraint:OnDelete:CASCADE"`     // 授权引用的凭据。
	Protocols      Protocol      `json:"protocols" gorm:"not null"`                                                                          // 该组合支持的协议位掩码。
}

// 渠道读写副本: 编辑表单的完整形状, 读取与提交同构。
// 读写同构使前端无需为提交另建一套类型, 后端也无需按字段比对增量: 表单本就一次给出完整配置。
// 凭据与模型只给界面用得上的字段: 两者在渠道内按名称唯一, 提交时也按名称引用, 主键与统计都无从使用。
// 集合字段恒为数组, 读取侧承诺不为 null。
type ChannelDetail struct {
	ID            int                  `json:"id"` // 渠道主键; 创建时提交 0, 由数据库分配。
	ChannelConfig                      // 渠道自身的可编辑配置。
	Keys          []ChannelKeyConfig   `json:"keys"`   // 渠道下的上游凭据。
	Models        []string             `json:"models"` // 渠道提供的上游模型名称。
	Grants        []ChannelGrantConfig `json:"grants"` // 渠道下的授权。
}

// 渠道授权的可编辑形状, 两侧按名称引用。
// 名称在渠道内唯一, 本就是模型与凭据的匹配依据; 而新增的模型与凭据在同一事务内才分配主键,
// 提交方拿不到, 无法在一次请求里既建模型又给它授权。读写用同一种寻址, 界面无需在主键与名称之间翻译。
type ChannelGrantConfig struct {
	ModelName string   `json:"model_name"` // 渠道模型名称。
	KeyName   string   `json:"key_name"`   // 渠道凭据名称。
	Protocols Protocol `json:"protocols"`  // 该组合支持的协议位掩码。
}

// 渠道及其模型的累计统计, 自带展示所需的名称与启停状态。
// 这一份同时充当渠道列表项: 列表页要展示的名称, 启停与模型个数都在此, 模型个数即 Models 的长度,
// 故不再另给渠道概览接口 —— 列表页与首页榜单共用这一条响应, 整份配置在点开编辑时由 /channel/detail 单独取。
// 名称与渠道配置重复给出是有意的: 消费方由此无需再按主键回查渠道。
// 除累计统计外还带进程内的运行态: 在途调用数, 每把凭据的启停与自动停用记录, 以及最近一小时的健康格。
// 运行态只活在内存里, 网关重启后归零; 累计统计则落库。
type ChannelStats struct {
	ChannelID    int                  `json:"channel_id"`      // 渠道主键。
	ChannelName  string               `json:"channel_name"`    // 渠道名称。
	Enabled      bool                 `json:"enabled"`         // 渠道是否可用, 供列表页的开关与过滤使用。
	InFlight     int                  `json:"in_flight"`       // 该渠道当前在途的上游调用数。
	Models       []ChannelModelStats  `json:"models"`          // 该渠道各模型的独立统计, 恒为数组; 长度即渠道的模型个数。
	Keys         []ChannelStatsKey    `json:"keys"`            // 该渠道各凭据的运行态, 恒为数组; 不含凭据明文。
	Health       []ChannelHealthPoint `json:"health"`          // 最近一小时的健康格, 恒为 12 个五分钟桶, 最旧的在前。
	Exits        []ChannelExit        `json:"exits,omitempty"` // 渠道按当前配置实际走的出口, 已去凭据; 只有全时段列表填, 首页榜单不带。
	StatsMetrics                      // 渠道自身的累计统计。
}

// ChannelStatsKey 是一把凭据的运行态摘要: 列表页只看得见名称, 在途数与启停状态, 明文凭据不随统计下发。
// 自动停用由额度规则写入原因与时刻; 人工停用的凭据两者皆空, 界面据此区分这两种停用。
type ChannelStatsKey struct {
	Name               string     `json:"name"`                           // 凭据名称。
	InFlight           int        `json:"in_flight"`                      // 该凭据当前在途的上游调用数。
	Enabled            bool       `json:"enabled"`                        // 是否可用。
	AutoDisabledReason string     `json:"auto_disabled_reason,omitempty"` // 命中额度规则的原因; 人工停用时为空。
	AutoDisabledAt     *time.Time `json:"auto_disabled_at,omitempty"`     // 命中额度规则的时刻; 人工停用时为空。
}

// ChannelHealthPoint 是渠道在一个五分钟时间段内的请求结果, 形状对齐 AxonHub 的 ChannelProbePoint:
// 界面按 12 个五分钟桶(= 最近一小时)画出一条健康条, 桶里没有请求时是空格, 由时间戳对齐。
// 测活与转发同样计入: 两者都是真实、计费的上游请求, 健康度没有理由把它们分开算。
// 首字与吞吐按桶内样本平均; 失败请求只计入总数, 两者都不给它们留样本。
type ChannelHealthPoint struct {
	Timestamp          int64   `json:"timestamp"`             // 桶起点, Unix 毫秒。
	Total              int     `json:"total"`                 // 该时间段内有结论的上游调用数。
	Success            int     `json:"success"`               // 其中成功数。
	AvgFirstTokenMS    int64   `json:"avg_first_token_ms"`    // 成功请求的平均首字耗时; 没有计时样本时为 0。
	AvgTokensPerSecond float64 `json:"avg_tokens_per_second"` // 成功请求的平均吞吐(输出 Token/秒); 没有样本时为 0。
}

// 额度规则的动作: 命中后对本次使用的那把凭据做什么。
// 取值是枚举而非固定行为: 以后还能加停用整条渠道等动作, 无需再改落库结构。
const (
	QuotaActionDisableKey = "disable_key" // 停用命中规则的那把凭据, 记下原因与时刻, 由人工重新启用。
)

// QuotaRule 是一条按上游失败响应停用凭据的规则, 任意渠道都可配置, 不限于某个站方。
// 一条稍长的规则列表也只是一份配置片段, 故随渠道配置落在 channels.quota_rules 的 JSON 列里。
// 命中判定只看失败响应: 状态码为 0 表示不限状态码; body_contains 按不分大小写的子串比对响应正文。
// 额度恢复不会自动重开: 规则只负责停, 何时重开由人工决定 —— 额度耗尽往往要等到账期结算, 自动重开只会撞同一堵墙。
type QuotaRule struct {
	Status       int    `json:"status"`        // 命中的上游状态码; 0 表示任意状态码。
	BodyContains string `json:"body_contains"` // 响应正文需包含的子串, 不分大小写; 留空表示只看状态码。
	Action       string `json:"action"`        // 命中后的动作, 取上面的常量。
}

// Match 判断一次上游失败是否命中本规则: 状态码为 0 时放行任意状态码, 子串为空时放行任意正文。
// 正文只做不分大小写的子串查找, 不解析上游错误结构: 各家上游的错误体形状五花八门, 认字面反而最稳。
func (r QuotaRule) Match(status int, body string) bool {
	if r.Status != 0 && r.Status != status {
		return false
	}
	return r.BodyContains == "" || strings.Contains(strings.ToLower(body), strings.ToLower(r.BodyContains))
}

// QuotaRulePreset 是一组可以直接填进表单的额度规则。
// 预设放在后端而不是面板里: 这些字面量是站方的声明, 由转发侧判定, 与判定逻辑同一处维护才不会各改一半。
type QuotaRulePreset struct {
	ID    string      `json:"id"`    // 稳定标识, 界面按它取标题与翻译。
	Rules []QuotaRule `json:"rules"` // 预设规则, 顺序即判定顺序。
}

// QuotaRulePresets 返回内置的额度规则预设。
// Agent Router: 402 表示额度池耗尽, 403 表示单账号额度不足, 两者都应停用当次用的那把凭据。
// 上游在额度之外的临时故障会回 "Quota service is temporarily unavailable", 那只是抖动, 额度并没有动,
// 拿它停用凭据会把一次抖动变成一次人工操作, 故预设里没有任何一条规则会匹配这句话。
func QuotaRulePresets() []QuotaRulePreset {
	return []QuotaRulePreset{{
		ID: "agent-router",
		Rules: []QuotaRule{
			{Status: http.StatusPaymentRequired, BodyContains: "Budget pool quota has been exhausted", Action: QuotaActionDisableKey},
			{Status: http.StatusForbidden, BodyContains: "user quota is not enough", Action: QuotaActionDisableKey},
		},
	}}
}

// MatchQuotaRule 返回第一条命中的规则; 没有命中时返回零值与 false。
// 按序遍历而不挑"最具体"的一条: 规则是用户按序写的, 谁先写谁先定, 界面上的顺序就是它的语义。
func MatchQuotaRule(rules []QuotaRule, status int, body string) (QuotaRule, bool) {
	for _, rule := range rules {
		if rule.Match(status, body) {
			return rule, true
		}
	}
	return QuotaRule{}, false
}

// NormalizeQuotaRules 补齐并校验提交的额度规则: 动作留空即停用凭据, 正文去两端空白。
// 不认识的动作在写入前拒绝: 落库之后被转发链路静默忽略, 规则看着配了却不生效, 比直接报错更难查。
func NormalizeQuotaRules(rules []QuotaRule) ([]QuotaRule, error) {
	normalized := make([]QuotaRule, 0, len(rules))
	for _, rule := range rules {
		rule.BodyContains = strings.TrimSpace(rule.BodyContains)
		if rule.Status < 0 {
			return nil, fmt.Errorf("quota rule: status %d is not a valid upstream status", rule.Status)
		}
		switch rule.Action {
		case "":
			rule.Action = QuotaActionDisableKey
		case QuotaActionDisableKey:
		default:
			return nil, fmt.Errorf("quota rule: unsupported action %q", rule.Action)
		}
		// 两者皆空等于"任何失败都停用凭据", 那会把网络抖动、超时与误配置一起算成额度耗尽。
		if rule.Status == 0 && rule.BodyContains == "" {
			return nil, fmt.Errorf("quota rule: a rule needs a status or a body fragment")
		}
		normalized = append(normalized, rule)
	}
	return normalized, nil
}

// quotaReasonBodyLimit 是停用原因里保留的上游原文长度上限: 原因要能一眼看懂, 不该把整段 HTML 错误页存进库里。
const quotaReasonBodyLimit = 160

// Reason 生成自动停用的记录文字: 命中的规则加上游原文的简短摘录。
// 规则本身也写进去: 事后排查时用户配了好几条规则, 只看状态码认不出是哪一条把凭据停了。
func (r QuotaRule) Reason(body string) string {
	target := "any status"
	if r.Status != 0 {
		target = strconv.Itoa(r.Status)
		if text := http.StatusText(r.Status); text != "" {
			target += " " + text
		}
	}
	if r.BodyContains != "" {
		target += fmt.Sprintf(" containing %q", r.BodyContains)
	}
	excerpt := strings.Join(strings.Fields(body), " ")
	if runes := []rune(excerpt); len(runes) > quotaReasonBodyLimit {
		excerpt = string(runes[:quotaReasonBodyLimit]) + "…"
	}
	if excerpt == "" {
		return target
	}
	return target + ": " + excerpt
}

// 渠道出口来源: 直连, 渠道专用代理, 全局代理, 账号出口; unset 表示按当前配置没有可用出口, 转发会在本地失败。
const (
	ChannelExitDirect  = "direct"
	ChannelExitChannel = "channel"
	ChannelExitGlobal  = "global"
	ChannelExitAccount = "account"
	ChannelExitUnset   = "unset"
)

// ChannelExit 是渠道一条出口的去凭据摘要: 只给 scheme://host:port, 不含代理用户名与密码。
type ChannelExit struct {
	Source   string `json:"source"`             // 出口来源, 取上面的常量。
	Endpoint string `json:"endpoint,omitempty"` // 代理端点; 直连与未配置时为空。
	Account  string `json:"account,omitempty"`  // 防关联隔离渠道按账号出口时的账号名。
}

// 单个渠道模型的累计统计。
type ChannelModelStats struct {
	ModelID      int    `json:"model_id"`   // 渠道模型主键。
	ModelName    string `json:"model_name"` // 上游模型名称。
	StatsMetrics        // 该模型自身的累计统计。
}

// 供分组页选取的一条候选授权, 字段与分组成员的展示字段一一对应。
// 分组页只需按渠道分组列出可选授权并判断可用性, 由此无需再拉整份渠道列表:
// 那里带着统计, 路径, 代理与凭据明文, 与选取成员无关。
type ChannelGrantCandidate struct {
	ID          int      `json:"id"`           // 授权主键, 分组成员按它引用。
	ChannelID   int      `json:"channel_id"`   // 授权所属渠道 ID。
	ChannelName string   `json:"channel_name"` // 授权所属渠道名称。
	ModelName   string   `json:"model_name"`   // 授权引用的上游模型名称。
	KeyName     string   `json:"key_name"`     // 授权引用的凭据名称。
	Protocols   Protocol `json:"protocols"`    // 授权支持的协议位掩码。
	Available   bool     `json:"available"`    // 渠道与凭据均启用且模型, 凭据均存在时为真。
}

// 自定义 Header 的操作: set 写入(缺省), delete 删除客户端带来的同名 Header。
const (
	CustomHeaderOpSet    = "set"
	CustomHeaderOpDelete = "delete"
)

// 上游请求上的单个 Header 操作, 语义与 AxonHub 的 headerOverrideOperations 一致。
type CustomHeader struct {
	Op          string `json:"op,omitempty"` // set (缺省) 或 delete。
	HeaderKey   string `json:"header_key"`   // Header 名称。
	HeaderValue string `json:"header_value"` // Header 值; delete 不用。
}

// customHeaderSensitive 是认证类 Header: 已由转换器或调用方写入时, 自定义操作既不覆盖也不删除。
var customHeaderSensitive = map[string]bool{
	"Authorization": true, "Api-Key": true, "X-Api-Key": true, "X-Api-Secret": true, "X-Api-Token": true,
	"X-Goog-Api-Key": true, "X-Google-Api-Key": true, "Cookie": true, "Set-Cookie": true,
	"Proxy-Authorization": true, "Www-Authenticate": true,
}

// clientHeaderPlaceholder 匹配 Header 值中引用的客户端请求头, 形如 {client_header:xxx}。
var clientHeaderPlaceholder = regexp.MustCompile(`\{client_header:[^}]+\}`)

// ApplyCustomHeaders 按序把渠道的 Header 操作应用到上游请求头。
// client 提供 {client_header:xxx} 的取值, 为 nil 时从 target 自身读取(透传时它已带着客户端的头)。
func ApplyCustomHeaders(headers []CustomHeader, target, client http.Header) {
	if client == nil {
		// Snapshot only when substitution needs original values; plain set/delete
		// operations need no allocation beyond their actual header changes.
		for _, header := range headers {
			if strings.Contains(header.HeaderValue, "{client_header:") {
				client = target.Clone()
				break
			}
		}
	}
	for _, header := range headers {
		key := http.CanonicalHeaderKey(strings.TrimSpace(header.HeaderKey))
		if key == "" || (customHeaderSensitive[key] && target.Get(key) != "") {
			continue
		}
		if header.Op == CustomHeaderOpDelete {
			target.Del(key)
			if key == "User-Agent" {
				// Go's HTTP transport supplies its default UA when the key is absent.
				// An explicit empty entry suppresses that automatic header.
				target[key] = nil
			}
			continue
		}
		if header.HeaderValue == "" {
			continue
		}
		target.Set(key, clientHeaderPlaceholder.ReplaceAllStringFunc(header.HeaderValue, func(placeholder string) string {
			return client.Get(placeholder[len("{client_header:") : len(placeholder)-1])
		}))
	}
}

// 渠道请求体上的单个操作, 语义与 AxonHub 的 bodyOverrideOperations 一致。
// Value 以字符串保存: 以 { [ 数字 - 开头或恰为 true / false / null 且能解析为 JSON 时按 JSON 值写入, 否则按原字符串写入。
type BodyOperation struct {
	Op    string `json:"op"`              // set / delete / array_prepend。
	Path  string `json:"path"`            // gjson / sjson 路径。
	Value string `json:"value,omitempty"` // delete 不用。
}

// 按凭据拉取上游模型列表的请求; 渠道尚未保存时也可试拉, 故随请求携带拉取所需的渠道配置。
// 直接收整份渠道配置而不另立探测专用形状: 探测发生在编辑表单内, 提交方手上本就是完整配置,
// 且探测用的地址, 路径, 代理与过滤表达式必须与保存后生效的完全一致, 收同一份即可; 探测用不上的字段忽略即可。
// 不指定协议: 一次探测同时试 OpenAI 与 Anthropic 两侧, 协议支持情况由各侧的响应决定。
type ChannelFetchModelRequest struct {
	Channel   ChannelConfig `json:"channel"`                // 用于拉取的渠道配置, 提供地址, 路径, 代理与 Header。
	Key       string        `json:"key" binding:"required"` // 拉取使用的上游凭据。
	AccountID int           `json:"account_id"`             // 严格渠道必填: 拉取经该账号的出口发出, 与转发同一出口。
}

// 探测到的单个上游模型及其支持的协议集合。
type ChannelFetchModel struct {
	Name      string   `json:"name"`      // 上游模型名称。
	Protocols Protocol `json:"protocols"` // 由探测结果得出的协议位掩码。
}
