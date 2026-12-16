import type { BodyOperation, ChannelDetail, QuotaRule } from '@/api/channel';

// 本模块只依赖类型: 页面与 node 测试共用这些纯函数, 测试在 vm 里直接执行转译结果, 不提供任何运行时依赖。

// ChannelFormKey 是表单里的一份凭据; account_id 为 0 表示未绑定账号。
export type ChannelFormKey = { name: string; key: string; enabled: boolean; account_id: number };

// ChannelFormState 是渠道表单的全部可编辑内容。
// 全按名称组织而不存主键: 后端凭据与模型都按名称匹配增删改, 而新建渠道和新加模型时主键尚不存在。
// 伪装相关的档位在表单里各自保留: 来回切换伪装时不丢已选的档位, 只在提交时把与所选伪装无关的字段归一为默认值。
export type ChannelFormState = {
    name: string;
    dialect: ChannelDetail['dialect'];
    base_url: string;
    enabled: boolean;
    proxy: boolean;
    openai_chat_completion_path: string;
    openai_response_path: string;
    anthropic_message_path: string;
    openai_image_generation_path: string;
    openai_image_edit_path: string;
    keys: ChannelFormKey[];
    models: string[];
    grants: Map<string, number>; // 键为 grantKey(模型名, 凭据名), 值为 Protocol 位掩码。
    custom_header: ChannelDetail['custom_header'];
    channel_proxy: string;
    param_override: string;
    match_regex: string;
    omp_history_compatibility: boolean;
    persona: ChannelDetail['persona'];
    persona_profile: string;
    persona_gate: ChannelDetail['persona_gate'];
    persona_auth: ChannelDetail['persona_auth'];
    persona_instructions: ChannelDetail['persona_instructions'];
    isolation: ChannelDetail['isolation'];
    body_operations: BodyOperation[];
    quota_rules: QuotaRule[]; // 额度规则: 上游报出额度耗尽时停用该凭据; 顺序即判定顺序。
};

// grantKey 生成授权在状态里的键; 分隔符取 \0, 模型名与凭据名都不会含它。
export function grantKey(modelName: string, keyName: string) {
    return `${modelName}\0${keyName}`;
}

// probeTargetKeys 给出一次「刷新模型」应当探测的凭据名。
// keyName 非空表示模型页选定了单个凭据, 只探它; 为空表示「全部凭据」模式,
// 此时必须逐个凭据都探一遍: 只探第一个的话, 新拉到的模型只会挂在第一个凭据上,
// 后续「分组」就只会带进一个 key —— 多凭据渠道下表现为"同一个模型只分了一个凭据进组"。
// 没填 Key 的凭据跳过, 避免发空请求。
export function probeTargetKeys(keys: { name: string; key: string }[], keyName: string) {
    if (keyName) return [keyName];
    return keys.filter((k) => k.key.trim() !== '').map((k) => k.name);
}

// addModelGrantKeys 给出「新增模型」应当补授权的凭据名。
// 与探测同一口径: 全部凭据模式下要覆盖全部凭据, 单选模式下只给选中的那个。
export function addModelGrantKeys(keyNames: string[], isAllKeys: boolean, selectedKey: string) {
    return isAllKeys ? keyNames : [selectedKey];
}

export const emptyFormState: ChannelFormState = {
    name: '',
    dialect: 'generic',
    base_url: '',
    enabled: true,
    proxy: false,
    openai_chat_completion_path: '/v1/chat/completions',
    openai_response_path: '/v1/responses',
    anthropic_message_path: '/v1/messages',
    openai_image_generation_path: '/v1/images/generations',
    openai_image_edit_path: '/v1/images/edits',
    keys: [],
    models: [],
    grants: new Map(),
    custom_header: [],
    channel_proxy: '',
    param_override: '',
    match_regex: '',
    omp_history_compatibility: false,
    persona: 'none',
    persona_profile: '',
    persona_gate: 'basic',
    persona_auth: 'x-api-key',
    persona_instructions: 'top',
    isolation: 'standard',
    body_operations: [],
    quota_rules: [],
};

// fromChannel 把渠道完整配置还原为表单状态; 授权读写都按名称, 直接建索引即可。
// 新增字段缺失或为空串时取默认值: 字段上线前保存的渠道一律按「不伪装 + 标准」打开, 不按名称或域名猜测。
export function fromChannel(channel: ChannelDetail): ChannelFormState {
    return {
        name: channel.name,
        dialect: channel.dialect,
        base_url: channel.base_url,
        enabled: channel.enabled,
        proxy: channel.proxy,
        openai_chat_completion_path: channel.openai_chat_completion_path,
        openai_response_path: channel.openai_response_path,
        anthropic_message_path: channel.anthropic_message_path,
        openai_image_generation_path: channel.openai_image_generation_path,
        openai_image_edit_path: channel.openai_image_edit_path,
        keys: channel.keys.map(({ name, key, enabled, account_id }) => ({ name, key, enabled, account_id: account_id || 0 })),
        models: [...channel.models],
        grants: new Map(channel.grants.map((g) => [grantKey(g.model_name, g.key_name), g.protocols])),
        custom_header: channel.custom_header,
        channel_proxy: channel.channel_proxy,
        param_override: channel.param_override,
        match_regex: channel.match_regex,
        omp_history_compatibility: channel.omp_history_compatibility ?? false,
        persona: channel.persona || 'none',
        persona_profile: channel.persona_profile || '',
        persona_gate: channel.persona_gate || 'basic',
        persona_auth: channel.persona_auth || 'x-api-key',
        persona_instructions: channel.persona_instructions || 'top',
        isolation: channel.isolation || 'standard',
        quota_rules: (channel.quota_rules ?? []).map(({ status, body_contains, action }) => ({ status, body_contains, action })),
        body_operations: (channel.body_operations ?? []).map(({ op, path, value }) => ({ op, path, value: value ?? '' })),
    };
}

