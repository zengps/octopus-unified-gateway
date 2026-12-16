import { Protocol, type BodyOperation, type Persona } from '@/api/channel';
import type { Account } from '@/api/account';
import type { EgressProfile } from '@/api/egress';
import type { ChannelFormState } from './state';

// 渠道保存规则 a-h 的前端镜像, 只为尽早提示; 后端是唯一裁决方, 它返回的错误一律原样展示。
// 规则 e 的跨渠道部分要看其他渠道的凭据明文, 前端拿不到, 只能镜像渠道内的那一半, 其余由后端回报。

// PersonaStep 是问题所属的表单步骤, 供步骤导航标红与跳转。
export type PersonaStep = 'persona' | 'keys' | 'grants' | 'advanced';

// PersonaIssue 是一条待修正的问题; code 对应 channel.form.issue.<code> 文案, params 是文案参数。
// warning 只提示风险, 不阻止保存(严格账号共用出口)。
export type PersonaIssue = {
    code: string;
    step: PersonaStep;
    params?: Record<string, string | number>;
    warning?: boolean;
};

// ProfileCatalog 是 profile 目录的加载状态; 接口未提供或目录未加载时 error 为后端原话。
export type ProfileCatalog =
    | { state: 'loading' }
    | { state: 'ready'; profiles: EgressProfile[] }
    | { state: 'unavailable'; error: string };

export type PersonaContext = {
    accounts?: Account[]; // 账号列表尚未取回或接口不可用时为空, 依赖账号的检查交给后端。
    catalog: ProfileCatalog;
};

export const PERSONAS: Persona[] = ['none', 'claude-code', 'codex-cli'];
export const PERSONA_GATES = ['basic', 'any', 'ag'] as const;
export const PERSONA_AUTHS = ['x-api-key', 'bearer'] as const;
export const PERSONA_INSTRUCTIONS = ['top', 'fold'] as const;
export const ISOLATIONS = ['standard', 'strict'] as const;
export const BODY_OPERATION_OPS: BodyOperation['op'][] = ['set', 'delete', 'array_prepend'];

// requiredProtocol 给出伪装固定使用的出站协议位; 不伪装时没有要求。
export function requiredProtocol(persona: Persona) {
    if (persona === 'claude-code') return Protocol.AnthropicMessage;
    if (persona === 'codex-cli') return Protocol.OpenAIResponse;
    return 0;
}

// personaGeneratesHeader 判断伪装渠道上的自定义 Header 是否会与伪装自身生成的 Header 冲突(规则 g)。
// anthropic-beta / anthropic-version 在 claude-code 渠道上允许: 它们钉住这两个槽位, 取代 profile 里的值。
export function personaGeneratesHeader(persona: Persona, headerKey: string) {
    if (persona === 'none') return false;
    const name = headerKey.trim().toLowerCase();
    if (name === 'anthropic-beta' || name === 'anthropic-version') return persona !== 'claude-code';
    return name === 'user-agent'
        || name === 'x-app'
        || name === 'originator'
        || name === 'session-id'
        || name === 'thread-id'
        || name === 'x-client-request-id'
        || name === 'anthropic-dangerous-direct-browser-access'
        || name.startsWith('x-stainless-')
        || name.startsWith('x-codex-')
        || name.startsWith('x-openai-');
}

// isHTTPProxy 判断代理地址是否为 http://host 形式; codex-cli 的 helper 只会走 HTTP CONNECT(规则 h)。
function isHTTPProxy(value: string) {
    try {
        const parsed = new URL(value);
        return parsed.protocol === 'http:' && parsed.host !== '';
    } catch {
        return false;
    }
}

// autoCreatesAccounts 表示保存时后端会为未绑定账号的凭据各建一个账号(规则 f)。
export function autoCreatesAccounts(state: Pick<ChannelFormState, 'persona' | 'isolation'>) {
    return state.persona !== 'none' && state.isolation === 'standard';
}

