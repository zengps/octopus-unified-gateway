import { Activity, ChartColumnBig, DollarSign, ShieldCheck } from 'lucide-react';
import type { LucideIcon } from 'lucide-react';
import { useMemo, type ReactNode } from 'react';
import { useTranslations } from 'use-intl';
import { formatStatsMetrics, useStatsDaily, useStatsHourly, useStatsTotal, type StatsMetrics } from '@/api/stats';
import { AnimatedNumber } from '@/components/common/AnimatedNumber';
import { Progress } from '@/components/ui/progress';
import { cn, compactTime, formatCount, formatPercent, CARD_LIFT } from '@/lib/utils';
import { CardHeading } from './card-heading';
import { periodSinceDate, useHomeViewStore } from './store';

// EMPTY_METRICS 用于周期内暂无数据时的求和初值。
const EMPTY_METRICS: StatsMetrics = {
    input_token: 0,
    cached_token: 0,
    cache_write_token: 0,
    output_token: 0,
    input_cost: 0,
    output_cost: 0,
    wait_time: 0,
    first_token_time: 0,
    total_time: 0,
    timed_requests: 0,
    request_success: 0,
    request_failed: 0,
};

// Metric 是数值与单位分开的展示字段, 两者才能用不同字号: 大号数字后跟小号单位。
type Metric = { value: string; unit: string };

// countMetric 让计数在千位以下按整数展示, 千位以上沿用 formatCount 的两位小数。
// 千以下的整数经 AnimatedNumber 原样显示, 千以上不会出现 12.30K 这种比 KPI 自身精度更细的写法。
function countMetric(raw: number): Metric {
    return raw < 1000 ? { value: String(Math.round(raw)), unit: '' } : formatCount(raw).formatted;
}

// KpiCard 是顶部指标卡的外框, 骨架对齐 AxonHub 的统计卡:
// 横排标题行(图标 + 标题) → 大号数值(可带补充图形) → 底部一行等分的补充事实。
function KpiCard({ icon: Icon, title, value, facts }: {
    icon: LucideIcon;
    title: string;
    value: ReactNode;
    facts: ReactNode[];
}) {
    return (
        <section className={cn('flex flex-col gap-3 rounded-3xl border border-border bg-card p-5 text-card-foreground', CARD_LIFT)}>
            <CardHeading icon={Icon} title={title} size="sm" />

            {/* 数值区吃掉剩余高度, 事实行贴底: 同一行里数字行高不同的卡, 事实行也能对齐。 */}
            <div className="flex flex-1 flex-col gap-3">
                {value}
                <div className="mt-auto grid auto-cols-fr grid-flow-col gap-2 border-t border-border/60 pt-3">
                    {facts}
                </div>
            </div>
        </section>
    );
}

// KpiNumber 渲染主数值: 大号加粗等宽数字, 单位降级成小字并跟随基线。
function KpiNumber({ metric }: { metric?: Metric }) {
    return (
        <div className="flex items-baseline gap-1 text-3xl font-bold tracking-tight tabular-nums">
            <AnimatedNumber value={metric?.value} />
            {metric?.unit && <span className="text-base font-medium text-muted-foreground">{metric.unit}</span>}
        </div>
    );
}

// KpiFact 是一个补充事实: 上方小号标签, 下方加粗数值; 成功与失败靠标签和色调区分。
// 标签允许折行, 数值贴底, 因此标签折行时各项数值仍能对齐。
function KpiFact({ label, metric, tone }: { label: string; metric?: Metric; tone?: string }) {
    return (
        <div className="flex min-w-0 flex-col justify-between gap-0.5">
            <div className="text-xs leading-tight break-words text-muted-foreground">{label}</div>
            <div className="flex items-baseline gap-0.5 text-sm font-semibold tabular-nums">
                <span className={cn('truncate', tone)}>{metric?.value ?? '—'}</span>
                {metric?.unit && <span className="font-normal text-muted-foreground">{metric.unit}</span>}
            </div>
        </div>
    );
}

