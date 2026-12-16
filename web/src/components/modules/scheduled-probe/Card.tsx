import { Candy, ExternalLink, HeartPulse, X } from 'lucide-react';
import { useTranslations } from 'use-intl';
import { toast } from 'sonner';
import { format } from 'date-fns';
import { SortableHandle, type SortableRow } from '@/components/common/sortable';
import {
    useProbeGrantIQNow,
    useProbeGrantNow,
    useSetScheduledProbeCredential,
    type ScheduledProbeRow,
} from '@/api/scheduled-probe';
import type { Group } from '@/api/group';
import type { LLMInfo } from '@/api/model';
import { IconButton } from '@/components/common/IconButton';
import { ResultIconButton, describeIQ, describeProbe } from '@/components/common/ProbeButtons';
import { Badge } from '@/components/ui/badge';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { useAppStore } from '@/stores/app';
import { usePageActionsStore } from '@/components/common/PageActions';
import { preloadPage } from '@/lib/page-preload';
import { cn, CARD_LIFT, formatSeconds } from '@/lib/utils';
import { describeProbedAt } from './format';
import { describeCollection, describeHealth, formatPrice, formatRate, groupsOf, HEALTH_CLASSES, latestPoint, STRIP_SLOTS } from './status';

export function ChannelCard({ row, probeId, now, groups, models, enabled, inWindow, sortable }: {
    row: ScheduledProbeRow;
    probeId: number;
    now: number;
    groups: Group[];
    models: LLMInfo[];
    enabled: boolean;
    inWindow: boolean;
    sortable?: SortableRow;
}) {
    const t = useTranslations('scheduledProbe');
    const setCurrentPage = useAppStore((state) => state.setCurrentPage);
    const setSearchTerm = usePageActionsStore((state) => state.setSearchTerm);
    const setChannelFilter = usePageActionsStore((state) => state.setChannelFilter);
    const probeGrant = useProbeGrantNow();
    const probeIQGrant = useProbeGrantIQNow();
    const setCredential = useSetScheduledProbeCredential();
    const channelName = row.channel_name || `#${row.channel_id}`;
    const keyName = row.key_name || `#${row.grant_id}`;
    const health = describeHealth(row, now);
    const tone = HEALTH_CLASSES[health];
    const price = models.find((model) => model.name.toLowerCase() === row.model_name.toLowerCase());
    const collection = describeCollection(enabled, inWindow, row);
    const latest = latestPoint(row);
    const chips = groupsOf(groups, row.grant_id);
    const points = row.history.points.slice(-STRIP_SLOTS);
    const emptyCells = STRIP_SLOTS - points.length;
    const collectionText = collection.kind === 'failed'
        ? t('card.collection.failed', { message: collection.message || t('probeUnknownError') })
        : t(`card.collection.${collection.kind}`);

    const handleProbe = () => probeGrant.mutate(row.grant_id, {
        onSuccess: () => toast.success(t('toast.probeDone')),
        onError: (error) => toast.error(error.message),
    });
    const handleProbeIQ = () => probeIQGrant.mutate(row.grant_id, {
        onSuccess: (verdict) => {
            if (!verdict.iq) {
                toast.error(t('toast.iqFailed', { message: verdict.message || t('probeUnknownError') }));
                return;
            }
            const conclusion = describeIQ(verdict.iq, t);
            if (verdict.iq.correct) toast.success(conclusion);
            else toast.warning(conclusion);
        },
        onError: (error) => toast.error(error.message),
    });
    const handleRemove = () => setCredential.mutate(
        { id: probeId, channelId: row.channel_id, modelName: row.model_name, keyName: row.key_name, excluded: true },
        {
            onSuccess: () => toast.success(t('toast.credentialRemoved')),
            onError: (error) => toast.error(error.message),
        },
    );

    return (
        <article data-monitor-card data-grant-id={row.grant_id} className={cn('flex h-full min-w-0 flex-col rounded-2xl border border-border border-l-4 bg-card p-3.5 text-card-foreground', CARD_LIFT, tone.edge)}>
            {/* 抬头不再重复渠道名: 任务名(用户自己起的, 如「百倍」)已经是版块标题, 卡上再写一遍渠道名就是两行同一个词。
                这里只写这张卡独有的信息 —— 模型与凭据; 渠道名收进右侧跳转按钮的提示里。 */}
            <header className="flex items-start gap-2">
                <div className="min-w-0 flex-1">
                    <div className="flex min-w-0 items-center gap-1">
                        <h3 className="min-w-0 truncate text-sm font-semibold" title={`${row.model_name} / ${keyName}`}>
                            {row.model_name}<span className="font-normal text-muted-foreground"> · {keyName}</span>
                        </h3>
                        {(!row.channel_enabled || !row.key_enabled) && (
                            <Tooltip>
                                <TooltipTrigger asChild>
                                    <Badge variant="outline" className="shrink-0 px-1.5 py-0 text-[11px] font-normal text-muted-foreground">
                                        {t(row.channel_enabled ? 'card.switch.keyOff' : 'card.switch.channelOff')}
                                    </Badge>
                                </TooltipTrigger>
                                <TooltipContent className="max-w-xs">{t('card.switch.hint')}</TooltipContent>
                            </Tooltip>
                        )}
                        <IconButton tip={t('card.meta.openChannel', { name: channelName })} aria-label={t('card.meta.openChannel', { name: channelName })} className="size-6 shrink-0" onClick={() => {
                            setSearchTerm('channel', channelName);
                            setChannelFilter('all');
                            preloadPage('channel');
                            setCurrentPage('channel');
                        }}>
                            <ExternalLink className="size-3.5" />
                        </IconButton>
                    </div>
                </div>
                <Tooltip>
                    <TooltipTrigger asChild>
                        <Badge variant="outline" className={cn('mt-0.5 gap-1.5', tone.badge)}>
                            <span className={cn('size-1.5 rounded-full', tone.dot)} />{t(`card.health.${health}`)}
                        </Badge>
                    </TooltipTrigger>
                    <TooltipContent className="max-w-xs">{t(`card.health.${health}Hint`)}</TooltipContent>
                </Tooltip>
            </header>

            <div className="mt-2 flex flex-wrap gap-x-3 gap-y-1 text-xs text-muted-foreground" title={price ? t('card.price.perMillion') : t('card.price.unknownHint')}>
                {([
                    ['input', price?.input], ['output', price?.output], ['cache', price?.cache_read || undefined],
                ] as const).map(([label, value]) => (
                    <span key={label} className="whitespace-nowrap">{t(`card.price.${label}`)} <strong className="font-semibold tabular-nums text-card-foreground">{formatPrice(value)}</strong></span>
                ))}
            </div>

            <dl className="mt-3 grid grid-cols-2 gap-3 border-t border-border/70 pt-3">
                <Tooltip>
                    <TooltipTrigger asChild>
                        <div>
                            <dt className="text-xs text-muted-foreground">{t('card.metrics.successRate')}</dt>
                            <dd className="mt-0.5 text-3xl font-bold leading-tight tracking-tight tabular-nums">{formatRate(row.history)}</dd>
                        </div>
                    </TooltipTrigger>
                    <TooltipContent>{t('card.metrics.successHint', { success: row.history.success, total: row.history.total })}</TooltipContent>
                </Tooltip>
                <Tooltip>
                    <TooltipTrigger asChild>
                        <div className="text-right">
                            <dt className="text-xs text-muted-foreground">{t('card.metrics.avgLatency')}</dt>
                            <dd className="mt-2 text-base font-semibold tabular-nums">{row.history.success > 0 ? formatSeconds(row.history.avg_latency_ms) : '—'}</dd>
                        </div>
                    </TooltipTrigger>
                    <TooltipContent className="max-w-xs">{t('card.metrics.latencyHint')}</TooltipContent>
                </Tooltip>
            </dl>

            <div data-result-strip className="mt-3 flex h-6 gap-0.5" role="group" aria-label={t('card.strip.barHint', { count: STRIP_SLOTS })}>
                {Array.from({ length: emptyCells }, (_, index) => (
                    <Tooltip key={`empty-${index}`}>
                        <TooltipTrigger asChild><span className="min-w-0 flex-1 rounded-sm bg-muted" tabIndex={0} aria-label={t('card.strip.noData')} /></TooltipTrigger>
                        <TooltipContent>{t('card.strip.noData')}</TooltipContent>
                    </Tooltip>
                ))}
                {points.map((point, index) => (
                    <Tooltip key={`${point.probed_at}-${index}`}>
                        <TooltipTrigger asChild>
                            <span className={cn('min-w-0 flex-1 cursor-help rounded-sm', point.ok ? 'bg-emerald-500' : 'bg-red-500')} tabIndex={0} aria-label={`${format(new Date(point.probed_at), 'MM/dd HH:mm:ss')} · ${point.ok ? t('probeOk', { seconds: formatSeconds(point.latency_ms) }) : t('probeFailed', { message: point.message })}`} />
                        </TooltipTrigger>
                        <TooltipContent side="top" sideOffset={8} className="max-w-sm space-y-1 break-words text-xs tabular-nums">
                            <p>{format(new Date(point.probed_at), 'MM/dd HH:mm:ss')}</p>
                            <p>{point.ok ? t('probeOk', { seconds: formatSeconds(point.latency_ms) }) : t('card.strip.failedLatency', { seconds: formatSeconds(point.latency_ms) })}</p>
                            {!point.ok && <p className="max-w-sm whitespace-pre-wrap">{point.message || t('probeUnknownError')}</p>}
                        </TooltipContent>
                    </Tooltip>
                ))}
            </div>

            <div className="mt-3 flex items-center justify-between gap-2">
                <div className="flex min-w-0 flex-wrap gap-1" aria-label={t('card.meta.groups')}>
                    {chips.length > 0 ? chips.map((chip) => (
                        <Badge key={chip.id} variant="outline" className="max-w-full gap-1.5 rounded-md px-1.5 py-0.5 text-[11px] font-normal" title={t('card.meta.groupCountHint', { count: chip.count })}>
                            <span className={cn('size-1.5 shrink-0 rounded-full', tone.dot)} />
                            <span className="truncate">{chip.name} (×{chip.count})</span>
                        </Badge>
                    )) : <span className="text-[11px] text-muted-foreground">{t('card.meta.noGroup')}</span>}
                </div>
                <div className="flex shrink-0 items-center gap-0.5">
                    <ResultIconButton icon={HeartPulse} tone={!latest ? 'idle' : latest.ok ? 'ok' : 'bad'} tip={latest ? `${describeProbe(latest, t)} · ${describeProbedAt(latest.probed_at, now, t)}` : t('probeThis')} label={t('probeThis')} pending={probeGrant.isPending} onClick={handleProbe} />
                    <ResultIconButton icon={Candy} tone={!row.iq_asked ? 'idle' : row.iq_correct ? 'ok' : 'dumb'} tip={row.iq_asked ? describeIQ({ correct: row.iq_correct, answer: row.iq_answer }, t) : t('iqThis')} label={t('iqThis')} pending={probeIQGrant.isPending} onClick={handleProbeIQ} />
                    <span className={cn('text-[11px]', !row.iq_asked ? 'text-muted-foreground' : row.iq_correct ? 'text-emerald-600 dark:text-emerald-400' : 'text-amber-600 dark:text-amber-400')}>
                        {row.iq_asked ? t(row.iq_correct ? 'iqNormal' : 'iqDumb') : t('card.health.none')}
                    </span>
                    {sortable && <SortableHandle label={t('card.meta.orderHint')} row={sortable} className="size-6" iconClassName="size-3" />}
                    <IconButton onClick={handleRemove} disabled={setCredential.isPending} tip={t('removeCredential')} aria-label={t('removeCredential')} className="size-6 hover:text-destructive"><X className="size-3" /></IconButton>
                </div>
            </div>

            {/* 采集状态与更新时间分两行: 窄卡上失败原因曾与时间挤在一行被截断。 */}
            <footer className="mt-2 flex flex-col gap-1 text-[11px] text-muted-foreground">
                <Tooltip>
                    <TooltipTrigger asChild>
                        <span className={cn('min-w-0 break-words', health === 'failed' && 'text-red-600 dark:text-red-400')}>{collectionText}</span>
                    </TooltipTrigger>
                    <TooltipContent className="max-w-sm break-words whitespace-pre-wrap">{collectionText}</TooltipContent>
                </Tooltip>
                <span className="tabular-nums" title={latest ? describeProbedAt(latest.probed_at, now, t) : undefined}>{t('card.meta.updated', { time: latest ? format(new Date(latest.probed_at), 'MM/dd HH:mm') : '—' })}</span>
            </footer>
        </article>
    );
}
