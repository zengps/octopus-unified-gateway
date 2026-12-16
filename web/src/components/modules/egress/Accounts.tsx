import { useCallback, useMemo, useState, type ReactNode } from 'react';
import type { DragEndEvent } from '@dnd-kit/core';
import { rectSortingStrategy, SortableContext, verticalListSortingStrategy } from '@dnd-kit/sortable';
import { Fingerprint, Radio } from 'lucide-react';
import { useFormatter, useTranslations } from 'use-intl';
import { useQueryClient } from '@tanstack/react-query';
import {
    type EgressAccount,
    type EgressAccountExit,
    type EgressAccountIdentity,
    type EgressAccountPool,
    type EgressBoundChannel,
    type EgressTLSProfile,
    useCheckEgressExit,
} from '@/api/egress';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { IsolationTag, PersonaTag } from '@/components/common/PersonaTags';
import { LIFTED_CLASS, SortableDndContext, SortableHandle, useSortableRow, type SortableRow } from '@/components/common/sortable';
import { moveItem } from '@/components/modules/channel/order';
import { TAG_CLASS } from '@/lib/persona-tags';
import { formatSeconds } from '@/lib/utils';
import { ExpandableRow, FingerprintFields } from './Visuals';

const EXIT_COLORS: Record<EgressAccountExit['status'], string> = {
    no_proxy: 'text-muted-foreground',
    unmeasured: 'text-amber-600 dark:text-amber-400',
    expired: 'text-amber-600 dark:text-amber-400',
    error: 'text-destructive',
    ok: 'text-emerald-600 dark:text-emerald-400',
};
const EXIT_BADGES: Record<EgressAccountExit['status'], string> = {
    no_proxy: 'border-border bg-muted text-muted-foreground',
    unmeasured: 'border-amber-500/25 bg-amber-500/10 text-amber-600 dark:text-amber-400',
    expired: 'border-amber-500/25 bg-amber-500/10 text-amber-600 dark:text-amber-400',
    error: 'border-destructive/25 bg-destructive/10 text-destructive',
    ok: 'border-emerald-500/25 bg-emerald-500/10 text-emerald-600 dark:text-emerald-400',
};

// 每个账号的渠道顺序是本机的显示偏好, 不改变渠道路由优先级。channel_id/key_name 与 Binding 的 React key 用同一身份。
function bindingId(channel: EgressBoundChannel) {
    return `${channel.channel_id}/${channel.key_name}`;
}

function accountChannelOrderKey(accountId: number) {
    return `octopus.egress.account.${accountId}.channels`;
}

function readAccountChannelOrder(accountId: number): string[] {
    try {
        const raw = localStorage.getItem(accountChannelOrderKey(accountId));
        if (!raw) return [];
        const parsed: unknown = JSON.parse(raw);
        return Array.isArray(parsed) ? parsed.filter((id): id is string => typeof id === 'string') : [];
    } catch {
        return [];
    }
}

function writeAccountChannelOrder(accountId: number, order: string[]) {
    try {
        localStorage.setItem(accountChannelOrderKey(accountId), JSON.stringify(order));
    } catch {
        // 隐私模式等写不进去的场景按不持久化处理, 不影响本次拖动。
    }
}

function SortableBinding({ channel }: { channel: EgressBoundChannel }) {
    const t = useTranslations('persona');
    const id = bindingId(channel);
    const sortable = useSortableRow({ id });
    return <li
        ref={sortable.setNodeRef}
        style={sortable.style}
        {...sortable.pressProps}
        className={`group/row flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1 rounded-lg border border-border bg-background/60 px-2.5 py-1.5 ${sortable.isDragging ? LIFTED_CLASS : ''}`}
    >
        <SortableHandle label={t('dragAccountChannel')} row={sortable} />
        <span className="min-w-0 truncate text-base font-semibold" title={channel.channel_name}>{channel.channel_name}</span>
        <span className="min-w-0 truncate font-mono text-sm text-muted-foreground" title={channel.key_name}>{channel.key_name}</span>
        <span className="ml-auto flex shrink-0 flex-wrap items-center gap-1">
            {!channel.enabled && <span className={`${TAG_CLASS.sm} border-zinc-300 bg-zinc-200 text-zinc-700 dark:border-zinc-600 dark:bg-zinc-700 dark:text-zinc-200`}>{t('channelOff')}</span>}
            <PersonaTag persona={channel.persona} />
            <IsolationTag isolation={channel.isolation} />
        </span>
    </li>;
}

