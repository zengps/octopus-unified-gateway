import { queryOptions, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiRequest } from './client';
import { channelStatsQueryOptions, groupListQueryOptions, modelListQueryOptions } from './queries';
import { formatStatsMetrics, type StatsMetrics, type StatsMetricsFormatted } from './stats';

// Protocol 是渠道支持的上游线协议位掩码，位值与后端 model.Protocol 一致，不可变更。
// 一条授权可同时支持多个协议，按位或组合；1 << 0 由后端保留待用。
export const Protocol = {
    OpenAIChatCompletion: 1 << 1,
    OpenAIResponse: 1 << 2,
    AnthropicMessage: 1 << 3,
    // OpenAIImage 覆盖 /v1/images/generations 与 /v1/images/edits 两个端点。
    // 两者共用一位: 它们收发同一族请求体与响应体, 上游要么都提供要么都不提供。
    OpenAIImage: 1 << 4,
} as const;

// Dialect 是上游在标准协议之上的方言，决定出站转换器的厂商特化配置。
// 地址与路径不属于方言范畴，由前端按服务商预填到渠道字段上。
export type Dialect = 'generic';

// op 缺省为 set; delete 删除客户端带来的同名 Header, 不用 header_value。
type CustomHeader = {
    op?: 'set' | 'delete';
    header_key: string;
    header_value: string;
};

// ChannelKey 是渠道下的一份上游凭据；名称在渠道内唯一，读写都按它引用。
// account_id 是绑定的逻辑账号，0 表示未绑定；改名与轮换 key 都不改变绑定。
export type ChannelKey = {
    name: string;
    key: string;
    enabled: boolean;
    account_id: number;
};

// Persona 是渠道对站方呈现的客户端身份；none 时行为与原版一致。
// claude-code 固定按 Anthropic Messages 发出，codex-cli 固定按 OpenAI Responses 发出。
export type Persona = 'none' | 'claude-code' | 'codex-cli';
// PersonaGate 是 Claude Code 伪装的网关档：basic 只换身份与形状，any / ag 叠加对应站点的门禁规则。
export type PersonaGate = 'basic' | 'any' | 'ag';
// PersonaAuth 是 Claude Code 伪装放凭据的位置。
export type PersonaAuth = 'x-api-key' | 'bearer';
// PersonaInstructions 是 Codex CLI 伪装放系统提示的位置：顶层 instructions，或折进首条 developer 消息。
export type PersonaInstructions = 'top' | 'fold';
// Isolation 是账号隔离档：strict 要求每把 key 绑定有出口的账号，连接与 TLS 会话按账号隔离，出口不可用时不回落。
export type Isolation = 'standard' | 'strict';

// BodyOperation 是渠道请求体上的一个操作，按数组顺序在参数覆盖之后应用，语义与 AxonHub 的 body override 一致。
// value 以字符串保存：形如 JSON 值（对象、数组、数字、true/false/null）时按 JSON 写入，否则按字符串写入。
export type BodyOperationOp = 'set' | 'delete' | 'array_prepend';
export type BodyOperation = {
    op: BodyOperationOp;
    path: string;
    value?: string; // delete 不带。
};

// ChannelGrant 是渠道内的一条上游授权：指定模型使用指定凭据时支持的协议集合，也是转发的最小单位。
// 两侧按名称引用，读写同构：名称在渠道内唯一，新增的模型与凭据在后端同一事务内才分配主键，
// 故提交侧只能按名称引用，读侧也随之给名称，页面无需在主键与名称之间翻译。
// 授权本身没有启用状态: 不再授权即删掉该组合, 临时收回则停用凭据或摘掉协议位。
export type ChannelGrant = {
    model_name: string;
    key_name: string;
    protocols: number; // Protocol 位掩码。
};

// ChannelGrantCandidate 是分组页可选取的一条授权，字段与 GroupItem 的展示字段一一对应。
// 分组页由此不必拉整份渠道列表：那里带着统计、路径、代理与凭据明文，与选取成员无关。
// available 与分组成员同一口径，均由后端定稿，前后端不会各判一套。
export type ChannelGrantCandidate = {
    id: number; // 授权主键，分组成员按它引用。
    channel_id: number;
    channel_name: string;
    model_name: string;
    key_name: string;
    protocols: number; // Protocol 位掩码。
    available: boolean;
};

