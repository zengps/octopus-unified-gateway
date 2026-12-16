import { useMutation, useQuery } from '@tanstack/react-query';
import { apiRequest } from './client';

// PersonaFamily 是有抓包 profile 的伪装族, 与渠道 persona 中除 none 以外的取值一致。
export type PersonaFamily = 'claude-code' | 'codex-cli';

// EgressProfile 是 profile 目录里的一条登记(GET /api/v1/egress/profiles)。
// default 表示它是所属族的默认 profile: 渠道 persona_profile 留空时请求按它发出。
export type EgressProfile = {
    id: string;
    family: PersonaFamily;
    source: string; // 抓包来源与版本说明。
    alpn: string[];
    default: boolean;
    // Computed from client_hello_hex; absent for profiles without a capture.
    ja3?: string;
    ja3_string?: string;
    ja4?: string;
    user_agent?: string; // 模板抓包里的 User-Agent, 伪装请求原样发出。
};

// EgressPoolStats 与后端 egress.PoolStats 对齐。
export type EgressPoolStats = {
    idle: number;
    active: number;
    dials: number;
    reused: number; // 复用连接完成的交换次数。
    resumed: number; // 复用了先前 TLS 会话的握手次数。
};

// EgressEvent 与后端 egress.Event 对齐; 后端保证不含凭据、请求体与身份种子。
export type EgressEvent = {
    at: string;
    session?: string;
    status: number;
    outcome: 'ok' | 'upstream_error' | 'transport_error' | 'canceled' | 'truncated' | 'refused' | string;
    duration_ms: number;
    bytes_out: number;
    bytes_in: number;
    retry_after?: string;
    error?: string;
};

// EgressTransportStatus 与后端 egress.Status 对齐; proxy 已由后端去掉凭据。
export type EgressTransportStatus = {
    kind: string; // plain | claude-code | codex-cli
    profile?: string;
    account_id?: number;
    proxy: string;
    in_flight: number;
    closed: boolean;
    pool: EgressPoolStats;
    recent: EgressEvent[] | null;
};

// EgressTransport 是一个运行中的传输代际; retired 表示配置已变, 只服务尚未结束的在途请求。
export type EgressTransport = {
    generation: number;
    channel_id: number;
    channel_name: string;
    key_name: string;
    retired?: boolean;
    status: EgressTransportStatus;
};

export type EgressCheckLevel = 'bad' | 'warn' | 'ok';
// code names the rule and is translated in the panel with params; text is the English fallback.
export type EgressCheck = { level: EgressCheckLevel; scope: string; code: string; params?: Record<string, string>; text: string };

// Observations exist only after a manual check on this redacted proxy in this process.
// A successful observation expires after 10 minutes; polling never probes.
export type EgressAccountExit = {
    status: 'no_proxy' | 'unmeasured' | 'error' | 'expired' | 'ok';
    ip: string;
    measured_at: string | null;
    duration_ms: number;
    error: string;
};

export type EgressBoundChannel = {
    channel_id: number;
    channel_name: string;
    key_name: string;
    persona: string;
    isolation: string;
    enabled: boolean; // Both channel and key enabled.
    // user_agent 是这条绑定发给上游的 User-Agent: profile = 伪装模板里抓包的值, custom = 渠道自定义 Header 设的值,
    // removed = 渠道显式删掉(不发), client = 原样转发客户端自己的 UA(测活时为 Octopus/1.0); 后两种 user_agent 为空。
    user_agent: string;
    user_agent_source: 'profile' | 'custom' | 'removed' | 'client';
};

// EgressAccountIdentity is derived from the account namespace and this machine's
// seed. The page shows the prefix; the full value stays in the tooltip.
export type EgressAccountIdentity = {
    claude_device_id: string;
    codex_installation_id: string;
};

// EgressTLSProfile is one TLS shape an account's channels send. The fingerprint
// is computed from the profile's captured ClientHello ("capture"), from a
// loopback measurement ("measured"), or absent because only a profile template
// is known ("template").
export type EgressTLSProfile = {
    profile_id: string;
    family: string;
    stack: string;
    source: 'capture' | 'measured' | 'template';
    ja3: string;
    ja3_string: string;
    ja4: string;
    alpn: string[] | null;
    user_agent?: string; // 伪装模板抓包里的 User-Agent; 不伪装的 Go 栈没有。
    error?: string;
};

// EgressAccountPool sums the connection pools of the account's live generations.
export type EgressAccountPool = {
    idle: number;
    active: number;
    dials: number;
    reused: number;
    resumed: number;
};

export type EgressAccount = {
    account_id: number;
    name: string;
    site: string;
    site_key: string; // Station (registrable domain); every subdomain entry of one station shares it.
    proxy: string; // Redacted; empty when no account proxy is configured.
    claude_namespace: string;
    codex_namespace: string;
    identity: EgressAccountIdentity;
    tls: EgressTLSProfile[];
    pool: EgressAccountPool;
    channels: EgressBoundChannel[];
    exit: EgressAccountExit;
};

// EgressStackCapture is the startup loopback measurement of one TLS stack.
// done is true once the attempt finished; err says why it failed.
export type EgressStackCapture = {
    done: boolean;
    ja3: string;
    ja4: string;
    ja3_string: string;
    alpn: string[] | null;
    err: string;
};

// EgressPlainChannel is one non-persona channel: where it leaves, which stack
// it sends and this run's connection counts for it.
export type EgressPlainChannel = {
    channel_id: number;
    name: string;
    exit: string; // Redacted; "direct" when no proxy is configured.
    tls: boolean; // The base URL is https, so a ClientHello is actually sent.
    stack: string;
    ja3: string;
    ja3_string: string;
    ja4: string;
    alpn: string[] | null;
    new: number;
    reused: number;
    resumed: number;
    protocols: string[] | null;
};

export type EgressStatus = {
    transports: EgressTransport[] | null;
    accounts: EgressAccount[];
    plain: EgressPlainChannel[];
    // Loopback measurements of the plain stack and of the SChannel helper.
    stacks: { go: EgressStackCapture; codex: EgressStackCapture };
    checks: EgressCheck[];
    // Highest severity among checks: bad > warn > ok.
    worst: EgressCheckLevel;
};

// EgressExitResult 是一次手动测出口的结果; error 非空时 ip 为空。
export type EgressExitResult = {
    account_id: number;
    proxy: string;
    ip: string;
    duration_ms: number;
    error: string;
};

/**
 * 获取已登记的伪装 profile 目录。
 */
export function useEgressProfiles(enabled = true) {
    return useQuery({
        queryKey: ['egress', 'profiles'],
        queryFn: () => apiRequest<EgressProfile[]>('/api/v1/egress/profiles'),
        enabled,
    });
}

/**
 * 出口状态 Hook, 每 5 秒刷新一次: 连接池与最近事件变化快, 页面打开期间需要接近实时。
 * 状态轮询不发上游请求; 出口 IP 只有手动点击才会测量。
 */
export function useEgressStatus() {
    return useQuery({
        queryKey: ['egress', 'status'],
        queryFn: () => apiRequest<EgressStatus>('/api/v1/egress/status'),
        refetchInterval: 5000,
    });
}

/**
 * 手动测出口 Hook: 经指定账号的出口请求系统设置里的 IP 回显地址。
 */
export function useCheckEgressExit() {
    return useMutation({
        mutationFn: (accountId: number) => apiRequest<EgressExitResult>('/api/v1/egress/check-exit', {
            method: 'POST',
            body: { account_id: accountId },
        }),
    });
}