function Channels({ accountId, channels }: { accountId: number; channels: EgressBoundChannel[] }) {
    const t = useTranslations('persona');
    const [storedOrder, setStoredOrder] = useState<string[]>(() => readAccountChannelOrder(accountId));
    // 新绑定按接口顺序追加, 已解绑的丢弃, 损坏或重复的本机记录不影响正常列表。
    const ordered = useMemo(() => {
        const byId = new Map(channels.map((channel) => [bindingId(channel), channel]));
        const seen = new Set<string>();
        const result: EgressBoundChannel[] = [];
        for (const id of storedOrder) {
            const channel = byId.get(id);
            if (channel && !seen.has(id)) {
                seen.add(id);
                result.push(channel);
            }
        }
        for (const channel of channels) {
            const id = bindingId(channel);
            if (!seen.has(id)) result.push(channel);
        }
        return result;
    }, [channels, storedOrder]);
    const handleDragEnd = useCallback(({ active, over }: DragEndEvent) => {
        if (!over || active.id === over.id) return;
        const ids = ordered.map(bindingId);
        const from = ids.indexOf(String(active.id));
        const to = ids.indexOf(String(over.id));
        if (from < 0 || to < 0) return;
        const next = moveItem(ids, from, to);
        setStoredOrder(next);
        writeAccountChannelOrder(accountId, next);
    }, [accountId, ordered]);
    if (channels.length === 0) return <p className="text-sm text-muted-foreground">{t('noChannels')}</p>;
    return <SortableDndContext onDragEnd={handleDragEnd}>
        <SortableContext items={ordered.map(bindingId)} strategy={rectSortingStrategy}>
            <ul className="grid gap-1.5 [grid-template-columns:repeat(auto-fit,minmax(min(100%,20rem),1fr))]">
                {ordered.map((channel) => <SortableBinding key={bindingId(channel)} channel={channel} />)}
            </ul>
        </SortableContext>
    </SortableDndContext>;
}

function readSiteAccountOrder(siteKey: string): number[] {
    try {
        const raw = localStorage.getItem(`octopus.egress.site.${siteKey}.accounts`);
        if (!raw) return [];
        const parsed: unknown = JSON.parse(raw);
        return Array.isArray(parsed) ? parsed.filter((id): id is number => typeof id === 'number') : [];
    } catch {
        return [];
    }
}

function writeSiteAccountOrder(siteKey: string, order: number[]) {
    try {
        localStorage.setItem(`octopus.egress.site.${siteKey}.accounts`, JSON.stringify(order));
    } catch {
        // Private mode and storage quotas shouldn't disable current-session dragging.
    }
}

function SortableAccount({ account, now, remark, remarkError }: {
    account: EgressAccount;
    now: Date;
    remark?: string;
    remarkError?: string;
}) {
    const sortable = useSortableRow({ id: account.account_id });
    return <div ref={sortable.setNodeRef} style={sortable.style} {...sortable.pressProps}
        className={`group/row min-w-0 rounded-xl ${sortable.isDragging ? LIFTED_CLASS : ''}`}>
        <AccountRow account={account} now={now} remark={remark} remarkError={remarkError} sortable={sortable} />
    </div>;
}