/**
 * 渠道完整配置（与后端 model.ChannelDetail 对齐）
 * 读写同构：编辑表单读到什么形状就提交什么形状，故创建与更新共用此类型，无需另建提交类型。
 * 提交即全量，未列出的凭据与模型会被删除并级联删除其授权；创建时 id 取 0，由后端分配。
 * keys、models、grants 和 custom_header 恒为数组，后端读取侧承诺不为 null。
 */
export type ChannelDetail = {
    id: number;
    name: string;
    dialect: Dialect;
    enabled: boolean;
    base_url: string; // 上游地址，各协议共用。
    openai_chat_completion_path: string;
    openai_response_path: string;
    anthropic_message_path: string;
    openai_image_generation_path: string;
    openai_image_edit_path: string;
    keys: ChannelKey[];
    models: string[]; // 上游模型名称；模型除名称外没有界面用得上的字段。
    grants: ChannelGrant[];
    proxy: boolean;
    custom_header: CustomHeader[];
    param_override: string;
    channel_proxy: string;
    match_regex: string;
    omp_history_compatibility: boolean;
    persona: Persona;
    persona_profile: string; // profile 目录里的 ID；空串表示请求时取该族默认 profile。
    persona_gate: PersonaGate; // 仅 claude-code 有意义，其余伪装保存时归一为 basic。
    persona_auth: PersonaAuth; // 仅 claude-code 有意义，其余伪装保存时归一为 x-api-key。
    persona_instructions: PersonaInstructions; // 仅 codex-cli 有意义，其余伪装保存时归一为 top。
    isolation: Isolation;
    body_operations: BodyOperation[];
    quota_rules: QuotaRule[];
};

// QuotaRuleAction 是命中额度规则后的处置动作；后端是枚举，以后会加停用整条渠道之类的动作。
export type QuotaRuleAction = 'disable_key';

// QuotaRule 是一条按上游失败响应停用凭据的规则，任意渠道都可配置。
// status 为 0 表示不限状态码；body_contains 按不分大小写的子串比对响应正文。
export type QuotaRule = {
    status: number;
    body_contains: string;
    action: QuotaRuleAction;
};

// QuotaRulePreset 是后端内置的一组规则，表单按它一键填入；字面量与判定逻辑同在后端，面板不另存一份。
export type QuotaRulePreset = {
    id: string;
    rules: QuotaRule[];
};

// ChannelModelStats 是单个渠道模型的累计统计，自带名称。
export type ChannelModelStats = StatsMetrics & {
    model_id: number;
    model_name: string;
};

// ChannelStats 是单个渠道及其模型的累计统计，自带名称与启停状态。
// 这一份同时充当渠道列表项：列表页要展示的名称、启停与模型个数（即 models.length）都在此，
// 故没有单独的渠道概览接口，整份配置在点开编辑时由 useChannelDetail 单独取。
// ChannelExit 是渠道一条出口的去凭据摘要; 后端只给 scheme://host:port。
export type ChannelExit = {
    source: 'direct' | 'channel' | 'global' | 'account' | 'unset';
    endpoint?: string;
    account?: string;
}

export type ChannelStats = StatsMetrics & {
    channel_id: number;
    channel_name: string;
    enabled: boolean;
    in_flight: number; // 当前在途的上游调用数；进程内计数，网关重启后归零。
    models: ChannelModelStats[];
    keys: ChannelStatsKeyRuntime[]; // 每把凭据的运行态，不含凭据明文。
    health: ChannelHealthPoint[]; // 最近一小时的健康格，恒为 12 个五分钟桶，最旧的在前。
    exits?: ChannelExit[]; // 只有全时段列表带; 首页榜单没有。
};

// ChannelStatsKeyRuntime 是一把凭据的运行态：在途数、启停与自动停用记录。
// auto_disabled_* 只有被额度规则停用才有值；人工停用的凭据两者皆空，界面据此区分两种停用。
export type ChannelStatsKeyRuntime = {
    name: string;
    in_flight: number;
    enabled: boolean;
    auto_disabled_reason?: string;
    auto_disabled_at?: string;
};

