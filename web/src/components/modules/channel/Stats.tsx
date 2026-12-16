import { useEffect, useMemo, useRef, useState } from 'react';
import {
    Activity,
    Check,
    CheckCircle2,
    Clock,
    Copy,
    Database,
    DollarSign,
    Download,
    Eye,
    EyeOff,
    FileText,
    MessageSquare,
    Pencil,
    Share2,
    Trash2,
    X,
    Zap,
} from 'lucide-react';
import { snapdom } from '@zumer/snapdom';
import { toast } from 'sonner';
import { useTranslations } from 'use-intl';
import { type ChannelStatsFormatted, useDeleteChannel } from '@/api/channel';
import { type StatsMetricsFormatted } from '@/api/stats';
import { compactCount, compactTime } from '@/lib/utils';
import { IconButton } from '@/components/common/IconButton';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { useMorphingDialog } from '@/components/ui/morphing-dialog';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { CapacityBadge } from './Health';

type FormattedMetric = StatsMetricsFormatted['request_count'];

// 模型统计的排序维度
type ModelSortKey = 'cost' | 'count' | 'tokens';

const ICON_ACTION_CLASS = 'size-9 shrink-0 rounded-xl border border-border bg-card hover:bg-muted focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring';

// 成功率百分比, 无请求时按 0 处理
const successRate = (success: number, failed: number) => {
    const total = success + failed;
    return total > 0 ? (success / total) * 100 : 0;
};

// MetricValue 统一渲染数值与单位；无计时样本时明确留空，不把缺失数据当作零。
// kind 为 count / time 时取三位有效数字：千以下计数与一秒以下耗时为整数，与渠道行同一写法。
function MetricValue({ metric, kind }: { metric: FormattedMetric | null; kind?: 'count' | 'time' }) {
    if (metric === null) return <span>—</span>;
    const { value, unit } = kind === 'count' ? compactCount(metric.raw) : kind === 'time' ? compactTime(metric.raw) : metric.formatted;
    return (
        <span className="whitespace-nowrap">
            {value}
            {unit && (
                <span className="ml-0.5 text-xs font-normal text-muted-foreground">{unit}</span>
            )}
        </span>
    );
}

// countText 把计数写成一段文字：三位有效数字，千以下为整数，千以上带 K/M/B。
const countText = (metric: FormattedMetric) => {
    const { value, unit } = compactCount(metric.raw);
    return `${value}${unit}`;
};

