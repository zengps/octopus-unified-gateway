import { cn } from '@/lib/utils';
import { useCallback, useMemo, useState, type ReactNode } from 'react';
import type { DragEndEvent } from '@dnd-kit/core';
import { rectSortingStrategy, SortableContext } from '@dnd-kit/sortable';
import { CheckCircle2 } from 'lucide-react';
import { motion } from 'motion/react';
import { useNow, useTranslations } from 'use-intl';
import { useAccountList } from '@/api/account';
import { useEgressProfiles, useEgressStatus, type EgressAccount } from '@/api/egress';
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { LIFTED_CLASS, SortableDndContext, SortableHandle, useSortableRow } from '@/components/common/sortable';
import { moveItem } from '@/components/modules/channel/order';
import { SortableAccountList } from './Accounts';
import { HealthChecks } from './HealthChecks';
import { PlainChannels } from './Plain';
import { Profiles } from './Profiles';
import { RequestRecords } from './RequestRecords';
import { EgressSummary } from './Summary';
import { TransportGenerations } from './Transports';
import { InfoTip } from './Visuals';

// 站方组的顺序是本机的显示偏好: 记的是站方主体(注册域), 新站按原有排法追加到末尾。
const SITE_ORDER_STORAGE_KEY = 'octopus.egress.sites';

function readSiteOrder(): string[] {
    try {
        const raw = localStorage.getItem(SITE_ORDER_STORAGE_KEY);
        if (!raw) return [];
        const parsed: unknown = JSON.parse(raw);
        return Array.isArray(parsed) ? parsed.filter((site): site is string => typeof site === 'string') : [];
    } catch {
        return [];
    }
}

function writeSiteOrder(order: string[]) {
    try {
        localStorage.setItem(SITE_ORDER_STORAGE_KEY, JSON.stringify(order));
    } catch {
        // 隐私模式等写不进去的场景按不持久化处理, 不影响本次拖动。
    }
}

// accountTier 是账号在出口页的排位, 数字小的在上。
function accountTier(account: EgressAccount) {
    const disguised = (persona: string) => persona === 'claude-code' || persona === 'codex-cli';
    if (account.channels.length === 0) return 3;
    if (account.channels.some((channel) => disguised(channel.persona) && channel.isolation === 'strict')) return 0;
    if (account.channels.some((channel) => disguised(channel.persona))) return 1;
    return 2;
}

// SortableSite 是一整个站方组的壳: 按住组头(标题行的空白)或左侧拖柄拖动整组, 组内账号行各自还能拖渠道与展开。
function SortableSite({ site, hosts, children }: { site: string; hosts: string[]; children: ReactNode }) {
    const t = useTranslations('persona');
    const sortable = useSortableRow({ id: site });
    return <div ref={sortable.setNodeRef} style={sortable.style} {...sortable.pressProps}
        className={cn('min-w-0 space-y-1.5 rounded-xl', sortable.isDragging && LIFTED_CLASS)}>
        <h3 className="group/row flex min-w-0 items-center gap-1.5 px-1 text-xs font-medium text-muted-foreground" title={hosts.join(' / ')}>
            <SortableHandle label={t('dragSiteGroup')} row={sortable} />
            <span className="truncate">{site}</span>
        </h3>
        {children}
    </div>;
}

// 页签选中底是一块随选中项滑动的实心块(motion layoutId), 不是各页签各自变色; 默认样式里的选中底色与阴影在这里清掉。
// 变体前缀与 TabsTrigger 默认样式一致, tailwind-merge 才会用它替换。
const SEGMENT_SLIDING =
    'group-data-[variant=default]/tabs-list:data-[state=active]:bg-transparent dark:group-data-[variant=default]/tabs-list:data-[state=active]:bg-transparent ' +
    'dark:group-data-[variant=default]/tabs-list:data-[state=active]:border-transparent group-data-[variant=default]/tabs-list:data-[state=active]:shadow-none ' +
    'data-[state=active]:text-primary-foreground';
// 切到的面板淡入并上浮一点(与侧栏切页同样柔和); 系统要求减少动效时不做。
const PANEL_ENTER = 'data-[state=active]:animate-in data-[state=active]:fade-in-0 data-[state=active]:slide-in-from-bottom-1 data-[state=active]:duration-300 motion-reduce:animate-none';

