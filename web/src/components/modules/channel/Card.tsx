import {
    MorphingDialog,
    MorphingDialogTrigger,
    MorphingDialogContainer,
    MorphingDialogContent,
    MorphingDialogDescription,
} from '@/components/ui/morphing-dialog';
import { AnimatePresence, motion } from 'motion/react';
import { ArrowDown, ArrowUp } from 'lucide-react';
import { SortableHandle, type SortableRow } from '@/components/common/sortable';
import { type ChannelExit, type ChannelStatsFormatted, useEnableChannel } from '@/api/channel';
import { ChannelStats } from './Stats';
import { ChannelForm } from './Form';
import { useTranslations } from 'use-intl';
import { Tooltip, TooltipTrigger, TooltipContent } from '@/components/ui/tooltip';
import { Switch } from '@/components/ui/switch';
import { toast } from 'sonner';
import { type ReactNode, useState } from 'react';
import { cn, compactCount, compactTime } from '@/lib/utils';
import { useExitText, type ChannelSortKey } from './columns';
import { useChannelViewStore } from './store';
import { CapacityBadge, ChannelHealthStrip } from './Health';

// 表头与每一行共用同一组列宽, 各列才能上下对齐。名称与出口两列的宽度由列表页按全部渠道的最长文字算好,
// 经 CSS 变量传进来; 其余列按表头在三种语言下的长度与三位有效数字的最长写法定宽(英文长表头折成两行)。
// 名称靠左, 其余各列的表头与数值都居中。名称列有空间时最多长到 16rem, 再多的宽度平均分给列间距, 不堆在某一列里。
// 只在 xl 宽度排成表格; 更窄时表头隐藏, 名称与开关一行, 其余字段在下方两列或四列对齐。
// 在途紧跟名称, 胶囊最窄, 只放一个数; 健康列放 12 根 6px 宽的格子, 固定 6rem。
const ROW_COLUMNS = 'xl:grid-cols-[minmax(var(--channel-name,9rem),16rem)_2rem_var(--channel-exit,4rem)_2.75rem_6rem_3.75rem_5.75rem_4.25rem_4rem_4rem_4.25rem_2.5rem] xl:justify-between xl:gap-x-3';
// 表头各列都是按钮: 名称靠左(让开行首的拖柄), 其余各列居中; 文案与原先一样折行且按整行居中。
const HEAD_SORT = 'justify-center text-center';

// ChannelRowHeader 是渠道列表的列标题, 只在桌面宽度显示; 透明边框让它与带边框的行宽度一致。
// 首选方向 → 反向 → 取消表头覆盖; 文字列先正序, 数值与状态先倒序。
// 取消后不画表头箭头, 列表恢复顶栏或拖动定下的顺序。
export function ChannelRowHeader() {
    const t = useTranslations('channel.card');
    const tStats = useTranslations('channel.stats');
    const tRank = useTranslations('home.rank');
    const activeSort = useChannelViewStore((state) => state.headerSort);
    const toggleColumn = useChannelViewStore((state) => state.toggleColumn);

    const sortHeader = (key: ChannelSortKey, label: ReactNode, className: string) => (
        <button
            type="button"
            onClick={() => toggleColumn(key)}
            className={cn(
                'flex min-w-0 items-center gap-0.5 transition-colors hover:text-foreground',
                activeSort?.key === key && 'font-medium text-foreground',
                className,
            )}
        >
            {label}
            {activeSort && activeSort.key === key && (activeSort.desc
                ? <ArrowDown className="size-3 shrink-0" />
                : <ArrowUp className="size-3 shrink-0" />)}
        </button>
    );

    return (
        <div className={`hidden border border-transparent px-4 pb-2 text-xs leading-tight text-muted-foreground xl:grid xl:items-end ${ROW_COLUMNS}`}>
            {sortHeader('name', <span className="min-w-0 truncate">{t('name')}</span>, 'justify-start pl-[1.375rem]')}
            {sortHeader('inFlight', <span className="text-balance">{t('inFlight')}</span>, HEAD_SORT)}
            {sortHeader('exit', <span className="text-balance">{t('exit')}</span>, HEAD_SORT)}
            {sortHeader('model', <span className="text-balance">{t('model')}</span>, HEAD_SORT)}
            {/* 健康格是进程内统计: 这一句说清"重启后归零", 免得把重新开始的空盘读成故障。 */}
            {sortHeader('health', (
                <Tooltip>
                    <TooltipTrigger asChild>
                        <span className="cursor-help text-balance">{t('health')}</span>
                    </TooltipTrigger>
                    <TooltipContent side="top" sideOffset={8}>{t('healthHint')}</TooltipContent>
                </Tooltip>
            ), HEAD_SORT)}
            {sortHeader('requestCount', <span className="text-balance">{t('requestCount')}</span>, HEAD_SORT)}
            {/* 成功与失败共用一格, 但两个按钮各排各的: 成功数看成功, 失败数看失败。 */}
            <span className="flex items-center justify-center gap-0.5">
                {sortHeader('success', <span className="text-balance">{t('success')}</span>, HEAD_SORT)}
                <span className="font-normal">/</span>
                {sortHeader('failed', <span className="text-balance">{t('failed')}</span>, HEAD_SORT)}
            </span>
            {sortHeader('cacheRate', <span className="text-balance">{tRank('cacheRate')}</span>, HEAD_SORT)}
            {sortHeader('avgFirstToken', <span className="text-balance">{tStats('avgFirstToken')}</span>, HEAD_SORT)}
            {sortHeader('avgTotalTime', <span className="text-balance">{tStats('avgTotalTime')}</span>, HEAD_SORT)}
            {sortHeader('totalCost', <span className="text-balance">{t('totalCost')}</span>, HEAD_SORT)}
            {sortHeader('status', <span className="text-balance">{t('status')}</span>, HEAD_SORT)}
        </div>
    );
}