export function SortableAccountList({ siteKey, accounts, now, remarks, remarkError }: {
    siteKey: string;
    accounts: EgressAccount[];
    now: Date;
    remarks: ReadonlyMap<number, string | undefined>;
    remarkError?: string;
}) {
    const [storedOrder, setStoredOrder] = useState<number[]>(() => readSiteAccountOrder(siteKey));
    const ordered = useMemo(() => {
        const byID = new Map(accounts.map((account) => [account.account_id, account]));
        const seen = new Set<number>();
        const result: EgressAccount[] = [];
        for (const id of storedOrder) {
            const account = byID.get(id);
            if (account && !seen.has(id)) {
                seen.add(id);
                result.push(account);
            }
        }
        for (const account of accounts) {
            if (!seen.has(account.account_id)) result.push(account);
        }
        return result;
    }, [accounts, storedOrder]);
    const handleDragEnd = useCallback(({ active, over }: DragEndEvent) => {
        if (!over || active.id === over.id) return;
        const ids = ordered.map((account) => account.account_id);
        const from = ids.indexOf(Number(active.id));
        const to = ids.indexOf(Number(over.id));
        if (from < 0 || to < 0) return;
        const next = moveItem(ids, from, to);
        setStoredOrder(next);
        writeSiteAccountOrder(siteKey, next);
    }, [ordered, siteKey]);

    return <SortableDndContext onDragEnd={handleDragEnd}>
        <SortableContext items={ordered.map((account) => account.account_id)} strategy={verticalListSortingStrategy}>
            <div className="space-y-1.5">
                {ordered.map((account) => <SortableAccount key={account.account_id} account={account} now={now}
                    remark={remarks.get(account.account_id)} remarkError={remarkError} />)}
            </div>
        </SortableContext>
    </SortableDndContext>;
}

function IdentityValue({ label, value, full }: { label: string; value: string; full: string }) {
    return <Tooltip>
        <TooltipTrigger asChild>
            <p tabIndex={0} className="flex min-w-0 items-baseline gap-1.5 text-sm">
                <span className="shrink-0 text-muted-foreground">{label}</span>
                <span className="min-w-0 truncate font-mono">{value || '—'}</span>
            </p>
        </TooltipTrigger>
        <TooltipContent side="top" sideOffset={6} className="max-w-[min(28rem,calc(100vw-2rem))] break-all font-mono">{full || '—'}</TooltipContent>
    </Tooltip>;
}

function Identity({ identity }: { identity: EgressAccountIdentity }) {
    const t = useTranslations('persona');
    return <div className="min-w-0 space-y-0.5">
        <IdentityValue label="Claude" value={identity.claude_device_id.slice(0, 8)} full={identity.claude_device_id} />
        <IdentityValue label="Codex" value={identity.codex_installation_id.slice(0, 8)} full={identity.codex_installation_id} />
        <p className="text-xs text-muted-foreground">{t('identityHint')}</p>
    </div>;
}

// 一份指纹一块: 头行是模板名、栈与 ALPN, 下面是 JA3 / JA4 与完整 JA3 串; 两份并排放在整宽区, 长串不再把中间一列撑出大片空白。
function PersonaTLS({ profile }: { profile: EgressTLSProfile }) {
    const t = useTranslations('persona');
    return <div className="min-w-0 space-y-1.5 rounded-lg border border-border bg-background/60 p-2.5 text-sm">
        <p className="flex flex-wrap items-center gap-1.5">
            <span className="break-all font-mono text-base font-semibold">{profile.profile_id || profile.family || t('none')}</span>
            {profile.source === 'template' && <Badge variant="outline" className="px-1.5 py-0 text-xs text-muted-foreground">{t('tlsTemplate')}</Badge>}
            <span className="text-muted-foreground">{t('stack')} · {profile.stack || '—'}</span>
            {profile.alpn?.map((protocol) => <Badge key={protocol} variant="outline" className="px-1.5 py-0 text-xs" title={t('offeredALPN')}>{protocol}</Badge>)}
        </p>
        <FingerprintFields userAgent={profile.user_agent} ja3={profile.ja3} ja4={profile.ja4} ja3String={profile.ja3_string} unmeasured={t('tlsUnmeasured')} />
        {profile.error && <p className="break-words text-destructive">{profile.error}</p>}
    </div>;
}