export function Egress() {
    const t = useTranslations('persona');
    const status = useEgressStatus();
    const accountDetails = useAccountList();
    const profiles = useEgressProfiles();
    const now = useNow({ updateInterval: 5000 });
    const [tab, setTab] = useState('accounts');
    const accounts = status.data?.accounts ?? [];
    const transports = status.data?.transports ?? [];
    const plain = status.data?.plain ?? [];
    const remarks = useMemo(() => new Map((accountDetails.data ?? []).map((account) => [account.id, account.remark])), [accountDetails.data]);
    const recordCount = Math.min(100, transports.reduce((sum, transport) => sum + (transport.status.recent?.length ?? 0), 0));
    const tabs = [
        { value: 'accounts', label: t('account'), count: accounts.length, help: [t('identityHint'), t('exitCacheHelp'), t('tlsHelp')] },
        { value: 'plain', label: t('plainChannels'), count: plain.length, help: [t('plainChannelsHelp')] },
        { value: 'records', label: t('requestRecords'), count: recordCount, help: [t('requestRecordsHelp')] },
        { value: 'transports', label: t('transportGenerations'), count: transports.length, help: [t('transportHelp')] },
        { value: 'profiles', label: t('profilesTab'), count: profiles.data?.length ?? 0 },
    ];
    // 体检全部通过时只在标题旁放一枚小标签, 有问题才展开整块体检。
    const calm = status.data?.checks.every((check) => check.level === 'ok') ?? false;
    // 站点组与组内账号都按伪装程度排: 伪装且防关联(Any)最上, 伪装其次(AG), 不伪装在下, 没绑渠道的垫底; 同档按名称。
    // 组按站方主体(注册域)归并: 每号一个子域入口的站, 各号仍在一组, 与共享出口体检的口径一致。
    const bySite = useMemo(() => {
        const groups = new Map<string, { accounts: EgressAccount[]; hosts: Set<string> }>();
        for (const account of accounts) {
            const site = account.site_key || account.site || t('unknownSite');
            const group = groups.get(site) ?? { accounts: [], hosts: new Set<string>() };
            group.accounts.push(account);
            if (account.site) group.hosts.add(account.site);
            groups.set(site, group);
        }
        const byTier = (a: EgressAccount, b: EgressAccount) => accountTier(a) - accountTier(b) || a.name.localeCompare(b.name);
        const best = (list: EgressAccount[]) => Math.min(...list.map(accountTier));
        return [...groups]
            .map(([site, group]) => [site, [...group.accounts].sort(byTier), [...group.hosts].sort()] as const)
            .sort(([siteA, listA], [siteB, listB]) => best(listA) - best(listB) || siteA.localeCompare(siteB));
    }, [accounts, t]);
    // 手动排过的站方组按本机记录走, 没进过记录的新站按上面的排法追加到末尾。
    const [siteOrder, setSiteOrder] = useState<string[]>(readSiteOrder);
    const orderedSites = useMemo(() => {
        const byKey = new Map(bySite.map((entry) => [entry[0], entry]));
        const result: typeof bySite = [];
        const seen = new Set<string>();
        for (const site of siteOrder) {
            const entry = byKey.get(site);
            if (entry && !seen.has(site)) {
                seen.add(site);
                result.push(entry);
            }
        }
        for (const entry of bySite) {
            if (!seen.has(entry[0])) result.push(entry);
        }
        return result;
    }, [bySite, siteOrder]);
    const handleSiteDragEnd = useCallback(({ active, over }: DragEndEvent) => {
        if (!over || active.id === over.id) return;
        const ids = orderedSites.map(([site]) => site);
        const from = ids.indexOf(String(active.id));
        const to = ids.indexOf(String(over.id));
        if (from < 0 || to < 0) return;
        const next = moveItem(ids, from, to);
        setSiteOrder(next);
        writeSiteOrder(next);
    }, [orderedSites]);
    return <div className="h-full min-w-0 select-text space-y-4 overflow-y-auto overscroll-contain pb-28 md:pb-6">
        <header className="flex items-center gap-2">
            <h2 className="text-lg font-semibold">{t('egressPage')}</h2>
            <InfoTip title={t('egressPage')} help={[t('statusHelp')]} />
            {calm && <span className="inline-flex items-center gap-1 rounded-full border border-emerald-500/30 bg-emerald-500/10 px-2.5 py-0.5 text-xs font-medium text-emerald-600 dark:text-emerald-400">
                <CheckCircle2 className="size-3.5 shrink-0" aria-hidden="true" />
                {t('checksPassed')}
            </span>}
        </header>
        {status.error && <p role="alert" className="break-words text-sm text-destructive">{status.error.message}</p>}
        {status.isPending && <p className="text-sm text-muted-foreground">{t('loading')}</p>}
        {status.data && <>
            <EgressSummary status={status.data} />
            {!calm && <HealthChecks checks={status.data.checks} worst={status.data.worst} />}
        </>}
        <Tabs value={tab} onValueChange={setTab} className="min-w-0 gap-4">
            {/* 分段切换(仿 Sub2API 账号仪表盘): 按内容宽度靠左, 不再整行等分成五格——等分的格子和下面各列对不上, 反而显得乱。
                悬停说明挂在外层 span 上: Tooltip 的 asChild 会把自己的 data-state(closed) 盖到页签上, 页签就丢了 active 状态与选中样式。 */}
            <TabsList aria-label={t('egressPage')} className="flex h-auto w-fit max-w-full justify-start gap-1 overflow-x-auto rounded-xl border border-border/60 bg-muted/60 p-1 group-data-[orientation=horizontal]/tabs:h-auto">
                {tabs.map((item) => {
                    const trigger = <TabsTrigger key={item.value} value={item.value} className={cn('group/tab relative h-auto flex-none gap-1.5 rounded-lg px-3.5 py-1.5 text-sm text-muted-foreground', SEGMENT_SLIDING)}>
                        {tab === item.value && <motion.span layoutId="egress-tab-active" aria-hidden="true" className="absolute inset-0 rounded-lg bg-primary shadow-md shadow-primary/30" transition={{ type: 'spring', bounce: 0.15, duration: 0.4 }} />}
                        <span className="relative whitespace-nowrap">{item.label}</span>
                        <span className="relative rounded-full bg-foreground/[0.06] px-1.5 text-xs font-normal tabular-nums text-muted-foreground group-data-[state=active]/tab:bg-primary-foreground/20 group-data-[state=active]/tab:text-primary-foreground">{item.count}</span>
                    </TabsTrigger>;
                    return item.help
                        ? <Tooltip key={item.value}><TooltipTrigger asChild><span className="inline-flex">{trigger}</span></TooltipTrigger><TooltipContent side="top" sideOffset={8} className="max-w-[min(28rem,calc(100vw-2rem))] space-y-2">{item.help.map((text) => <p key={text}>{text}</p>)}</TooltipContent></Tooltip>
                        : trigger;
                })}
            </TabsList>
            {/* 面板保持挂载, 以便切换页签后手动测量仍能继续并显示结果。 */}
            <TabsContent value="accounts" forceMount className={cn('min-w-0 data-[state=inactive]:hidden', PANEL_ENTER)}>
                <section className="min-w-0 space-y-3">
                    {status.data && (accounts.length === 0
                        ? <p className="px-1 text-sm text-muted-foreground">{t('noAccounts')}</p>
                        : <SortableDndContext onDragEnd={handleSiteDragEnd}>
                            <SortableContext items={orderedSites.map(([site]) => site)} strategy={rectSortingStrategy}>
                                <div className="space-y-3">
                                    {orderedSites.map(([site, siteAccounts, hosts]) => <SortableSite key={site} site={site} hosts={hosts}>
                                        <SortableAccountList siteKey={site} accounts={siteAccounts} now={now} remarks={remarks} remarkError={accountDetails.error?.message} />
                                    </SortableSite>)}
                                </div>
                            </SortableContext>
                        </SortableDndContext>)}
                </section>
            </TabsContent>
            <TabsContent value="plain" forceMount className={cn('min-w-0 data-[state=inactive]:hidden', PANEL_ENTER)}>
                {status.data && <PlainChannels plain={plain} stacks={status.data.stacks} />}
            </TabsContent>
            <TabsContent value="records" forceMount className={cn('min-w-0 data-[state=inactive]:hidden', PANEL_ENTER)}>
                {status.data && <RequestRecords transports={transports} accounts={accounts} />}
            </TabsContent>
            <TabsContent value="transports" forceMount className={cn('min-w-0 data-[state=inactive]:hidden', PANEL_ENTER)}>
                {status.data && <TransportGenerations transports={transports} />}
            </TabsContent>
            <TabsContent value="profiles" forceMount className={cn('min-w-0 space-y-2 data-[state=inactive]:hidden', PANEL_ENTER)}>
                {profiles.error && <p role="alert" className="break-words text-sm text-destructive">{profiles.error.message}</p>}
                {profiles.isPending && <p className="text-sm text-muted-foreground">{t('loading')}</p>}
                {profiles.data && <Profiles profiles={profiles.data} />}
            </TabsContent>
        </Tabs>
    </div>;
}