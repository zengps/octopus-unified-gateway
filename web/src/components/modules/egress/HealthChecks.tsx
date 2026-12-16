import { AlertCircle, AlertTriangle, CheckCircle2, type LucideIcon } from 'lucide-react';
import { useTranslations } from 'use-intl';
import type { EgressCheck, EgressCheckLevel } from '@/api/egress';
import { Badge } from '@/components/ui/badge';

const LEVEL_ORDER: EgressCheckLevel[] = ['bad', 'warn', 'ok'];

// Icon, badge and text share one tone per level, matching the exit-status colours.
const LEVEL_STYLES: Record<EgressCheckLevel, { icon: LucideIcon; badge: string; text: string }> = {
    bad: { icon: AlertCircle, badge: 'border-destructive/30 bg-destructive/10 text-destructive', text: 'text-destructive' },
    warn: { icon: AlertTriangle, badge: 'border-amber-500/30 bg-amber-500/10 text-amber-600 dark:text-amber-400', text: 'text-amber-600 dark:text-amber-400' },
    ok: { icon: CheckCircle2, badge: 'border-emerald-500/30 bg-emerald-500/10 text-emerald-600 dark:text-emerald-400', text: 'text-emerald-600 dark:text-emerald-400' },
};

// HealthChecks 只在有问题时出现: 全部通过时页面标题旁一枚「体检通过」小标签就够了, 不再占一整行。
export function HealthChecks({ checks, worst }: { checks: EgressCheck[]; worst: EgressCheckLevel }) {
    const t = useTranslations('persona');
    const groups = LEVEL_ORDER.map((level) => ({ level, items: checks.filter((check) => check.level === level) })).filter((group) => group.items.length > 0);
    const describe = (check: EgressCheck) => t.has(`checkText.${check.code}`) ? t(`checkText.${check.code}`, check.params ?? {}) : check.text;
    return <section className="space-y-3 rounded-2xl border border-border bg-card p-4 text-card-foreground">
        <h3 className="flex flex-wrap items-center gap-2 text-sm font-medium">
            {t('healthChecks')}
            <Badge variant="outline" className={LEVEL_STYLES[worst].badge}>{t(`checkLevel.${worst}`)}</Badge>
        </h3>
        <div className="space-y-3">
            {groups.map(({ level, items }) => {
                const { icon: Icon, badge, text } = LEVEL_STYLES[level];
                return <div key={level} className="space-y-1.5">
                    <p className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
                        <Icon className={`size-3.5 shrink-0 ${text}`} aria-hidden="true" />
                        {t(`checkLevel.${level}`)}
                        <Badge variant="outline" className={`px-1.5 py-0 text-[10px] tabular-nums ${badge}`}>{items.length}</Badge>
                    </p>
                    <ul className="space-y-1.5">
                        {items.map((check, index) => <li key={index} className="flex items-start gap-2 text-sm">
                            <Icon className={`mt-0.5 size-4 shrink-0 ${text}`} aria-hidden="true" />
                            <div className="min-w-0 space-y-0.5">
                                {/* 内部检查范围 egress 不是给用户看的名称, 不显示。 */}
                                {check.scope && check.scope !== 'egress' && <p className="break-all font-medium">{check.scope}</p>}
                                <p className="break-words text-muted-foreground">{describe(check)}</p>
                            </div>
                        </li>)}
                    </ul>
                </div>;
            })}
        </div>
    </section>;
}