// ChannelHealthPoint 是渠道在一个五分钟时间段内的请求结果；total 为 0 的桶画成空格。
// 形状对齐 AxonHub 的 ChannelProbePoint，界面按同一套文案与阈值作提示。
export type ChannelHealthPoint = {
    timestamp: number; // 桶起点，Unix 毫秒。
    total: number;
    success: number;
    avg_first_token_ms: number; // 成功请求的平均首字耗时；没有样本时为 0。
    avg_tokens_per_second: number; // 成功请求的平均吞吐（输出 token/秒）；没有样本时为 0。
};

// ChannelModelStatsFormatted 是单个渠道模型的展示用统计。
export type ChannelModelStatsFormatted = {
    model_id: number;
    model_name: string;
    formatted: StatsMetricsFormatted;
};

// ChannelStatsFormatted 是单个渠道及其模型的展示用统计，同时充当渠道列表项。
// 名称与启停随统计一并给出，列表页由此只消费这一条查询：模型个数即 models.length，
// 整份配置在点开编辑时由 useChannelDetail 单独取。
export type ChannelStatsFormatted = {
    channel_id: number;
    channel_name: string;
    enabled: boolean;
    in_flight: number;
    models: ChannelModelStatsFormatted[];
    keys: ChannelStatsKeyRuntime[];
    health: ChannelHealthPoint[];
    exits: ChannelExit[];
    formatted: StatsMetricsFormatted;
};

// FetchModelRequest 按指定凭据试拉上游模型列表。
// 渠道尚未保存时也可试拉，故随请求携带整份渠道配置：探测用的地址、协议路径、代理、Header 与过滤表达式
// 必须和保存后生效的完全一致，直接给编辑态即可，探测用不上的字段后端忽略。
// 名称可为空：探测常发生在渠道尚未命名时，后端只要求地址非空。
// 不带协议：后端一次同时探 OpenAI 与 Anthropic 两侧，协议支持由各侧响应决定。
// account_id 是该凭据绑定的账号：严格渠道必填，拉取经该账号的出口发出；其余渠道可为 0。
type FetchModelRequest = {
    channel: Omit<ChannelDetail, 'id' | 'keys' | 'models' | 'grants'>;
    key: string;
    account_id: number;
};

// FetchModel 是探测到的单个上游模型及其支持的协议集合。
// OpenAI 侧记为 Responses 而非 Chat：Chat Completions 已被官方标记弃用，需要 Chat 的渠道由用户手动勾选。
export type FetchModel = {
    name: string;
    protocols: number; // Protocol 位掩码。
};

export type ChannelModelGroupAssignment = {
    model_name: string;
    group_id: number;
    grants?: { model_name: string; key_name: string; protocols: number }[];
};

export type GroupAssignChannelModelResult = {
    model_name: string;
    group_id: number;
    group_name?: string;
    grant_count: number;
    skipped: boolean;
    reason?: string;
};

export type ChannelModelProbeResult = {
    model_name: string;
    key_name: string;
    ok: boolean;
    latency_ms: number;
    message?: string;
};

export function useAssignChannelModels() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: ({ channelId, keyName = '', assignments }: { channelId: number; keyName?: string; assignments: ChannelModelGroupAssignment[] }) =>
            apiRequest<GroupAssignChannelModelResult[]>('/api/v1/channel/assign-models', {
                method: 'POST',
                body: { channel_id: channelId, key_name: keyName, assignments },
            }),
        onSuccess: () => {
            queryClient.invalidateQueries({ queryKey: groupListQueryOptions.queryKey });
        },
    });
}

export function useProbeChannelModels() {
    return useMutation({
        mutationFn: ({ channelId, modelNames, keyName, streaming = false }: {
            channelId: number;
            modelNames: string[];
            keyName?: string;
            streaming?: boolean;
        }) => apiRequest<ChannelModelProbeResult[]>('/api/v1/channel/probe-models', {
            method: 'POST',
            body: { channel_id: channelId, model_names: modelNames, key_name: keyName ?? '', streaming },
        }),
    });
}


// channelGrantListQueryOptions 供分组页查询可选授权。
// 与渠道列表分开: 选取成员只需名称与可用性, 拉整份渠道会连带路径, 代理与凭据明文。
export const channelGrantListQueryOptions = queryOptions({
    queryKey: ['channels', 'grants'],
    queryFn: () => apiRequest<ChannelGrantCandidate[]>('/api/v1/channel/grants'),
});