function Pool({ pool }: { pool: EgressAccountPool }) {
    const t = useTranslations('persona');
    const format = useFormatter();
    const cell = (label: string, value: string) => <div className="flex min-w-0 items-baseline gap-1">
        <dt className="shrink-0 text-xs text-muted-foreground">{label}</dt>
        <dd className="min-w-0 truncate text-sm font-semibold tabular-nums">{value}</dd>
    </div>;
    return <dl className="grid grid-cols-2 gap-x-2 gap-y-0.5">
        {cell(t('dials'), format.number(pool.dials))}
        {cell(t('reused'), format.number(pool.reused))}
        {cell(t('resumed'), format.number(pool.resumed))}
        {cell(`${t('idle')}/${t('active')}`, `${format.number(pool.idle)}/${format.number(pool.active)}`)}
    </dl>;
}

// Rendering only reads the cached observation; the button below is the sole probe.
function ExitCell({ exit, now }: { exit: EgressAccountExit; now: Date }) {
    const t = useTranslations('persona');
    const format = useFormatter();
    const measured = exit.measured_at ? new Date(exit.measured_at) : null;
    return <div className="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-1">
        {exit.ip && <span className="min-w-0 break-all font-mono text-sm">{exit.ip}</span>}
        <Tooltip>
            <TooltipTrigger asChild>
                <Badge tabIndex={0} variant="outline" className={`max-w-full px-1.5 py-0 text-xs ${EXIT_BADGES[exit.status]} ${exit.error ? 'cursor-help decoration-dotted underline-offset-2 hover:underline' : ''}`}>{t(`exitStatus.${exit.status}`)}</Badge>
            </TooltipTrigger>
            <TooltipContent side="top" sideOffset={8} className="max-w-[min(28rem,calc(100vw-2rem))]">
                {exit.error
                    ? <span className="break-all">{exit.error}</span>
                    : <span>{t(`exitStatus.${exit.status}`)}</span>}
                {measured && <span className="block">{format.dateTime(measured, { dateStyle: 'medium', timeStyle: 'medium' })} · {formatSeconds(exit.duration_ms)}</span>}
            </TooltipContent>
        </Tooltip>
        {measured && <span className="text-xs text-muted-foreground">{format.relativeTime(measured, now)}</span>}
    </div>;
}

function Field({ label, children }: { label: string; children: ReactNode }) {
    return <div className="min-w-0 space-y-1">
        <dt className="text-xs text-muted-foreground">{label}</dt>
        <dd className="min-w-0">{children}</dd>
    </div>;
}

