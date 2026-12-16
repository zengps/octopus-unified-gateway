import { useTranslations } from 'use-intl';

// 伪装方式与防关联的标签配色, 出口页与渠道表单共用, 照 AxonHub 服务商胶囊的样子: 浅底圆角胶囊, 前面是服务商图标。
// Codex CLI 用 OpenAI 的绿, Claude Code 用 Claude 的橙, 不伪装(按客户端原样直发)用中性灰; 组件在 components/common/PersonaTags.tsx。
export const PERSONA_TONES: Record<string, string> = {
    none: 'border-slate-300 bg-slate-100 text-slate-700 dark:border-slate-600 dark:bg-slate-800 dark:text-slate-200',
    'claude-code': 'border-orange-200 bg-orange-50 text-orange-800 dark:border-orange-500/40 dark:bg-orange-500/15 dark:text-orange-200',
    'codex-cli': 'border-emerald-200 bg-emerald-50 text-emerald-700 dark:border-emerald-500/40 dark:bg-emerald-500/15 dark:text-emerald-200',
};
// 防关联玫红; 不防关联是缺省状态, 只描边不上底色。
export const ISOLATION_TONES = {
    strict: 'border-rose-300 bg-rose-50 text-rose-700 dark:border-rose-500/50 dark:bg-rose-500/15 dark:text-rose-200',
    standard: 'border-slate-300 bg-transparent text-slate-600 dark:border-slate-600 dark:text-slate-300',
};

// TAG_CLASS 是标签的外框与字号; 其他同排的状态标签(如「已停用」)用它才能与伪装标签一样高。
export const TAG_CLASS = {
    sm: 'inline-flex shrink-0 items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-sm font-medium',
    xs: 'inline-flex shrink-0 items-center gap-1 rounded-full border px-2 py-0.5 text-xs font-medium',
} as const;

export type TagSize = keyof typeof TAG_CLASS;

// usePersonaLabel 给出伪装方式的显示名; 两种 CLI 用产品名, 不伪装走语言包。
export function usePersonaLabel() {
    const t = useTranslations('persona');
    return (persona: string) => (persona === 'claude-code' ? 'Claude Code' : persona === 'codex-cli' ? 'Codex CLI' : t('none'));
}