// useChannelGrantList 获取分组页可选的全部渠道授权。
export function useChannelGrantList(enabled = true) {
    return useQuery({ ...channelGrantListQueryOptions, enabled, refetchOnMount: 'always' });
}

// channelStatsFormattedQueryOptions 统一渠道统计查询, 格式化和刷新策略。
// 与配置分开刷新: 统计每次转发都在变, 配置只在人工改动后由 mutation 失效。
// 列表与统计弹窗共用这一份轮询: 每秒刷新一次, 完成请求立即写入内存统计, 不等落库或下一格结束。
const channelStatsFormattedQueryOptions = queryOptions({
    ...channelStatsQueryOptions,
    select: (data) => data.map(formatChannelStats),
    refetchInterval: 1000,
    refetchOnMount: 'always',
});

// useChannelStats 获取全部渠道及其模型的展示用统计, 也是渠道列表页的数据来源。
export function useChannelStats(enabled = true) {
    return useQuery({ ...channelStatsFormattedQueryOptions, enabled });
}

// formatChannelStats 把一份渠道统计转成展示形状; 全时段与按周期两条查询共用。
// 运行态(在途、凭据、健康格)原样带过: 它们已是展示所需的形状, 再格式化一层只会多一份要同步的定义。
function formatChannelStats(item: ChannelStats): ChannelStatsFormatted {
    return {
        channel_id: item.channel_id,
        channel_name: item.channel_name,
        enabled: item.enabled,
        in_flight: item.in_flight ?? 0,
        exits: item.exits ?? [],
        keys: item.keys ?? [],
        health: item.health ?? [],
        models: item.models.map((channelModel) => ({
            model_id: channelModel.model_id,
            model_name: channelModel.model_name,
            formatted: formatStatsMetrics(channelModel),
        })),
        formatted: formatStatsMetrics(item),
    };
}

// useChannelStatsByPeriod 获取指定天数窗口内的渠道与模型统计, days 为 0 表示全时段累计。
// 与 useChannelStats 分开缓存: 首页榜单按周期切换, 而渠道列表页只看全时段, 两者的刷新与取值互不相干。
// 窗口内没有请求的渠道仍会返回, 统计各项为零, 由此榜单的条目集合不随周期跳动。
export function useChannelStatsByPeriod(days: number, enabled = true) {
    return useQuery({
        queryKey: ['channels', 'stats', 'period', days],
        queryFn: () => apiRequest<ChannelStats[]>(`/api/v1/channel/stats?days=${days}`),
        select: (data) => data.map(formatChannelStats),
        enabled,
        refetchInterval: 30000,
        refetchOnMount: 'always',
    });
}

/**
 * channelDetailQueryOptions 是单个渠道完整配置的查询定义。
 * 抽成函数是为了让"一次取多个渠道"也能复用同一个缓存键：模型监控要按已选渠道批量取模型列表，
 * 键写在两处，早晚会一边改了另一边读不到缓存。
 */
export function channelDetailQueryOptions(id: number) {
    return queryOptions({
        queryKey: ['channels', 'detail', id],
        queryFn: () => apiRequest<ChannelDetail>(`/api/v1/channel/detail/${id}`),
        refetchOnMount: 'always' as const,
    });
}

/**
 * 获取单个渠道完整配置 Hook, 供编辑表单打开时读取; id 为空时不发请求。
 * 不随统计一并取回: 整份配置带着路径、代理与凭据明文, 只有正在编辑的那一个渠道用得上。
 *
 * @example
 * const { data: detail } = useChannelDetail(channelId);
 */
export function useChannelDetail(id?: number) {
    return useQuery({
        ...channelDetailQueryOptions(id ?? 0),
        enabled: id !== undefined,
    });
}

/**
 * 创建渠道 Hook；提交整份配置，id 取 0 由后端分配。
 * 授权与凭据、模型在同一请求提交：授权按名称引用两侧，后端在同一事务内解析为主键。
 *
 * @example
 * const createChannel = useCreateChannel();
 *
 * createChannel.mutate({
 *   id: 0,
 *   name: 'OpenAI',
 *   base_url: 'https://api.openai.com',
 *   keys: [{ name: 'default', key: 'sk-xxx', enabled: true }],
 *   models: ['gpt-4o'],
 *   grants: [{ model_name: 'gpt-4o', key_name: 'default', protocols: Protocol.OpenAIResponse }],
 *   // ...其余配置字段
 * });
 */
