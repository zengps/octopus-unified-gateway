import { useId, useMemo } from 'react';
import { Area, AreaChart, CartesianGrid, XAxis, YAxis } from 'recharts';
import { TrendingUp } from 'lucide-react';
import { useTranslations } from 'use-intl';
import { useStatsDaily, useStatsHourly, type StatsMetricsFormatted } from '@/api/stats';
import { ChartContainer, ChartTooltip, ChartTooltipContent } from '@/components/ui/chart';
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs';
import { cn, formatCount, formatMoney, SEGMENT_ACTIVE, CARD_LIFT } from '@/lib/utils';
import { useTheme } from '@/provider/theme';
import { CardHeading } from './card-heading';
import { PERIOD_SEQUENCE, periodSinceDate, useHomeViewStore, type ChartPeriod } from './store';
import { MetricTabs } from './metric-tabs';

// 趋势图上的一个点。小时与每日两种粒度只用到这三项, 且两者取值方式一致, 故统一成同一形状。
interface ChartPoint {
    label: string; // 横轴刻度, 小时粒度为 H:00, 每日粒度为 MM/DD。
    stat: Pick<StatsMetricsFormatted, 'request_count' | 'total_cost' | 'total_token'>;
}

// PERIOD_LABEL_KEYS 把周期映射到 home.chart.period 下的文案键, 页签顺序与 PERIOD_SEQUENCE 一致。
const PERIOD_LABEL_KEYS: Record<ChartPeriod, string> = {
    '1': 'period.today',
    '7': 'period.last7Days',
    '30': 'period.last30Days',
    all: 'period.all',
};

// StatsChart 展示选定指标在选定周期内的趋势。
// 卡头沿用 AxonHub 统计卡的骨架: 左侧标题与周期选择, 右侧指标切换; 周期在首页四处共用。
export function StatsChart({ className }: { className?: string }) {
    const { data: statsDaily } = useStatsDaily();
    const { data: statsHourly } = useStatsHourly();
    const t = useTranslations('home.chart');
    const tMetric = useTranslations('home.metric');
    // 订阅主题: 切换时 :root 上 --chart-* 的取值会变, 需重渲染以重新取色。
    useTheme();
    // 屏内图表与分享舞台副本同时存在, 渐变 id 需唯一, 避免 url(#id) 指向另一份 defs。
    const gradientId = `fillMetric-${useId().replace(/[^a-zA-Z0-9]/g, '')}`;

    const metricType = useHomeViewStore((state) => state.chartMetricType);
    const setMetricType = useHomeViewStore((state) => state.setChartMetricType);
    const period = useHomeViewStore((state) => state.chartPeriod);
    const setPeriod = useHomeViewStore((state) => state.setChartPeriod);

    // 今天取小时粒度, 其余取最近 N 天, 全部取每日接口给出的整个窗口;
    // 两种粒度的统计字段同名, 后续处理不再分支。
    const source = useMemo<ChartPoint[]>(() => {
        if (period === '1') {
            return (statsHourly ?? []).map((stat) => ({ label: `${stat.hour}:00`, stat }));
        }
        // 按日期过滤而非取最后 N 行: 零流量的日期没有行, 取行数会让周期跨到更早的日历日,
        // 与顶部汇总和榜单的口径不一致。
        const since = periodSinceDate(period);
        return (statsDaily ?? [])
            .filter((stat) => stat.date >= since)
            .map((stat) => ({ label: `${stat.date.slice(4, 6)}/${stat.date.slice(6, 8)}`, stat }));
    }, [statsDaily, statsHourly, period]);

    // 图表从首个有请求的点前一个开始, 避免开头一长段零值。
    const firstUsage = source.findIndex((item) => item.stat.request_count.raw > 0);
    const metricField = metricType === 'cost' ? 'total_cost' : metricType === 'count' ? 'request_count' : 'total_token';
    const chartData = source
        .slice(firstUsage === -1 ? Math.max(source.length - 1, 0) : Math.max(firstUsage - 1, 0))
        .map((item) => ({ date: item.label, value: item.stat[metricField].raw }));

    const chartColor = getComputedStyle(document.documentElement)
        .getPropertyValue(metricType === 'cost' ? '--chart-1' : metricType === 'count' ? '--chart-2' : '--chart-3')
        .trim();

    return (
        <div className={cn('flex flex-col rounded-3xl border border-border bg-card text-card-foreground', CARD_LIFT, className)}>
            <div className="flex flex-wrap items-start justify-between gap-2 px-5 pt-4">
                <div className="min-w-0">
                    <CardHeading icon={TrendingUp} title={t('title')} />
                    {/* 周期在首页各处共用: 切换后指标卡与两个榜单一起改口径, 故放在趋势图卡头。 */}
                    <Tabs value={period} onValueChange={(value) => setPeriod(value as ChartPeriod)}>
                        <TabsList aria-label={t('timePeriod')} className="mt-2 h-7 gap-0.5 rounded-lg p-0.5">
                            {PERIOD_SEQUENCE.map((item) => (
                                <TabsTrigger key={item} value={item} className={cn('h-6 px-2.5 text-xs', SEGMENT_ACTIVE)}>
                                    {t(PERIOD_LABEL_KEYS[item])}
                                </TabsTrigger>
                            ))}
                        </TabsList>
                    </Tabs>
                </div>
                <MetricTabs value={metricType} onChange={setMetricType} />
            </div>

            {/* 宽屏保留 352px 最低绘图区, 随右栏四行榜单增高; 热力图不参与拉伸。 */}
            <ChartContainer config={{ value: { label: tMetric(metricType) } }} className="mt-2 h-60 w-full @5xl/home:aspect-auto @5xl/home:min-h-88 @5xl/home:flex-1">
                <AreaChart accessibilityLayer data={chartData}>
                    <defs>
                        {/* 停靠点取实际色值而非 var(): snapdom 不解析 defs 内的 var(), 截图会落回黑色。 */}
                        <linearGradient id={gradientId} x1="0" y1="0" x2="0" y2="1">
                            <stop offset="5%" stopColor={chartColor} stopOpacity={1.0} />
                            <stop offset="95%" stopColor={chartColor} stopOpacity={0.1} />
                        </linearGradient>
                    </defs>
                    <CartesianGrid strokeDasharray="3 3" vertical={false} />
                    <XAxis dataKey="date" tickLine={false} axisLine={false} />
                    <YAxis
                        tickLine={false}
                        axisLine={false}
                        tickFormatter={(value) => {
                            const formatted = metricType === 'cost' ? formatMoney(value) : formatCount(value);
                            return `${formatted.formatted.value}${formatted.formatted.unit}`;
                        }}
                    />
                    <ChartTooltip cursor={false} content={<ChartTooltipContent indicator="line" />} />
                    <Area type="monotone" dataKey="value" stroke={chartColor} fill={`url(#${gradientId})`} />
                </AreaChart>
            </ChartContainer>
        </div>
    );
}