// ChannelStats 展示单个渠道的汇总指标与模型清单, 布局随容器宽度自适应, 并可导出为分享图
// 自上而下分三段: 名称与操作、六项 KPI、模型列表; 只有模型列表在弹窗固定高度内滚动。
// 渠道的编辑与删除入口也在此: 卡片只负责打开弹窗, 需要看清指标后才动手的操作都收在头部。
export function ChannelStats({ channel, onEdit }: {
    channel: ChannelStatsFormatted;
    onEdit: () => void; // 切换同一弹窗到编辑表单。
}) {
    const t = useTranslations('channel.stats');
    const tCommon = useTranslations('common');
    const tToolbar = useTranslations('toolbar');
    const tRank = useTranslations('home.rank');
    const { setIsOpen } = useMorphingDialog();
    const deleteChannel = useDeleteChannel();
    const [modelSort, setModelSort] = useState<ModelSortKey>('cost');
    // 隐藏渠道名称, 分享图也跟随此状态
    const [isNameHidden, setIsNameHidden] = useState(false);
    // 删除需二次确认, 确认态下换成取消与确认两个键
    const [isConfirmingDelete, setIsConfirmingDelete] = useState(false);
    const [isSharing, setIsSharing] = useState(false);
    // 分享图预览, url 用于展示, blob 用于复制和下载
    const [preview, setPreview] = useState<{ url: string; blob: Blob } | null>(null);
    // 分享截图的源节点
    const contentRef = useRef<HTMLDivElement>(null);
    const metrics = channel.formatted;

    // 预览关闭或组件卸载时释放临时对象 URL
    useEffect(() => () => {
        if (preview) URL.revokeObjectURL(preview.url);
    }, [preview]);

    // 六项 KPI 固定为紧凑的两/三列；计时均值只统计确有计时数据的成功请求。
    const timingSamples = t('timingSamples', { count: metrics.timed_requests.raw });
    const summary: { icon: React.ReactNode; label: string; value: React.ReactNode; sub: React.ReactNode }[] = [
        {
            icon: <Activity className="size-3.5 shrink-0 text-chart-1" />,
            label: t('totalRequests'),
            value: <MetricValue metric={metrics.request_count} kind="count" />,
            sub: (
                <>
                    <span className="text-emerald-600 dark:text-emerald-400">{countText(metrics.request_success)}</span>
                    <span className="text-muted-foreground/40">/</span>
                    <span className="text-destructive">{countText(metrics.request_failed)}</span>
                    <span className="text-muted-foreground/40">·</span>
                    <span>{successRate(metrics.request_success.raw, metrics.request_failed.raw).toFixed(1)}%</span>
                </>
            ),
        },
        {
            icon: <FileText className="size-3.5 shrink-0 text-chart-3" />,
            label: t('totalToken'),
            value: <MetricValue metric={metrics.total_token} kind="count" />,
            sub: (
                <>
                    <span>↓ {countText(metrics.input_token)}</span>
                    <span>↑ {countText(metrics.output_token)}</span>
                </>
            ),
        },
        {
            icon: <DollarSign className="size-3.5 shrink-0 text-chart-5" />,
            label: t('totalCost'),
            value: <MetricValue metric={metrics.total_cost} />,
            sub: (
                <>
                    <span>↓ {metrics.input_cost.formatted.value}{metrics.input_cost.formatted.unit}</span>
                    <span>↑ {metrics.output_cost.formatted.value}{metrics.output_cost.formatted.unit}</span>
                </>
            ),
        },
        {
            icon: <Database className="size-3.5 shrink-0 text-emerald-600 dark:text-emerald-400" />,
            label: tRank('cacheRate'),
            value: <MetricValue metric={metrics.cache_rate} />,
            sub: t('cacheBreakdown', {
                cached: countText(metrics.cached_token),
                input: countText(metrics.input_token),
            }),
        },
        {
            icon: <Zap className="size-3.5 shrink-0 text-amber-600 dark:text-amber-400" />,
            label: t('avgFirstToken'),
            value: <MetricValue metric={metrics.avg_first_token} kind="time" />,
            sub: timingSamples,
        },
        {
            icon: <Clock className="size-3.5 shrink-0 text-primary" />,
            label: t('avgTotalTime'),
            value: <MetricValue metric={metrics.avg_total_time} kind="time" />,
            sub: timingSamples,
        },
    ];

    // 模型级统计: 按当前维度排序并计算占比, 各项格式化已由查询层完成
    const modelStats = useMemo(() => {
        const items = channel.models.map((channelModel) => {
            const { formatted } = channelModel;
            return {
                id: channelModel.model_id,
                name: channelModel.model_name,
                weight: modelSort === 'cost'
                    ? formatted.total_cost.raw
                    : modelSort === 'tokens' ? formatted.total_token.raw : formatted.request_count.raw,
                rate: successRate(formatted.request_success.raw, formatted.request_failed.raw),
                count: formatted.request_count,
                tokens: formatted.total_token,
                cost: formatted.total_cost,
                cacheRate: formatted.cache_rate,
                avgFirstToken: formatted.avg_first_token,
            };
        });

        const total = items.reduce((sum, item) => sum + item.weight, 0);
        return items
            .sort((a, b) => b.weight - a.weight || a.name.localeCompare(b.name))
            .map((item) => ({ ...item, share: total > 0 ? (item.weight / total) * 100 : 0 }));
    }, [channel.models, modelSort]);

    const sortOptions: { key: ModelSortKey; label: string }[] = [
        { key: 'cost', label: t('sortByCost') },
        { key: 'count', label: t('sortByCount') },
        { key: 'tokens', label: t('sortByTokens') },
    ];

    // 把统计区克隆进屏外的固定宽度卡片再截图, 容器查询使分享图不受当前屏幕宽度影响
    const handleShare = async () => {
        if (!contentRef.current) return;

        const stage = document.createElement('div');
        stage.className = 'rounded-3xl bg-card px-4 py-2 text-card-foreground';
        // 宽度与桌面端弹窗卡片一致, 定位到屏外避免闪动
        Object.assign(stage.style, { position: 'fixed', top: '0', left: '-10000px', width: '768px' });
        stage.appendChild(contentRef.current.cloneNode(true));
        document.body.appendChild(stage);

        setIsSharing(true);
        try {
            const blob = await snapdom.toBlob(stage, {
                type: 'png',
                scale: 2,
                embedFonts: true,
                exclude: ['[data-share-exclude]'],
                excludeMode: 'remove',
            });
            setPreview({ url: URL.createObjectURL(blob), blob });
        } catch (error) {
            toast.error(error instanceof Error ? error.message : String(error));
        } finally {
            stage.remove();
            setIsSharing(false);
        }
    };

    const handleCopyImage = async () => {
        if (!preview) return;
        try {
            await navigator.clipboard.write([new ClipboardItem({ 'image/png': preview.blob })]);
            toast.success(tCommon('copy.success'));
        } catch {
            toast.error(tCommon('copy.failed'));
        }
    };

    const handleDownloadImage = () => {
        if (!preview) return;
        const link = document.createElement('a');
        link.href = preview.url;
        link.download = `channel-${channel.channel_id}.png`;
        link.click();
    };
    return (
        <>
            {/* 头部与 KPI 固定占位, 模型列表吃掉剩余高度并在其中滚动; 分享容器未设高度, 列表按内容自然展开。
                窄屏上三段都按内容排布, 整块放不下时交给根节点滚动, 弹窗高度不随内容增长。 */}
            <div ref={contentRef} className="@container/stats flex h-full min-h-0 cursor-default flex-col gap-2 overflow-y-auto overscroll-contain">
                {/* 头部: 名称与启停状态在左, 操作在右; 编辑是主操作, 其余是同尺寸的图标按钮。 */}
                <header className="flex shrink-0 flex-col gap-1.5 @lg/stats:flex-row @lg/stats:items-center @lg/stats:justify-between">
                    <div className="flex min-w-0 items-center gap-2">
                        <Tooltip>
                            <TooltipTrigger asChild>
                                <h3 tabIndex={isNameHidden ? undefined : 0} className={`min-w-0 truncate text-base font-semibold text-card-foreground ${isNameHidden ? 'select-none blur-[3px]' : ''}`}>
                                    {channel.channel_name}
                                </h3>
                            </TooltipTrigger>
                            {/* 隐藏名称时不显示完整名称, 否则模糊形同虚设。 */}
                            {!isNameHidden && (
                                <TooltipContent side="top" sideOffset={8} className="max-w-xs break-all">
                                    {channel.channel_name}
                                </TooltipContent>
                            )}
                        </Tooltip>
                        <Badge variant="outline" className={channel.enabled
                            ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-600 dark:text-emerald-400'
                            : 'border-amber-500/30 bg-amber-500/10 text-amber-600 dark:text-amber-400'}>
                            <span aria-hidden="true" className="size-1.5 rounded-full bg-current" />
                            {t(channel.enabled ? 'enabled' : 'disabled')}
                        </Badge>
                    </div>

                    <div data-share-exclude className="flex shrink-0 items-center justify-end gap-1.5">
                        <IconButton
                            onClick={() => setIsNameHidden(!isNameHidden)}
                            aria-pressed={isNameHidden}
                            aria-label={tToolbar('hideChannelName')}
                            tip={tToolbar('hideChannelName')}
                            className={ICON_ACTION_CLASS}
                        >
                            {isNameHidden ? <EyeOff className="size-4" /> : <Eye className="size-4" />}
                        </IconButton>
                        <IconButton
                            onClick={handleShare}
                            disabled={isSharing}
                            aria-label={tToolbar('share')}
                            tip={tToolbar('share')}
                            className={ICON_ACTION_CLASS}
                        >
                            <Share2 className="size-4" />
                        </IconButton>
                        {isConfirmingDelete ? (
                            <>
                                <IconButton
                                    onClick={() => setIsConfirmingDelete(false)}
                                    aria-label={t('cancel')}
                                    tip={t('cancel')}
                                    className={ICON_ACTION_CLASS}
                                >
                                    <X className="size-4" />
                                </IconButton>
                                {/* 删除成功后该渠道已不存在, 连带关掉弹窗 */}
                                <IconButton
                                    onClick={() => deleteChannel.mutate(channel.channel_id, {
                                        onSuccess: () => setIsOpen(false),
                                    })}
                                    disabled={deleteChannel.isPending}
                                    aria-label={t('confirmDelete')}
                                    tip={t('confirmDelete')}
                                    className={`${ICON_ACTION_CLASS} border-destructive/30 text-destructive hover:bg-destructive/10 hover:text-destructive`}
                                >
                                    <Check className="size-4" />
                                </IconButton>
                            </>
                        ) : (
                            <>
                                <Button type="button" onClick={onEdit} aria-label={t('edit')} className="rounded-xl">
                                    <Pencil className="size-4" />
                                    {t('edit')}
                                </Button>
                                <IconButton
                                    onClick={() => setIsConfirmingDelete(true)}
                                    aria-label={t('delete')}
                                    tip={t('delete')}
                                    className={`${ICON_ACTION_CLASS} text-destructive hover:bg-destructive/10 hover:text-destructive`}
                                >
                                    <Trash2 className="size-4" />
                                </IconButton>
                            </>
                        )}
                    </div>
                </header>

                {/* KPI 条: 六项等宽平铺, 窄屏两列, 常规弹窗宽度三列。 */}
                <dl className="grid shrink-0 grid-cols-2 gap-2 @xl/stats:grid-cols-3">
                    {summary.map(({ icon, label, value, sub }) => (
                        <div key={label} className="min-w-0 rounded-2xl border border-border bg-card px-2.5 py-2">
                            <dt className="flex items-center gap-1.5 text-xs leading-4 text-muted-foreground">
                                {icon}
                                <span title={label} className="truncate">{label}</span>
                            </dt>
                            <dd className="mt-1">
                                <span className="block text-xl font-bold leading-6 tabular-nums text-card-foreground">{value}</span>
                                {typeof sub === 'string' ? (
                                    <span title={sub} className="mt-0.5 block truncate text-[11px] leading-4 text-muted-foreground">{sub}</span>
                                ) : (
                                    <span className="mt-0.5 flex items-center gap-x-1.5 overflow-hidden whitespace-nowrap text-[11px] leading-4 tabular-nums text-muted-foreground">
                                        {sub}
                                    </span>
                                )}
                            </dd>
                        </div>
                    ))}
                </dl>

                {/* 凭据运行态: 每把 key 的在途数与启停; 被额度规则停用的那把带原因与时刻, 与人工停用区分开。
                    凭据少时这一块只有一两行, 故固定高度按内容走, 不参与弹窗里的弹性排布。 */}
                {channel.keys.length > 0 && (
                    <section className="flex shrink-0 flex-col gap-1.5">
                        <h4 className="flex items-center gap-2 text-sm font-semibold text-card-foreground">
                            {t('keys')}
                            <span className="rounded-full bg-muted px-2 py-0.5 text-[11px] font-medium tabular-nums text-muted-foreground">{channel.keys.length}</span>
                        </h4>
                        <ul className="divide-y divide-border rounded-2xl border border-border bg-card">
                            {channel.keys.map((key) => (
                                <li key={key.name} className="flex min-w-0 items-center gap-2 px-3 py-1.5 text-xs leading-4">
                                    <span title={key.name} className="min-w-0 flex-1 truncate font-medium text-card-foreground">{key.name}</span>
                                    <CapacityBadge inFlight={key.in_flight} hint={t('keyInFlight', { count: key.in_flight })} />
                                    {key.auto_disabled_reason ? (
                                        <Tooltip>
                                            <TooltipTrigger asChild>
                                                <span className="shrink-0 cursor-help font-medium text-destructive">{t('keyAutoDisabled')}</span>
                                            </TooltipTrigger>
                                            <TooltipContent side="top" sideOffset={8} className="max-w-xs space-y-0.5">
                                                {key.auto_disabled_at && (
                                                    <span className="block tabular-nums">{new Date(key.auto_disabled_at).toLocaleString()}</span>
                                                )}
                                                <span className="block break-all">{key.auto_disabled_reason}</span>
                                            </TooltipContent>
                                        </Tooltip>
                                    ) : (
                                        <span className={`shrink-0 font-medium ${key.enabled ? 'text-emerald-600 dark:text-emerald-400' : 'text-muted-foreground'}`}>
                                            {t(key.enabled ? 'enabled' : 'disabled')}
                                        </span>
                                    )}
                                </li>
                            ))}
                        </ul>
                    </section>
                )}

                {/* 模型统计: 宽屏下占满剩余高度并由列表自己滚动; 窄屏按内容排布, 整块随根节点滚动。 */}
                <section className="flex flex-col gap-2 @2xl/stats:min-h-0 @2xl/stats:flex-1">
                    <div className="flex min-h-7 shrink-0 items-center justify-between gap-2">
                        <h4 className="flex items-center gap-2 text-sm font-semibold text-card-foreground">
                            {t('models')}
                            <span className="rounded-full bg-muted px-2 py-0.5 text-[11px] font-medium tabular-nums text-muted-foreground">{channel.models.length}</span>
                        </h4>
                        <div className="flex shrink-0 items-center gap-0.5 rounded-xl bg-muted p-0.5 text-xs">
                            {sortOptions.map(({ key, label }) => (
                                <button
                                    key={key}
                                    type="button"
                                    onClick={() => setModelSort(key)}
                                    aria-pressed={modelSort === key}
                                    className={`rounded-lg px-2.5 py-1 transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring ${modelSort === key
                                        ? 'bg-card font-medium text-card-foreground shadow-sm'
                                        : 'text-muted-foreground hover:text-foreground'}`}
                                >
                                    {label}
                                </button>
                            ))}
                        </div>
                    </div>

                    {modelStats.length === 0 ? (
                        <div className="flex items-center justify-center rounded-2xl border border-border bg-card px-4 py-8 text-center text-xs text-muted-foreground">
                            {t('noModels')}
                        </div>
                    ) : (
                        // 弹窗里列出全部模型; 分享图没有滚动, 只保留前五, 模型多时图不会无限拉长。
                        <ul className="min-h-24 divide-y divide-border rounded-2xl border border-border bg-card @2xl/stats:flex-1 @2xl/stats:overflow-y-auto @2xl/stats:overscroll-contain">
                            {modelStats.map((model, index) => (
                                <li
                                    key={model.id}
                                    data-share-exclude={index >= 5 ? '' : undefined}
                                    className="grid min-w-0 gap-1.5 px-3 py-2 @2xl/stats:grid-cols-[minmax(0,1fr)_22rem] @2xl/stats:items-center @2xl/stats:gap-4 @2xl/stats:py-2.5"
                                >
                                    <div className="min-w-0 space-y-1">
                                        <span title={model.name} className="block truncate text-sm font-medium text-card-foreground">{model.name}</span>
                                        <div className="flex items-center gap-2">
                                            <div className="h-1.5 flex-1 overflow-hidden rounded-full bg-muted">
                                                <div className="h-full rounded-full bg-primary" style={{ width: `${model.share}%` }} />
                                            </div>
                                            <span className="w-8 shrink-0 text-right text-[10px] leading-3 tabular-nums text-muted-foreground">
                                                {model.share.toFixed(0)}%
                                            </span>
                                        </div>
                                    </div>

                                    <div className="grid min-w-0 grid-cols-3 gap-x-2 gap-y-1 text-xs leading-4 tabular-nums">
                                        <div title={t('totalRequests')} className="flex min-w-0 items-center gap-1">
                                            <MessageSquare className="size-3.5 shrink-0 text-chart-1" />
                                            <MetricValue metric={model.count} kind="count" />
                                        </div>
                                        <div title={tRank('successRate')} className="flex min-w-0 items-center gap-1">
                                            <CheckCircle2 className="size-3.5 shrink-0 text-emerald-600 dark:text-emerald-400" />
                                            <span>{model.rate.toFixed(0)}%</span>
                                        </div>
                                        <div title={t('totalToken')} className="flex min-w-0 items-center gap-1">
                                            <FileText className="size-3.5 shrink-0 text-chart-3" />
                                            <MetricValue metric={model.tokens} kind="count" />
                                        </div>
                                        <div title={t('totalCost')} className="flex min-w-0 items-center gap-1">
                                            <DollarSign className="size-3.5 shrink-0 text-chart-5" />
                                            <MetricValue metric={model.cost} />
                                        </div>
                                        <div title={tRank('cacheRate')} className="flex min-w-0 items-center gap-1">
                                            <Database className="size-3.5 shrink-0 text-emerald-600 dark:text-emerald-400" />
                                            <MetricValue metric={model.cacheRate} />
                                        </div>
                                        <div title={t('avgFirstToken')} className="flex min-w-0 items-center gap-1">
                                            <Zap className="size-3.5 shrink-0 text-amber-600 dark:text-amber-400" />
                                            <MetricValue metric={model.avgFirstToken} kind="time" />
                                        </div>
                                    </div>
                                </li>
                            ))}
                        </ul>
                    )}
                </section>
            </div>

            {/* 分享图预览: 覆盖整张弹窗卡片; 放在滚动容器之外, 滚动名单时不会跟着移动 */}
            {preview && (
                <div className="absolute inset-0 z-30 flex flex-col items-center justify-center gap-3 rounded-3xl bg-card/95 p-4 backdrop-blur-sm">
                    <img
                        src={preview.url}
                        alt=""
                        className="max-h-[70vh] min-h-0 w-auto max-w-full rounded-2xl border border-border object-contain"
                    />
                    <div className="flex shrink-0 items-center gap-2">
                        <button type="button" onClick={handleCopyImage} className="flex size-10 items-center justify-center rounded-xl border border-border bg-card text-muted-foreground transition-colors hover:text-foreground active:scale-95">
                            <Copy className="size-4" />
                        </button>
                        <button type="button" onClick={handleDownloadImage} className="flex size-10 items-center justify-center rounded-xl border border-border bg-card text-muted-foreground transition-colors hover:text-foreground active:scale-95">
                            <Download className="size-4" />
                        </button>
                        <button type="button" onClick={() => setPreview(null)} className="flex size-10 items-center justify-center rounded-xl border border-border bg-card text-muted-foreground transition-colors hover:text-foreground active:scale-95">
                            <X className="size-4" />
                        </button>
                    </div>
                </div>
            )}
        </>
    );
}