export function useCreateChannel() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: (data: ChannelDetail) =>
            apiRequest<ChannelDetail>('/api/v1/channel/create', { method: 'POST', body: data }),
        onSuccess: () => {
            queryClient.invalidateQueries({ queryKey: ['channels'] });
            queryClient.invalidateQueries({ queryKey: modelListQueryOptions.queryKey });
        },
    });
}

/**
 * 更新渠道 Hook；提交整份配置，整体替换。
 * keys、models 和 grants 提交即覆盖：未列出的凭据和模型会被删除并级联删除其授权。
 * grants 的 protocols 不能为 0 或含未定义位，名称也必须属于同一渠道，否则后端整单拒绝。
 *
 * @example
 * const updateChannel = useUpdateChannel();
 *
 * updateChannel.mutate({ ...detail, enabled: false });
 */
export function useUpdateChannel() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: (data: ChannelDetail) =>
            apiRequest<ChannelDetail>('/api/v1/channel/update', { method: 'POST', body: data }),
        onSuccess: () => {
            queryClient.invalidateQueries({ queryKey: ['channels'] });
            queryClient.invalidateQueries({ queryKey: modelListQueryOptions.queryKey });
            queryClient.invalidateQueries({ queryKey: groupListQueryOptions.queryKey });
        },
    });
}

/**
 * 删除渠道 Hook
 * 
 * @example
 * const deleteChannel = useDeleteChannel();
 * 
 * deleteChannel.mutate(1); // 删除 ID 为 1 的渠道
 */
export function useDeleteChannel() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: (id: number) =>
            apiRequest<null>(`/api/v1/channel/delete/${id}`, { method: 'DELETE' }),
        onSuccess: () => {
            queryClient.invalidateQueries({ queryKey: ['channels'] });
            queryClient.invalidateQueries({ queryKey: modelListQueryOptions.queryKey });
            queryClient.invalidateQueries({ queryKey: groupListQueryOptions.queryKey });
        },
    });
}

/**
 * 启用/禁用渠道 Hook
 * 
 * @example
 * const enableChannel = useEnableChannel();
 * 
 * enableChannel.mutate({ id: 1, enabled: true }); // 启用 ID 为 1 的渠道
 * enableChannel.mutate({ id: 1, enabled: false }); // 禁用 ID 为 1 的渠道
 */
export function useEnableChannel() {
    const queryClient = useQueryClient();

    return useMutation({
        mutationFn: (data: { id: number; enabled: boolean }) =>
            apiRequest<null>('/api/v1/channel/enable', { method: 'POST', body: data }),
        onSuccess: () => {
            queryClient.invalidateQueries({ queryKey: ['channels'] });
            // 渠道启停会改变其授权在分组内的可用性，成员列表要跟着刷新。
            queryClient.invalidateQueries({ queryKey: groupListQueryOptions.queryKey });
        },
    });
}

/**
 * 获取渠道模型列表 Hook
 *
 * @example
 * const fetchModel = useFetchModel();
 *
 * fetchModel.mutate({
 *   channel: { base_url: 'https://api.openai.com', openai_response_path: '/v1/responses', ... },
 *   key: 'sk-xxx',
 * });
 *
 * // 在 onSuccess 中获取模型列表
 * fetchModel.data // [{ name: 'gpt-4o', protocols: 4 }, ...]
 */
export function useFetchModel() {
    return useMutation({
        mutationFn: (data: FetchModelRequest) =>
            apiRequest<FetchModel[]>('/api/v1/channel/fetch-model', { method: 'POST', body: data }),
    });
}

// quotaRulePresetQueryOptions 查询后端内置的额度规则预设。
// 预设与判定逻辑同在后端, 面板只负责把它们填进表单: 字面量只有一份, 改一处不会漏另一处。
export const quotaRulePresetQueryOptions = queryOptions({
    queryKey: ['channels', 'quota-presets'],
    queryFn: () => apiRequest<QuotaRulePreset[]>('/api/v1/channel/quota-presets'),
    staleTime: Infinity,
});

// useQuotaRulePresets 获取额度规则预设, 供渠道表单的「一键填入」按钮使用。
export function useQuotaRulePresets() {
    return useQuery(quotaRulePresetQueryOptions);
}
