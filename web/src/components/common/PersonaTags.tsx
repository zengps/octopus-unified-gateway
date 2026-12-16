import { ShieldCheck, ShieldOff } from 'lucide-react';
import ClaudeIcon from '@thesvg/react/claude';
import OpenAIIcon from '@thesvg/react/openai';
import { useTranslations } from 'use-intl';
import { ISOLATION_TONES, PERSONA_TONES, TAG_CLASS, type TagSize, usePersonaLabel } from '@/lib/persona-tags';
import { cn } from '@/lib/utils';

// PersonaIcon 是伪装方式的服务商图标: Codex CLI 用 OpenAI 标, Claude Code 用 Claude 标; 不伪装没有冒充的服务商, 不画图标。
// OpenAI 取 light 变体: 单色、随文字色, 与胶囊同色; Claude 标保留自带的品牌橙。
function PersonaIcon({ persona }: { persona: string }) {
    if (persona === 'codex-cli') return <OpenAIIcon variant="light" aria-hidden="true" width={14} height={14} className="shrink-0" />;
    if (persona === 'claude-code') return <ClaudeIcon aria-hidden="true" width={14} height={14} className="shrink-0" />;
    return null;
}

// PersonaTag 是伪装方式胶囊。给出 isolation 时最前面一枚盾牌: 带勾(玫红)是防关联, 划掉是不防关联, 两种都画出来;
// 其后是服务商图标与名称。不给 isolation 时(旁边另有 IsolationTag)不画盾牌。
export function PersonaTag({ persona, isolation, size = 'sm', title, className }: {
    persona: string;
    isolation?: string;
    size?: TagSize;
    title?: string;
    className?: string;
}) {
    const t = useTranslations('persona');
    const label = usePersonaLabel()(persona);
    const strict = isolation === 'strict';
    const Shield = strict ? ShieldCheck : ShieldOff;
    return <span title={title} className={cn(TAG_CLASS[size], PERSONA_TONES[persona] ?? PERSONA_TONES.none, className)}>
        {isolation !== undefined && <Shield aria-label={strict ? t('strict') : t('standard')} className={cn('size-3.5 shrink-0', strict ? 'text-rose-600 dark:text-rose-300' : 'opacity-70')} />}
        <PersonaIcon persona={persona} />
        <span className="truncate">{label}</span>
    </span>;
}

// IsolationTag 是防关联标签。
export function IsolationTag({ isolation, size = 'sm' }: { isolation: string; size?: TagSize }) {
    const t = useTranslations('persona');
    const strict = isolation === 'strict';
    const Icon = strict ? ShieldCheck : ShieldOff;
    return <span className={cn(TAG_CLASS[size], strict ? ISOLATION_TONES.strict : ISOLATION_TONES.standard)}>
        <Icon className="size-3.5 shrink-0" aria-hidden="true" />
        {strict ? t('strict') : t('standard')}
    </span>;
}
