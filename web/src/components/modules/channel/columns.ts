import { type CSSProperties, useCallback } from 'react';
import { useTranslations } from 'use-intl';
import type { ChannelExit, ChannelStatsFormatted } from '@/api/channel';

// 渠道列表每一行是独立的 grid, 不能靠 max-content 互相对齐, 所以名称与出口两列的宽度由全部渠道的最长文字估算,
// 以 CSS 变量交给表头和每一行共用。按字符类别估宽度(em): 汉字与全角 1, 大写与宽字母 0.7, 窄标点 0.3, 其余 0.58。
const CJK = /[\u2e80-\u9fff\uf900-\ufaff\uff00-\uffef]/;
const WIDE = /[A-Zmw@%$&]/;
const NARROW = new Set([...".,:;'|!iIl()[] /·-"]);

function textEm(text: string) {
    let em = 0;
    for (const ch of text) em += CJK.test(ch) ? 1 : NARROW.has(ch) ? 0.3 : WIDE.test(ch) ? 0.7 : 0.58;
    return em;
}

const clamp = (value: number, min: number, max: number) => Math.min(max, Math.max(min, value));

// shortEndpoint 把出口端点压成列里放得下的写法: 本机代理只写端口, 其余写 host:port; 完整端点在提示里。
export function shortEndpoint(endpoint: string) {
    const hostPort = endpoint.replace(/^[a-z0-9+.-]+:\/\//i, '');
    const local = /^(?:127\.0\.0\.1|localhost|\[::1\]):(\d+)$/i.exec(hostPort);
    return local ? local[1] : hostPort;
}

// useExitText 给出出口在列里的短写; 行内展示与列宽估算用同一份, 估出来的宽度才对得上。
export function useExitText() {
    const t = useTranslations('channel.card');
    return useCallback(
        (exit: ChannelExit) => exit.source === 'direct' ? t('exitDirect') : exit.source === 'unset' || !exit.endpoint ? t('exitUnset') : shortEndpoint(exit.endpoint),
        [t],
    );
}

// ChannelSortKey 是表头可排序的列, 顺序与 ChannelRowHeader 的列一致; 成功与失败共用一格但各排各的。
export type ChannelSortKey =
    | 'name'
    | 'inFlight'
    | 'exit'
    | 'model'
    | 'health'
    | 'requestCount'
    | 'success'
    | 'failed'
    | 'cacheRate'
    | 'avgFirstToken'
    | 'avgTotalTime'
    | 'totalCost'
    | 'status';

// ChannelSort 是当前排序列与方向; desc 为真表示由大到小。
export type ChannelSort = { key: ChannelSortKey; desc: boolean };

// ChannelSortState 多出 manual 一档: 手动拖动过的顺序也占一个位置, 顶栏的"手动顺序"与表头排序是同一个状态。
export type ChannelSortState = ChannelSort | 'manual';

// channelSortValue 取该列在行里展示的那个值: 排序与展示同源, 不另算一套口径。
// null 表示这一行没有值(没有出口、没有请求样本), 两个方向都排在最后。
export function channelSortValue(
    channel: ChannelStatsFormatted,
    key: ChannelSortKey,
    exitText: (exit: ChannelExit) => string,
): string | number | null {
    const metrics = channel.formatted;
    switch (key) {
        case 'name':
            return channel.channel_name;
        case 'inFlight':
            return channel.in_flight;
        case 'exit':
            return channel.exits[0] ? exitText(channel.exits[0]) : null;
        case 'model':
            return channel.models.length;
        case 'health': {
            // 与健康条同一口径: 按各格累计的成功数与总数重算, 不平均每格的百分比。
            let success = 0;
            let total = 0;
            for (const point of channel.health) {
                success += point.success;
                total += point.total;
            }
            return total > 0 ? success / total : null;
        }
        case 'requestCount':
            return metrics.request_count.raw;
        case 'success':
            return metrics.request_success.raw;
        case 'failed':
            return metrics.request_failed.raw;
        // 缓存率与总成本始终有数字(没有请求时是 0), 行里不会显示破折号, 也就不需要 null。
        case 'cacheRate':
            return metrics.cache_rate.raw;
        case 'avgFirstToken':
            return metrics.avg_first_token ? metrics.avg_first_token.raw : null;
        case 'avgTotalTime':
            return metrics.avg_total_time ? metrics.avg_total_time.raw : null;
        case 'totalCost':
            return metrics.total_cost.raw;
        case 'status':
            return channel.enabled ? 1 : 0;
    }
}

// compareChannels 按某一列排序: 空值不论正序倒序都排在最后; 同值按名称正序, 再按 id 兜底, 顺序在两次渲染间不变。
export function compareChannels(
    a: ChannelStatsFormatted,
    b: ChannelStatsFormatted,
    sort: ChannelSort,
    exitText: (exit: ChannelExit) => string,
): number {
    const left = channelSortValue(a, sort.key, exitText);
    const right = channelSortValue(b, sort.key, exitText);
    let diff: number;
    if (left === null || right === null) {
        diff = left === right ? 0 : left === null ? 1 : -1;
    } else if (typeof left === 'string' || typeof right === 'string') {
        diff = String(left).localeCompare(String(right));
        if (sort.desc) diff = -diff;
    } else {
        diff = sort.desc ? right - left : left - right;
    }
    if (diff !== 0) return diff;
    const byName = a.channel_name.localeCompare(b.channel_name);
    return byName !== 0 ? byName : a.channel_id - b.channel_id;
}

// 文字列先按正序读着顺; 数值与状态先看最大的一头(状态即已启用在前), 与首页榜单一致。
const ASCENDING_FIRST: Readonly<Record<string, boolean>> = { name: true, exit: true };

// 表头覆盖排序独立于默认顺序: 首选方向 → 反向 → null(取消覆盖)。
// 不能靠值是否等于默认顺序判断第几次点击, 默认也是名称升序时会永远卡在第一步。
export function toggleChannelSort(current: ChannelSort | null, key: ChannelSortKey): ChannelSort | null {
    const preferred: ChannelSort = { key, desc: !ASCENDING_FIRST[key] };
    if (current === null || current.key !== key) return preferred;
    return current.desc === preferred.desc ? { key, desc: !preferred.desc } : null;
}

// 名称列开头多了一个拖柄: 列宽估算要把拖柄算进去, 否则加上拖柄后名称比估算的窄, 会被截断。
const DRAG_HANDLE_REM = 1.375;

// channelColumnStyle 算出名称列与出口列的宽度(rem): 行内是 14px 半粗体, 表头 12px; 多个出口时还要放下 "+N"。
// 名称超过 13rem 的截断并在提示里给全名, 出口超过 9rem 的同样截断。
export function channelColumnStyle(channels: ChannelStatsFormatted[], exitText: (exit: ChannelExit) => string, headers: { name: string; exit: string }): CSSProperties {
    const body = (14 / 16) * 1.04;
    const head = 12 / 16;
    let name = textEm(headers.name) * head;
    let exit = textEm(headers.exit) * head;
    for (const channel of channels) {
        name = Math.max(name, textEm(channel.channel_name) * body);
        const first = channel.exits[0];
        if (!first) continue;
        const more = channel.exits.length > 1 ? 0.25 + textEm(`+${channel.exits.length - 1}`) * head : 0;
        exit = Math.max(exit, textEm(exitText(first)) * body + more);
    }
    return {
        '--channel-name': `${clamp(name + 0.25 + DRAG_HANDLE_REM, 6 + DRAG_HANDLE_REM, 13 + DRAG_HANDLE_REM).toFixed(2)}rem`,
        '--channel-exit': `${clamp(exit + 0.25, 2.5, 9).toFixed(2)}rem`,
    } as CSSProperties;
}
