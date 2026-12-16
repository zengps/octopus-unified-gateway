import { ArrowDown, ArrowUp, Layers, TrendingUp, Waypoints } from 'lucide-react';
import type { LucideIcon } from 'lucide-react';
import { useTranslations } from 'use-intl';
import { useChannelStatsByPeriod } from '@/api/channel';
import { cacheRate, useGroupStatsByPeriod, type StatsMetricsFormatted } from '@/api/stats';
import { cn, compactCount, CARD_LIFT } from '@/lib/utils';
import { PERIOD_DAYS, useHomeViewStore, type MetricKey, type RankSort } from './store';
import { CardHeading } from './card-heading';

// 榜单只展示这几项, 渠道可直接复用 api/channel 已算好的 formatted。
// 输入与命中词元只取其 raw: 缓存率要按累计 Tokens 重算, 直接平均各条目的百分比会算错。
type RankMetrics = Pick<
    StatsMetricsFormatted,
    'total_cost' | 'total_token' | 'request_count' | 'request_success' | 'request_failed' | 'input_token' | 'cached_token'
>;

// 榜单中的一个条目, 渠道榜与分组榜共用。
// 主标题是否被渠道名模糊开关糊掉由 blurName 决定: 渠道榜的标题本身就是渠道名, 分组名不是。
interface RankItem {
    id: string;
    name: string; // 渠道榜为渠道名, 分组榜为分组名。
    blurName?: boolean; // 为真时模糊主标题, 仅渠道榜需要。
    formatted: RankMetrics;
}

// RANK_COLUMNS 是榜单三列的展示与排序顺序: 次数, 词元, 金额。
// 它同时是表头的排序入口 —— 表头顺序与数据列的渲染顺序必须一致。
const RANK_COLUMNS = ['count', 'tokens', 'cost'] as const;

// RankCard 渲染单个排行榜, 外框与卡头沿用 AxonHub 统计卡: 图标 + 标题横排, 其下是排序列与条目。
// 三个指标(次数 / 词元 / 金额)一行全展示, 点表头按该列排序, 再点同一列翻转方向。
function RankCard({
    icon: Icon,
    title,
    items,
    sort,
    onSortChange,
    hideChannelName,
    className,
}: {
    icon: LucideIcon;
    title: string;
    items: RankItem[];
    sort: RankSort;
    onSortChange: (value: RankSort) => void;
    hideChannelName?: boolean;
    className?: string;
}) {
    const t = useTranslations('home.rank');
    const tMetric = useTranslations('home.metric');
    const sortField = sort.key === 'cost' ? 'total_cost' : sort.key === 'count' ? 'request_count' : 'total_token';
    const ranked = [...items].sort((a, b) => {
        const diff = a.formatted[sortField].raw - b.formatted[sortField].raw;
        return sort.desc ? -diff : diff;
    });

    // 点同一列翻转方向, 点别的列换成那一列并回到由大到小。
    const toggleSort = (key: MetricKey) => {
        onSortChange(sort.key === key ? { key, desc: !sort.desc } : { key, desc: true });
    };

    // 三列指标与表头共用同一套栅格, 数据行的列才能与标签对齐。
    const grid = 'grid grid-cols-[auto_minmax(0,1fr)_auto_auto_auto] items-center gap-3';

    return (
        <div className={cn('flex flex-col rounded-3xl border border-border bg-card px-5 pt-4 pb-2 text-card-foreground', CARD_LIFT, className)}>
            <CardHeading icon={Icon} title={title} />

            {ranked.length === 0 ? (
                <div className="flex flex-1 flex-col items-center justify-center py-10 text-muted-foreground">
                    <TrendingUp className="mb-3 size-10 opacity-30" />
                    <p className="text-sm">{t('noData')}</p>
                </div>
            ) : (
                <>
                    <div className={`${grid} pt-3 pb-1 text-sm text-muted-foreground`}>
                        <div />
                        <div />
                        {RANK_COLUMNS.map((key) => (
                            <button
                                key={key}
                                type="button"
                                onClick={() => toggleSort(key)}
                                className={`flex items-center justify-end gap-0.5 tabular-nums transition-colors hover:text-foreground ${sort.key === key ? 'font-medium text-foreground' : ''}`}
                            >
                                {tMetric(key)}
                                {sort.key === key && (sort.desc ? <ArrowDown className="size-3" /> : <ArrowUp className="size-3" />)}
                            </button>
                        ))}
                    </div>
                    {/* 窄屏列表上限 300px; 宽屏平分右栏最低高度, 至少容纳四行, 其余在卡内滚动。 */}
                    <div className="max-h-[300px] min-h-0 flex-1 space-y-1 overflow-y-auto @5xl/home:max-h-none">
                        {ranked.map((item, index) => {
                            // 同一渠道同一模型会有多把 Key, 百分比不能平均, 只能按累计词元重算。
                            const hitRate = cacheRate(item.formatted.input_token.raw, item.formatted.cached_token.raw);
                            // 计数与渠道列表同口径: 千以下整数, 千以上折成 K/M/B。
                            const success = compactCount(item.formatted.request_success.raw);
                            const failed = compactCount(item.formatted.request_failed.raw);
                            const tokens = compactCount(item.formatted.total_token.raw);
                            const cost = item.formatted.total_cost.formatted;

                            return (
                                <div key={item.id} className={`${grid} py-2.5`}>
                                    <div className="flex w-5 items-center justify-center text-sm font-semibold tabular-nums text-muted-foreground">{index + 1}</div>

                                    <div className="min-w-0">
                                        <p className={cn('truncate text-sm font-medium', hideChannelName && item.blurName && 'select-none blur-[3px]')}>
                                            {item.name}
                                        </p>
                                        {/* 缓存率与排序维度无关, 始终展示; 失败数已在次数列并排展示, 不再重复给成功率。 */}
                                        <div className="mt-0.5 truncate text-xs text-muted-foreground">
                                            {t('cacheRate')}: <span className="tabular-nums">{hitRate.toFixed(1)}%</span>
                                        </div>
                                    </div>

                                    {/* 次数列: 成功/失败并排, 字号与词元, 金额两列一致, 三列视觉重量才对等。 */}
                                    <div className="flex items-center justify-end gap-1 text-lg font-semibold tabular-nums">
                                        <span className="text-accent">
                                            {success.value}
                                            <span className="text-xs font-normal text-muted-foreground">{success.unit}</span>
                                        </span>
                                        <span className="font-light text-muted-foreground/40">/</span>
                                        <span className="text-destructive">
                                            {failed.value}
                                            <span className="text-xs font-normal text-muted-foreground">{failed.unit}</span>
                                        </span>
                                    </div>

                                    {/* 词元列。 */}
                                    <div className="text-right text-lg font-semibold tabular-nums">
                                        {tokens.value}
                                        <span className="text-xs font-normal text-muted-foreground">{tokens.unit}</span>
                                    </div>

                                    {/* 金额列, 排在最后: 次数 / 词元是请求侧的主指标, 金额只在需要对比成本时看。 */}
                                    <div className="text-right text-lg font-semibold tabular-nums">
                                        {cost.value}
                                        <span className="text-xs font-normal text-muted-foreground">{cost.unit}</span>
                                    </div>
                                </div>
                            );
                        })}
                    </div>
                </>
            )}
        </div>
    );
}