// Num 展示一个已格式化的数值, 单位小一号; null 表示还没有样本, 显示破折号而不是 0。
function Num({ value }: { value: { value: string | number; unit: string } | null }) {
    if (!value) return <span className="font-normal text-muted-foreground">—</span>;
    return <>{value.value}{value.unit && <span className="ml-0.5 text-xs font-normal text-muted-foreground">{value.unit}</span>}</>;
}

// ExitCell 展示渠道按当前配置实际走的出口。防关联渠道可能有多个账号出口: 列里放第一个加计数, 全部列在提示里;
// 有 key 没有可用出口时标红, 那把 key 的转发会在本地失败。
function ExitCell({ exits }: { exits: ChannelExit[] }) {
    const t = useTranslations('channel.card');
    const exitText = useExitText();
    if (exits.length === 0) return <span className="font-normal text-muted-foreground">—</span>;
    const describe = (exit: ChannelExit) => {
        const source = exit.source === 'direct' ? t('exitDirect')
            : exit.source === 'unset' ? t('exitUnset')
            : exit.source === 'channel' ? t('exitChannel')
            : exit.source === 'global' ? t('exitGlobal')
            : t('exitAccount', { account: exit.account ?? '' });
        return [source, exit.source === 'unset' ? exit.account : '', exit.endpoint].filter(Boolean).join(' · ');
    };
    const broken = exits.some((exit) => exit.source === 'unset');
    return (
        <Tooltip>
            <TooltipTrigger asChild>
                <span className={`block truncate ${broken ? 'text-destructive' : ''}`}>
                    {exitText(exits[0])}
                    {exits.length > 1 && <span className="ml-1 text-xs font-normal text-muted-foreground">+{exits.length - 1}</span>}
                </span>
            </TooltipTrigger>
            <TooltipContent side="top" sideOffset={10} align="start">
                <ul className="space-y-0.5">
                    {exits.map((exit) => <li key={`${exit.source}|${exit.endpoint ?? ''}|${exit.account ?? ''}`}>{describe(exit)}</li>)}
                </ul>
            </TooltipContent>
        </Tooltip>
    );
}