// Total 展示选定周期内的请求, 成功率, 词元和费用四张指标卡。
// 全部周期直接读总计接口, 其余周期由每日或每小时统计求和: 两者的字段与总计同名, 求和后按同一口径格式化。
export function Total() {
    const { data: totalStats } = useStatsTotal();
    const { data: statsDaily } = useStatsDaily();
    const { data: statsHourly } = useStatsHourly();
    const t = useTranslations('home.total');
    const period = useHomeViewStore((state) => state.chartPeriod);

    const stats = useMemo(() => {
        if (period === 'all') return totalStats;
        // 今天取小时粒度与趋势图一致; 其余取最近 N 天。
        const since = periodSinceDate(period);
        const source = period === '1'
            ? (statsHourly ?? [])
            : (statsDaily ?? []).filter((stat) => stat.date >= since);
        // 两个 Hook 给出的是已格式化的取值, 原始数字在 raw 上; 求和后再统一格式化一次。
        const summed = source.reduce<StatsMetrics>((acc, item) => ({
            input_token: acc.input_token + item.input_token.raw,
            cached_token: acc.cached_token + item.cached_token.raw,
            cache_write_token: acc.cache_write_token + item.cache_write_token.raw,
            output_token: acc.output_token + item.output_token.raw,
            input_cost: acc.input_cost + item.input_cost.raw,
            output_cost: acc.output_cost + item.output_cost.raw,
            wait_time: acc.wait_time + item.wait_time.raw,
            first_token_time: acc.first_token_time + item.first_token_time.raw,
            total_time: acc.total_time + item.total_time.raw,
            timed_requests: acc.timed_requests + item.timed_requests.raw,
            request_success: acc.request_success + item.request_success.raw,
            request_failed: acc.request_failed + item.request_failed.raw,
        }), EMPTY_METRICS);
        return formatStatsMetrics(summed);
    }, [period, totalStats, statsDaily, statsHourly]);

    // 成功率按成功与失败之和计算; 周期内没有请求时记为空, 与进度条空态一致。
    const requestTotal = (stats?.request_success.raw ?? 0) + (stats?.request_failed.raw ?? 0);
    const successRate = requestTotal > 0 ? ((stats?.request_success.raw ?? 0) / requestTotal) * 100 : 0;

    return (
        <div className="grid grid-cols-1 gap-4 @xl/home:grid-cols-2 @4xl/home:grid-cols-4">
            <KpiCard
                icon={Activity}
                title={t('requestCount')}
                value={<KpiNumber metric={stats && countMetric(stats.request_count.raw)} />}
                facts={[
                    <KpiFact key="success" label={t('success')} metric={stats && countMetric(stats.request_success.raw)} tone="text-accent" />,
                    <KpiFact key="failed" label={t('failed')} metric={stats && countMetric(stats.request_failed.raw)} tone="text-destructive" />,
                    <KpiFact key="wait" label={t('timeConsumed')} metric={stats ? compactTime(stats.wait_time.raw) : undefined} />,
                ]}
            />

            <KpiCard
                icon={ShieldCheck}
                title={t('successRate')}
                value={<>
                    <KpiNumber metric={requestTotal > 0 ? formatPercent(successRate).formatted : undefined} />
                    <Progress value={successRate} className="h-2" />
                </>}
                facts={[
                    <KpiFact key="first" label={t('avgFirstToken')} metric={stats?.avg_first_token ? compactTime(stats.avg_first_token.raw) : undefined} />,
                    <KpiFact key="total" label={t('avgTotalTime')} metric={stats?.avg_total_time ? compactTime(stats.avg_total_time.raw) : undefined} />,
                ]}
            />

            <KpiCard
                icon={ChartColumnBig}
                title={t('totalToken')}
                value={<KpiNumber metric={stats && countMetric(stats.total_token.raw)} />}
                facts={[
                    <KpiFact key="input" label={t('inputTokens')} metric={stats && countMetric(stats.input_token.raw)} />,
                    <KpiFact key="output" label={t('outputTokens')} metric={stats && countMetric(stats.output_token.raw)} />,
                    <KpiFact key="cache" label={t('cacheRate')} metric={stats?.cache_rate.formatted} />,
                ]}
            />

            <KpiCard
                icon={DollarSign}
                title={t('totalCost')}
                value={<KpiNumber metric={stats?.total_cost.formatted} />}
                facts={[
                    <KpiFact key="input" label={t('inputCost')} metric={stats?.input_cost.formatted} />,
                    <KpiFact key="output" label={t('outputCost')} metric={stats?.output_cost.formatted} />,
                ]}
            />
        </div>
    );
}