// validatePersona 逐条检查规则 a-h 中前端能判断的部分, 按步骤顺序返回问题。
export function validatePersona(state: ChannelFormState, context: PersonaContext): PersonaIssue[] {
    const issues: PersonaIssue[] = [];
    const { persona, isolation } = state;

    // a) 枚举取值。
    if (!PERSONAS.includes(persona)) issues.push({ code: 'invalidEnum', step: 'persona', params: { field: 'persona', value: String(persona) } });
    if (!(ISOLATIONS as readonly string[]).includes(isolation)) issues.push({ code: 'invalidEnum', step: 'persona', params: { field: 'isolation', value: String(isolation) } });
    if (persona === 'claude-code' && !(PERSONA_GATES as readonly string[]).includes(state.persona_gate)) {
        issues.push({ code: 'invalidEnum', step: 'persona', params: { field: 'persona_gate', value: String(state.persona_gate) } });
    }
    if (persona === 'claude-code' && !(PERSONA_AUTHS as readonly string[]).includes(state.persona_auth)) {
        issues.push({ code: 'invalidEnum', step: 'persona', params: { field: 'persona_auth', value: String(state.persona_auth) } });
    }
    if (persona === 'codex-cli' && !(PERSONA_INSTRUCTIONS as readonly string[]).includes(state.persona_instructions)) {
        issues.push({ code: 'invalidEnum', step: 'persona', params: { field: 'persona_instructions', value: String(state.persona_instructions) } });
    }

    // c) 指定的 profile 必须在目录里且族别一致; 目录不可用时无从确认, 后端同样拒绝。
    if (persona !== 'none' && state.persona_profile !== '') {
        if (context.catalog.state === 'unavailable') {
            issues.push({ code: 'profileCatalogUnavailable', step: 'persona', params: { error: context.catalog.error } });
        } else if (context.catalog.state === 'ready') {
            const entry = context.catalog.profiles.find((profile) => profile.id === state.persona_profile);
            if (!entry || entry.family !== persona) {
                issues.push({ code: 'profileMismatch', step: 'persona', params: { profile: state.persona_profile, persona } });
            }
        }
    }

    // d) 严格档: 每把凭据都绑定一个存在且有出口的账号。
    // h) codex-cli: 生效出口为空或 http://; 严格档看账号出口, 标准档看渠道代理。
    const accountsById = context.accounts ? new Map(context.accounts.map((account) => [account.id, account])) : undefined;
    const strictExits = new Map<string, string[]>();
    for (const key of state.keys) {
        const account = accountsById?.get(key.account_id);
        if (isolation === 'strict') {
            if (key.account_id === 0) {
                issues.push({ code: 'strictKeyUnbound', step: 'keys', params: { key: key.name } });
            } else if (accountsById && !account) {
                issues.push({ code: 'accountMissing', step: 'keys', params: { key: key.name, id: key.account_id } });
            } else if (account && account.proxy_url.trim() === '') {
                issues.push({ code: 'strictAccountNoProxy', step: 'keys', params: { key: key.name, account: account.name } });
            }
            if (account && account.proxy_url.trim() !== '') {
                const holders = strictExits.get(account.proxy_url.trim()) ?? [];
                if (!holders.includes(account.name)) holders.push(account.name);
                strictExits.set(account.proxy_url.trim(), holders);
            }
        } else if (key.account_id !== 0 && accountsById && !account) {
            issues.push({ code: 'accountMissing', step: 'keys', params: { key: key.name, id: key.account_id } });
        }
        if (persona === 'codex-cli') {
            const exit = isolation === 'strict' ? account?.proxy_url.trim() ?? '' : state.channel_proxy.trim();
            if (exit !== '' && !isHTTPProxy(exit)) {
                issues.push({ code: 'codexProxyScheme', step: isolation === 'strict' ? 'keys' : 'advanced', params: { key: key.name } });
            }
        }
    }
    for (const [, holders] of strictExits) {
        if (holders.length > 1) issues.push({ code: 'strictSharedExit', step: 'keys', params: { accounts: holders.join(', ') }, warning: true });
    }

    // e) 渠道内同一个凭据值绑到不同账号(跨渠道的冲突由后端点名两个渠道)。
    if (persona !== 'none' || isolation === 'strict') {
        const byValue = new Map<string, number>();
        for (const key of state.keys) {
            const value = key.key.trim();
            if (value === '') continue;
            const prior = byValue.get(value);
            if (prior !== undefined && prior !== key.account_id) {
                issues.push({ code: 'keyBoundTwice', step: 'keys', params: { key: key.name } });
            }
            byValue.set(value, key.account_id);
        }
    }

    // b) 伪装渠道: 每条授权都带伪装协议位, 且都不带图片位。
    const required = requiredProtocol(persona);
    if (required !== 0) {
        for (const [mapKey, protocols] of state.grants) {
            if (protocols === 0) continue;
            const [model, key] = mapKey.split('\0');
            if ((protocols & required) === 0) issues.push({ code: 'grantMissingProtocol', step: 'grants', params: { model, key } });
            if ((protocols & Protocol.OpenAIImage) !== 0) issues.push({ code: 'grantImage', step: 'grants', params: { model, key } });
        }
    }

    // g) 伪装渠道上与伪装生成的 Header 冲突的自定义 Header, 按提交的那一份检查。
    for (const header of state.custom_header) {
        if (!header.header_key.trim() || (header.op !== 'delete' && header.header_value === '')) continue;
        if (personaGeneratesHeader(persona, header.header_key)) {
            issues.push({ code: 'headerGenerated', step: 'advanced', params: { header: header.header_key.trim() } });
        }
    }

    // 请求体操作: op 合法, 路径非空, 值不含模板(后端不渲染模板, 含 {{ 的值保存即被拒绝)。
    state.body_operations.forEach((operation, index) => {
        const row = index + 1;
        if (!BODY_OPERATION_OPS.includes(operation.op)) issues.push({ code: 'bodyOpInvalid', step: 'advanced', params: { row, op: String(operation.op) } });
        const value = operation.op === 'delete' ? '' : operation.value ?? '';
        if (operation.path.trim() === '' && value !== '') issues.push({ code: 'bodyOpPath', step: 'advanced', params: { row } });
        if (value.includes('{{')) issues.push({ code: 'bodyOpTemplate', step: 'advanced', params: { row } });
    });

    return issues;
}