// ChannelRank 是渠道排行榜, 统计范围跟随首页共用的时间周期, 主标题可被渠道名模糊开关糊掉。
export function ChannelRank({ className }: { className?: string }) {
    const period = useHomeViewStore((state) => state.chartPeriod);
    const { data: channelStats } = useChannelStatsByPeriod(PERIOD_DAYS[period]);
    const t = useTranslations('home.rank');
    const isChannelNameHidden = useHomeViewStore((state) => state.isChannelNameHidden);
    const sort = useHomeViewStore((state) => state.channelRankSort);
    const setSort = useHomeViewStore((state) => state.setChannelRankSort);

    const items: RankItem[] = (channelStats ?? []).map((channel) => ({
        id: `channel-${channel.channel_id}`,
        name: channel.channel_name,
        blurName: true,
        formatted: channel.formatted,
    }));

    return (
        <RankCard
            icon={Waypoints}
            title={t('channel')}
            items={items}
            sort={sort}
            onSortChange={setSort}
            hideChannelName={isChannelNameHidden}
            className={className}
        />
    );
}

// GroupRank 是分组排行榜, 统计范围同样跟随首页共用的时间周期。
// 分组榜直接读按请求归属的分组统计: 同一渠道同一模型多把 Key 只记实际打到该组的请求,
// 同一上游模型被多个分组引用时各记各的, 不再按成员复制渠道模型总量。
export function GroupRank({ className }: { className?: string }) {
    const period = useHomeViewStore((state) => state.chartPeriod);
    const { data: groupStats } = useGroupStatsByPeriod(PERIOD_DAYS[period]);
    const t = useTranslations('home.rank');
    const sort = useHomeViewStore((state) => state.groupRankSort);
    const setSort = useHomeViewStore((state) => state.setGroupRankSort);

    const items: RankItem[] = (groupStats ?? []).map((group) => ({
        id: `group-${group.group_id}`,
        name: group.group_name,
        formatted: group.formatted,
    }));

    return (
        <RankCard
            icon={Layers}
            title={t('group')}
            items={items}
            sort={sort}
            onSortChange={setSort}
            className={className}
        />
    );
}