// Card 以一行展示单个渠道; 名称, 启停, 出口与统计都在同一条统计查询里, 整份配置只在点开编辑时另取。
// sortable 来自列表的拖动上下文: 只有名称开头的拖柄是起手, 整行可拖会让选中文字、点开关都变成拖动起手。
export function Card({ channel, sortable }: {
    channel: ChannelStatsFormatted;
    sortable?: SortableRow;
}) {
    const t = useTranslations('channel.card');
    const tStats = useTranslations('channel.stats');
    const tRank = useTranslations('home.rank');
    const enableChannel = useEnableChannel();
    // 弹窗默认展示统计, 编辑入口在统计视图的头部; 关闭后下次打开仍回到统计, 故点行时复位。
    const [openInEditing, setOpenInEditing] = useState(false);
    const metrics = channel.formatted;
    const failed = metrics.request_failed.raw > 0;

    // 顺序与 ChannelRowHeader 的列一致; 桌面宽度下各字段在自己的列里居中。
    const cells: { label: string; value: ReactNode }[] = [
        { label: t('inFlight'), value: <CapacityBadge inFlight={channel.in_flight} hint={t('inFlightHint', { count: channel.in_flight })} /> },
        { label: t('exit'), value: <ExitCell exits={channel.exits} /> },
        { label: t('model'), value: channel.models.length },
        { label: t('health'), value: <ChannelHealthStrip points={channel.health} /> },
        { label: t('requestCount'), value: <Num value={compactCount(metrics.request_count.raw)} /> },
        {
            label: t('successFailed'),
            value: <>
                <Num value={compactCount(metrics.request_success.raw)} />
                <span className="mx-0.5 font-normal text-muted-foreground">/</span>
                <span className={failed ? 'text-destructive' : 'font-normal text-muted-foreground'}><Num value={compactCount(metrics.request_failed.raw)} /></span>
            </>,
        },
        { label: tRank('cacheRate'), value: <Num value={metrics.cache_rate.formatted} /> },
        { label: tStats('avgFirstToken'), value: <Num value={metrics.avg_first_token ? compactTime(metrics.avg_first_token.raw) : null} /> },
        { label: tStats('avgTotalTime'), value: <Num value={metrics.avg_total_time ? compactTime(metrics.avg_total_time.raw) : null} /> },
        { label: t('totalCost'), value: <Num value={metrics.total_cost.formatted} /> },
    ];

    const handleEnableChange = (checked: boolean) => {
        enableChannel.mutate(
            { id: channel.channel_id, enabled: checked },
            {
                onSuccess: () => {
                    toast.success(checked ? t('toast.enabled') : t('toast.disabled'));
                },
                onError: (error) => {
                    toast.error(error.message);
                },
            }
        );
    };

    return (
        <MorphingDialog>
            <MorphingDialogTrigger className="w-full text-left">
                <article
                    onClickCapture={() => setOpenInEditing(false)}
                    className={`grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-4 gap-y-2 rounded-2xl border border-border bg-card px-4 py-3 text-card-foreground transition-colors hover:bg-accent/40 ${ROW_COLUMNS}`}
                >
                    <div className="flex min-w-0 items-center gap-1">
                        {/* 拖柄在统计弹窗的触发器里面, 点击与按键都要拦住: 否则拖完松手会顺手把弹窗打开,
                            空格键也会被触发器当成"打开"; 这两处的拦截在 SortableHandle 里统一做了。
                            鼠标在行的空白处按住也能拖(见 components/common/sortable.tsx)。 */}
                        {sortable && <SortableHandle label={t('dragHandle')} row={sortable} />}
                        <Tooltip>
                            <TooltipTrigger asChild>
                                <h3 className="min-w-0 truncate font-semibold">{channel.channel_name}</h3>
                            </TooltipTrigger>
                            <TooltipContent key={channel.channel_name} side="top" sideOffset={10} align="center">
                                {channel.channel_name}
                            </TooltipContent>
                        </Tooltip>
                    </div>
                    {/* 桌面宽度下开关排到最后一列; 窄屏时它跟在名称后面。 */}
                    <div className="flex justify-end xl:order-last xl:justify-center">
                        <Switch
                            checked={channel.enabled}
                            onCheckedChange={handleEnableChange}
                            disabled={enableChannel.isPending}
                            onClick={(e) => e.stopPropagation()}
                        />
                    </div>
                    {/* 窄屏时字段在名称下方两列或四列对齐; 桌面宽度下 dl 让出盒子, 各字段直接落进行的列里。 */}
                    <dl className="col-span-2 grid grid-cols-2 gap-x-4 gap-y-1 text-sm sm:grid-cols-4 xl:contents">
                        {cells.map(({ label, value }) => (
                            <div key={label} className="flex min-w-0 items-baseline gap-1.5 xl:justify-center">
                                <dt className="shrink-0 text-xs text-muted-foreground xl:sr-only">{label}</dt>
                                <dd className="min-w-0 font-semibold tabular-nums">{value}</dd>
                            </div>
                        ))}
                    </dl>
                </article>
            </MorphingDialogTrigger>

            <MorphingDialogContainer>
                <MorphingDialogContent
                    className="relative w-full max-w-[calc(100vw-1rem)] md:max-w-5xl max-h-[calc(100dvh-1rem)] bg-card text-card-foreground p-3 md:p-4 rounded-2xl md:rounded-3xl overflow-hidden"
                >
                    {/* 高度固定在外层, 与表单自带的高度取同一值: 切换时两者同高, 弹窗才不会随内容缩放。
                        两个视图绝对定位重叠, 退场与入场同时进行: 串行会在两段动画之间留出谁都不在的空档。
                        重叠期间旧视图 pointer-events-none, 否则正在淡出的那份还能挡住点击。
                        位移方向表达前进与后退: 进编辑时表单自右侧推入, 返回统计时反向。 */}
                    <MorphingDialogDescription className="relative h-[min(38rem,calc(100dvh-5rem))]">
                        <AnimatePresence initial={false}>
                            {openInEditing ? (
                                <motion.div
                                    key="form"
                                    initial={{ opacity: 0, x: 20 }}
                                    animate={{ opacity: 1, x: 0 }}
                                    exit={{ opacity: 0, x: 20, pointerEvents: 'none' }}
                                    transition={{ type: 'spring', stiffness: 500, damping: 40 }}
                                    className="absolute inset-0"
                                >
                                    <ChannelForm
                                        channelId={channel.channel_id}
                                        onBack={() => setOpenInEditing(false)}
                                    />
                                </motion.div>
                            ) : (
                                <motion.div
                                    key="stats"
                                    initial={{ opacity: 0, x: -20 }}
                                    animate={{ opacity: 1, x: 0 }}
                                    exit={{ opacity: 0, x: -20, pointerEvents: 'none' }}
                                    transition={{ type: 'spring', stiffness: 500, damping: 40 }}
                                    className="absolute inset-0 min-h-0 overflow-hidden"
                                >
                                    <ChannelStats
                                        channel={channel}
                                        onEdit={() => setOpenInEditing(true)}
                                    />
                                </motion.div>
                            )}
                        </AnimatePresence>
                    </MorphingDialogDescription>
                </MorphingDialogContent>
            </MorphingDialogContainer>
        </MorphingDialog>
    );
}