export function AccountRow({ account, now, remark, remarkError, sortable }: { account: EgressAccount; now: Date; remark?: string; remarkError?: string; sortable: SortableRow }) {
    const t = useTranslations('persona');
    const format = useFormatter();
    const queryClient = useQueryClient();
    const check = useCheckEgressExit();
    // 同一种「伪装 × 防关联」只出一枚标签; 渠道名留给悬停提示。整组都停用时标签淡显。
    const modes = [...account.channels.reduce((map, channel) => {
        const key = `${channel.persona}/${channel.isolation}`;
        const mode = map.get(key) ?? { persona: channel.persona, isolation: channel.isolation, names: [] as string[], enabled: false };
        if (!mode.names.includes(channel.channel_name)) mode.names.push(channel.channel_name);
        mode.enabled ||= channel.enabled;
        return map.set(key, mode);
    }, new Map<string, { persona: string; isolation: string; names: string[]; enabled: boolean }>()).values()];
    // UA 列是账号对上游自报的身份: 伪装取模板抓包的值, 不伪装写「透传客户端」或渠道自定义的值; TLS 栈在展开后的指纹卡里。
    // 同一种「来源 × 值」只写一次, 第一种写在格里, 全部连同渠道名放进悬停提示。
    const agents = [...account.channels.reduce((map, channel) => {
        const key = `${channel.user_agent_source}/${channel.user_agent}`;
        const agent = map.get(key) ?? { source: channel.user_agent_source, value: channel.user_agent, names: [] as string[] };
        if (!agent.names.includes(channel.channel_name)) agent.names.push(channel.channel_name);
        return map.set(key, agent);
    }, new Map<string, { source: EgressBoundChannel['user_agent_source']; value: string; names: string[] }>()).values()];
    const agentText = (agent: typeof agents[number]) => agent.source === 'client' ? t('agentClient') : agent.source === 'removed' ? t('agentRemoved') : agent.value.split(' ')[0];
    const agentTip = agents.map((agent) => `${agent.source === 'client' ? t('agentClientHint') : agent.source === 'removed' ? t('agentRemovedHint') : `${agent.value} · ${t(agent.source === 'custom' ? 'agentCustomHint' : 'agentProfileHint')}`} · ${agent.names.join(' / ')}`).join('\n');
    const action = <Tooltip>
        <TooltipTrigger asChild>
            {/* 禁用按钮不接收指针事件, 由外层承接测量说明。 */}
            <span className="shrink-0">
                <Button type="button" size="xs" variant="outline" className="rounded-lg" disabled={!account.proxy || check.isPending} onClick={() => check.mutate(account.account_id, {
                    onSuccess: () => { void queryClient.invalidateQueries({ queryKey: ['egress', 'status'] }); },
                })}>
                    {check.isPending ? t('loading') : t('measureExit')}
                </Button>
            </span>
        </TooltipTrigger>
        <TooltipContent side="top" sideOffset={8} className="max-w-[min(28rem,calc(100vw-2rem))]">{t('exitHelp')}</TooltipContent>
    </Tooltip>;
    return <div className="min-w-0 space-y-1">
        {/* xl 以上各行共用同一套列宽(按真实内容定的上下限), 列与列对齐; 余下宽度平均分到列间距, 不再让出口列独吞成一大段空白。 */}
        <ExpandableRow action={action} summary={<span className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-sm xl:grid xl:justify-between xl:gap-x-4 xl:[grid-template-columns:2rem_minmax(6rem,10rem)_minmax(12rem,17rem)_minmax(9rem,13rem)_minmax(10rem,20rem)_minmax(5.5rem,7rem)]">
            <span className="flex shrink-0 items-center gap-1">
                <SortableHandle label={t('dragLogicalAccount')} row={sortable} className="-ml-1" />
                <span aria-hidden="true" className={`size-2 shrink-0 rounded-full bg-current ${EXIT_COLORS[account.exit.status]}`} />
            </span>
            <span className="min-w-0 max-w-[12rem] truncate xl:max-w-none text-base font-semibold" title={account.name}>{account.name}</span>
            {/* 出口状态在前、定宽居中, 地址在后: 地址长短不一, 状态跟在地址后面时各行错位。 */}
            <span className="flex min-w-0 flex-1 items-center gap-2 xl:flex-none">
                <span className={`min-w-16 shrink-0 rounded border px-1.5 py-0.5 text-center text-xs ${EXIT_BADGES[account.exit.status]}`} title={account.exit.error || account.exit.ip}>{t(`exitStatus.${account.exit.status}`)}</span>
                <span className="min-w-0 truncate font-mono text-muted-foreground" title={account.proxy || t('noProxy')}>{account.proxy || '—'}</span>
            </span>
            <span className="flex min-w-0 max-w-[12rem] items-baseline gap-1.5 xl:max-w-none" title={agentTip}>
                <span className="shrink-0 text-xs text-muted-foreground">UA</span>
                <span className={`min-w-0 truncate ${agents[0]?.value ? 'font-mono' : ''}`}>{agents.length > 0 ? agentText(agents[0]) : '—'}</span>
                {agents.length > 1 && <span className="shrink-0 text-xs text-muted-foreground">+{agents.length - 1}</span>}
            </span>
            {/* 摘要只说这个账号怎么发请求: 每种「伪装 × 防关联」组合一枚标签, 渠道名在悬停提示与展开后的渠道列表里。 */}
            <span className="flex min-w-0 flex-wrap items-center gap-1">
                {modes.map((mode) => <PersonaTag key={`${mode.persona}/${mode.isolation}`} size="xs" persona={mode.persona} isolation={mode.isolation}
                    title={`${mode.isolation === 'strict' ? t('strict') : t('standard')} · ${mode.names.join(' / ')}`} className={mode.enabled ? '' : 'opacity-60'} />)}
                {account.channels.length === 0 && <span className="text-xs text-muted-foreground">{t('noChannels')}</span>}
            </span>
            <span className="shrink-0 whitespace-nowrap text-muted-foreground tabular-nums xl:justify-self-end" title={`${t('active')} ${format.number(account.pool.active)} / ${t('idle')} ${format.number(account.pool.idle)}`}>{t('connections')} {format.number(account.pool.active)} / {format.number(account.pool.idle)}</span>
        </span>}>
            <div className="space-y-3">
                <dl className="grid gap-x-6 gap-y-3 sm:grid-cols-2 lg:grid-cols-3 2xl:[grid-template-columns:minmax(0,1fr)_minmax(0,1fr)_minmax(23.5rem,1.7fr)_minmax(0,1fr)_minmax(0,1fr)]">
                    <Field label={t('exitColumn')}>
                        <p className="truncate font-mono text-sm" title={account.proxy || t('noProxy')}>{account.proxy || t('noProxy')}</p>
                        <ExitCell exit={account.exit} now={now} />
                    </Field>
                    <Field label={t('deviceIdentity')}><Identity identity={account.identity} /></Field>
                    <Field label={t('namespaces')}>
                        {/* 命名空间是整串 ID: 不拆行(拆开只会把最后一两个字符挤到下一行), 放不下时截断, 悬停看完整值。 */}
                        <IdentityValue label="Claude" value={account.claude_namespace} full={account.claude_namespace} />
                        <IdentityValue label="Codex" value={account.codex_namespace} full={account.codex_namespace} />
                    </Field>
                    <Field label={t('connections')}><Pool pool={account.pool} /></Field>
                    <Field label={t('remark')}>{remarkError && remark === undefined ? <p role="alert" className="break-words text-sm text-destructive">{remarkError}</p> : <p className="whitespace-pre-wrap break-words text-sm">{remark === undefined ? t('loading') : remark || '—'}</p>}</Field>
                </dl>
                <section className="min-w-0 space-y-1.5 border-t border-border/60 pt-3">
                    <h4 className="flex items-center gap-1.5 text-sm font-medium"><Radio className="size-3.5 text-muted-foreground" aria-hidden="true" />{t('channelsColumn')}</h4>
                    <Channels key={account.account_id} accountId={account.account_id} channels={account.channels} />
                </section>
                {account.tls.length > 0 && <section className="min-w-0 space-y-1.5 border-t border-border/60 pt-3">
                    <h4 className="flex items-center gap-1.5 text-sm font-medium"><Fingerprint className="size-3.5 text-muted-foreground" aria-hidden="true" />{t('tlsColumn')}</h4>
                    <div className="grid gap-2 lg:grid-cols-2">{account.tls.map((profile) => <PersonaTLS key={`${profile.family}/${profile.profile_id}/${profile.stack}`} profile={profile} />)}</div>
                </section>}
            </div>
        </ExpandableRow>
        {check.error && <p role="alert" className="px-3 text-sm break-words text-destructive">{check.error.message}</p>}
    </div>;
}