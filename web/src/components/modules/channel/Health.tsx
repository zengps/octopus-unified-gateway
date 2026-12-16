import { formatSeconds } from '@/lib/utils';
import { format } from 'date-fns';
import { useTranslations } from 'use-intl';
import type { ChannelHealthPoint } from '@/api/channel';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';

// CapacityBadge 是渠道列表的「在途」格: 一个很窄的胶囊, 空闲与忙碌用底色区分。
// 0 是常态(灰), 有请求在等上游时转黄; 与 Sub2API 的容量胶囊同一形状, 这里只画一个数: 在途没有上限可写。
export function CapacityBadge({ inFlight, hint }: { inFlight: number; hint: string }) {
    const busy = inFlight > 0;
    return (
        <Tooltip>
            <TooltipTrigger asChild>
                <span
                    className={`inline-flex min-w-6 items-center justify-center rounded-full px-1.5 py-px text-[10px] font-medium tabular-nums ${busy
                        ? 'bg-amber-500/15 text-amber-600 dark:text-amber-400'
                        : 'bg-muted text-muted-foreground'}`}
                >
                    {inFlight}
                </span>
            </TooltipTrigger>
            <TooltipContent side="top" sideOffset={8}>{hint}</TooltipContent>
        </Tooltip>
    );
}

// stripColor 按格子里的成功率定色, 与 AxonHub 的健康格同一口径:
// 没有请求是空(灰), ≥90% 绿, 50–89% 黄, <50% 红。
function stripColor(point: ChannelHealthPoint) {
    if (point.total === 0) return 'bg-muted';
    const rate = point.success / point.total;
    if (rate >= 0.9) return 'bg-emerald-500';
    if (rate >= 0.5) return 'bg-amber-500';
    return 'bg-red-500';
}

// ChannelHealthStrip 画最近一小时的健康条: 12 格五分钟, 最旧的在本排最左边, 当前一格在最右。
// 格子的数据只在进程内累计, 网关重启后从空开始 —— 这一句放在列头提示里, 不占每格的提示位。
// 每格提示与 AxonHub 的 ChannelHealthCell 同四行: 统计时间, 成功率, 首字延迟, 吞吐速度。
export function ChannelHealthStrip({ points }: { points: ChannelHealthPoint[] }) {
    const t = useTranslations('channel.card');
    if (points.length === 0) return <span className="text-xs text-muted-foreground">-</span>;
    return (
        <span className="flex items-center gap-0.5">
            {points.map((point) => (
                <Tooltip key={point.timestamp}>
                    <TooltipTrigger asChild>
                        <span className={`h-6 w-1.5 cursor-help rounded-sm ${stripColor(point)}`} aria-hidden="true" />
                    </TooltipTrigger>
                    <TooltipContent side="top" sideOffset={8} className="space-y-1 text-xs tabular-nums">
                        <span className="block">{t('healthTime', { time: format(new Date(point.timestamp), 'MM-dd HH:mm') })}</span>
                        <span className="block">{t('healthSuccess', { success: point.success, total: point.total })}</span>
                        <span className="block">
                            {t('healthFirstToken', { value: point.total > 0 && point.avg_first_token_ms > 0 ? formatSeconds(point.avg_first_token_ms) : '-' })}
                        </span>
                        <span className="block">
                            {t('healthThroughput', { value: point.total > 0 && point.avg_tokens_per_second > 0 ? point.avg_tokens_per_second.toFixed(1) : '-' })}
                        </span>
                    </TooltipContent>
                </Tooltip>
            ))}
        </span>
    );
}