// submittedBodyOperations 给出实际提交的请求体操作, 顺序即应用顺序。
// 路径与值都没填的行是刚加的空行, 不提交; delete 不带 value。路径去空白, 值原样保留: 值里的空白可能就是要写入的内容。
export function submittedBodyOperations(operations: BodyOperation[]): BodyOperation[] {
    return operations
        .map(({ op, path, value }) => ({ op, path: path.trim(), value: op === 'delete' ? '' : value ?? '' }))
        .filter(({ path, value }) => path !== '' || value !== '')
        .map(({ op, path, value }) => (op === 'delete' ? { op, path } : { op, path, value }));
}

// toChannelConfig 生成渠道自身的配置字段, 提交与探测共用。
// 探测只用得上其中的地址, 路径, 代理与过滤表达式, 但必须与保存后生效的完全一致, 故由同一处给出。
// 与所选伪装无关的档位按后端同一规则归一为默认值, 读回的配置因此与提交的一致。
export function toChannelConfig(state: ChannelFormState) {
    return {
        name: state.name.trim(),
        dialect: state.dialect,
        enabled: state.enabled,
        base_url: state.base_url.trim(),
        openai_chat_completion_path: state.openai_chat_completion_path.trim(),
        openai_response_path: state.openai_response_path.trim(),
        anthropic_message_path: state.anthropic_message_path.trim(),
        openai_image_generation_path: state.openai_image_generation_path.trim(),
        openai_image_edit_path: state.openai_image_edit_path.trim(),
        proxy: state.proxy,
        custom_header: state.custom_header.filter((h) => h.header_key.trim() && (h.op === 'delete' || h.header_value !== '')),
        channel_proxy: state.channel_proxy.trim(),
        param_override: state.param_override.trim(),
        match_regex: state.match_regex.trim(),
        omp_history_compatibility: state.omp_history_compatibility,
        persona: state.persona,
        persona_profile: state.persona === 'none' ? '' : state.persona_profile,
        persona_gate: state.persona === 'claude-code' ? state.persona_gate : 'basic' as const,
        persona_auth: state.persona === 'claude-code' ? state.persona_auth : 'x-api-key' as const,
        persona_instructions: state.persona === 'codex-cli' ? state.persona_instructions : 'top' as const,
        isolation: state.isolation,
        // 额度规则随配置整体提交: 顺序即判定顺序, 这里的数组顺序就是界面上的顺序。
        // 状态码与正文都没填的是刚加的空行, 不提交: 后端拒收这种"任何失败都停用"的规则, 自动保存会因此报错。
        quota_rules: state.quota_rules
            .map(({ status, body_contains, action }) => ({
                status: Number.isFinite(status) ? Math.trunc(status) : 0,
                body_contains: body_contains.trim(),
                action,
            }))
            .filter(({ status, body_contains }) => status !== 0 || body_contains !== ''),
        body_operations: submittedBodyOperations(state.body_operations),
    };
}

// toChannelDetail 把表单状态还原为提交用的完整配置; 创建时 id 取 0, 由后端分配。
// 读写同构, 提交即全量: 无需与原渠道逐字段比对, 表单本就一次给出完整配置。
// 协议位为空的条目不是授权, 在此丢弃。
export function toChannelDetail(state: ChannelFormState, id: number): ChannelDetail {
    return {
        ...toChannelConfig(state),
        id,
        keys: state.keys.map(({ name, key, enabled, account_id }) => ({ name: name.trim(), key: key.trim(), enabled, account_id })),
        models: [...state.models],
        grants: [...state.grants]
            .filter(([, protocols]) => protocols !== 0)
            .map(([mapKey, protocols]) => {
                const [model_name, key_name] = mapKey.split('\0');
                return { model_name, key_name, protocols };
            }),
    };
}

// adoptSavedAccounts 把保存后后端给出的账号绑定并回表单。
// 伪装 + 标准档的渠道保存时, 后端为未绑定的凭据各建一个账号; 表单里这些凭据仍是 0,
// 不并回的话账号选择会一直显示「自动创建」。只认按名称对上的、表单里仍未绑定的凭据, 用户在保存途中改过的绑定不被覆盖。
// 没有可并回的绑定时返回原对象, 调用方据此不触发重渲染。
export function adoptSavedAccounts(state: ChannelFormState, saved: Pick<ChannelDetail, 'keys'>): ChannelFormState {
    const savedByName = new Map(saved.keys.map((key) => [key.name, key.account_id || 0]));
    let changed = false;
    const keys = state.keys.map((key) => {
        const accountId = savedByName.get(key.name.trim()) ?? 0;
        if (key.account_id !== 0 || accountId === 0) return key;
        changed = true;
        return { ...key, account_id: accountId };
    });
    return changed ? { ...state, keys } : state;
}
