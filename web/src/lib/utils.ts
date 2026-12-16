import { clsx, type ClassValue } from "clsx"
import { twMerge } from "tailwind-merge"

export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs))
}


function formatNumber(num: number | undefined, compare: number[], units: string[]): { value: string, unit: string } {
  if (num === undefined) return { value: "0.00", unit: units[0] };
  else if (num >= compare[0]) return { value: (num / compare[0]).toFixed(2), unit: units[1] };
  else if (num >= compare[1]) return { value: (num / compare[1]).toFixed(2), unit: units[2] };
  else if (num >= compare[2]) return { value: (num / compare[2]).toFixed(2), unit: units[3] };
  else if (num >= compare[3]) return { value: (num / compare[3]).toFixed(2), unit: units[4] };
  else return { value: (num).toFixed(2), unit: units[5] };
}

export function formatCount(num: number | undefined): { raw: number, formatted: { value: string, unit: string } } {
  return {
    raw: num ?? 0,
    formatted: formatNumber(num, [1000000000, 1000000, 1000, 1], ['', 'B', 'M', 'K', '', '']),
  };
}

// 列表里的计数与耗时只给三位有效数字: 千以下计数与一秒以下耗时是整数(formatNumber 一律补两位小数, 写成 5.00 不像计数),
// 更大的换成 K/M/B 或 s/m/h。三位有效数字让每列的最长写法固定, 列宽才能按它定。
// 先按三位有效数字舍入, 再按舍入后的值定小数位与是否进档: 99.96K 写成 100K 而不是 100.0K, 59.999s 写成 1.00m。
const sig3 = (x: number) => (x >= 1000 ? Math.round(x) : Number(x.toPrecision(3)));
const fixed3 = (x: number) => x.toFixed(x >= 100 ? 0 : x >= 10 ? 1 : 2);
function compactUnits(num: number, base: string, steps: [number, string][]): { value: string, unit: string } {
  if (Math.round(num) < steps[0][0]) return { value: String(Math.round(num)), unit: base };
  let index = 0;
  while (index + 1 < steps.length && num >= steps[index + 1][0]) index++;
  let value = sig3(num / steps[index][0]);
  if (index + 1 < steps.length && value >= steps[index + 1][0] / steps[index][0]) value = sig3(num / steps[++index][0]);
  return { value: fixed3(value), unit: steps[index][1] };
}
export function compactCount(num: number) {
  return compactUnits(num, '', [[1e3, 'K'], [1e6, 'M'], [1e9, 'B']]);
}
// 耗时一律按秒起写(面板不再出现 ms): 不足一秒写成 0.85s, 更长的换成 m/h。
export function compactTime(ms: number) {
  if (Math.round(ms) < 1000) return { value: (Math.max(ms, 0) / 1000).toFixed(2), unit: 's' };
  return compactUnits(ms, 's', [[1e3, 's'], [6e4, 'm'], [3.6e6, 'h']]);
}
// formatSeconds 把毫秒写成秒: 10 秒内两位小数(0.85s), 100 秒内一位(13.3s), 更长取整。测活、监控与出口耗时共用。
export function formatSeconds(ms: number): string {
  if (!Number.isFinite(ms) || ms < 0) return '—';
  const seconds = ms / 1000;
  return `${seconds.toFixed(seconds < 10 ? 2 : seconds < 100 ? 1 : 0)}s`;
}
export function formatMoney(num: number | undefined): { raw: number, formatted: { value: string, unit: string } } {
  return {
    raw: num ?? 0,
    formatted: formatNumber(num, [1000000000, 1000000, 1000, 1], ['$', 'B$', 'M$', 'K$', '$', '$']),
  };
}

export function formatTime(ms: number | undefined): { raw: number, formatted: { value: string, unit: string } } {
  return {
    raw: ms ?? 0,
    // 不足一秒也写成秒(0.85s), 不再出现 ms。
    formatted: (ms ?? 0) < 1000 ? { value: ((ms ?? 0) / 1000).toFixed(2), unit: 's' } : formatNumber(ms, [86400000, 3600000, 60000, 1000], ['', 'd', 'h', 'm', 's', 'ms']),
  };
}

// formatPercent 把百分比数值格式化为展示字段, 固定两位小数并带上百分号。
// 不复用 formatCount: 它按 1e3/1e6 定标, 而百分比只有 0 到 100, 套进去既会丢掉百分号, 小数位也与其余卡片对不齐。
export function formatPercent(num: number | undefined): { raw: number, formatted: { value: string, unit: string } } {
  return {
    raw: num ?? 0,
    formatted: { value: (num ?? 0).toFixed(2), unit: '%' },
  };
}

// SEGMENT_ACTIVE 是分段切换里选中项的样式: 主题色实心底、白字、一层同色柔影(参考 pdx0325 那类实心胶囊)。
// 写成与 TabsTrigger 默认样式相同的变体前缀, tailwind-merge 才会用它替换默认的浅底, 深色主题同理。
export const SEGMENT_ACTIVE =
    'group-data-[variant=default]/tabs-list:data-[state=active]:bg-primary dark:group-data-[variant=default]/tabs-list:data-[state=active]:bg-primary ' +
    'dark:group-data-[variant=default]/tabs-list:data-[state=active]:border-transparent data-[state=active]:text-primary-foreground ' +
    'group-data-[variant=default]/tabs-list:data-[state=active]:shadow-md group-data-[variant=default]/tabs-list:data-[state=active]:shadow-primary/30';

// CARD_LIFT 是页面上大块卡片的悬停反馈: 轻轻上抬 2px 并加一层柔影, 告诉人这一块可以操作。
// 只给大模块用(分组卡、监控卡、首页卡片); 密集的列表行不加, 否则鼠标划过整屏都在动。系统要求减少动效时不抬。
export const CARD_LIFT =
    'transition-[translate,box-shadow] duration-200 ease-out hover:-translate-y-0.5 hover:shadow-[0_10px_28px_-14px_rgb(0_0_0/0.28)] ' +
    'motion-reduce:transition-none motion-reduce:hover:translate-y-0';
