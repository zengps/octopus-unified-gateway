import { Plus, Trash2 } from 'lucide-react';
import { useTranslations } from 'use-intl';
import { type QuotaRule, useQuotaRulePresets } from '@/api/channel';
import { IconButton } from '@/components/common/IconButton';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import type { ChannelFormState } from './state';

// QuotaRules 编辑渠道的额度规则: 上游失败响应命中哪一条, 就把当次用的那把凭据停掉。
// 规则顺序即判定顺序, 命中第一条即止; 故这里不提供排序, 新规则追加在末尾。
// 预设按钮整组覆盖当前规则: 它代表一种成品配置，混着改反而看不出命中哪一条。
export function QuotaRules({ state, setState }: {
    state: ChannelFormState;
    setState: (next: ChannelFormState) => void;
}) {
    const t = useTranslations('channel.form');
    const presets = useQuotaRulePresets();

    const replace = (rules: QuotaRule[]) => setState({ ...state, quota_rules: rules });
    const update = (index: number, patch: Partial<QuotaRule>) =>
        replace(state.quota_rules.map((rule, i) => (i === index ? { ...rule, ...patch } : rule)));

    return (
        <div className="space-y-4 pt-2">
            <p className="text-xs leading-5 text-muted-foreground">{t('quotaRulesHint')}</p>

            {/* 预设: 来自后端, 与判定逻辑同一处维护; 尚未取到时按钮不出现, 而不是先画一个空按钮。 */}
            {(presets.data ?? []).map((preset) => (
                <button
                    key={preset.id}
                    type="button"
                    onClick={() => replace(preset.rules.map((rule) => ({ ...rule })))}
                    className="rounded-xl border border-border px-3 py-1.5 text-xs font-medium transition-colors hover:bg-muted/50"
                >
                    {t(`quotaPreset.${preset.id}`)}
                </button>
            ))}

            <div className="space-y-2">
                <div className="flex items-center justify-between">
                    <Label>{t('quotaRules')}</Label>
                    <IconButton
                        onClick={() => replace([...state.quota_rules, { status: 0, body_contains: '', action: 'disable_key' }])}
                        className="size-9"
                        tip={t('quotaRuleAdd')}
                    >
                        <Plus className="size-4" />
                    </IconButton>
                </div>

                {state.quota_rules.length > 0 && (
                    <div className="flex items-center gap-2 text-xs text-muted-foreground">
                        <span className="w-20 shrink-0">{t('quotaRuleStatus')}</span>
                        <span className="flex-1">{t('quotaRuleBody')}</span>
                        <span className="w-28 shrink-0">{t('quotaRuleAction')}</span>
                        <span className="size-9 shrink-0" />
                    </div>
                )}

                {state.quota_rules.map((rule, index) => (
                    <div key={index} className="flex items-center gap-2">
                        <Input
                            aria-label={t('quotaRuleStatus')}
                            inputMode="numeric"
                            value={rule.status === 0 ? '' : String(rule.status)}
                            placeholder={t('quotaRuleStatusAny')}
                            onChange={(event) => {
                                const digits = event.target.value.replace(/\D/g, '');
                                update(index, { status: digits === '' ? 0 : Number(digits) });
                            }}
                            className="w-20 shrink-0 rounded-xl text-center font-mono text-sm"
                        />
                        <Input
                            aria-label={t('quotaRuleBody')}
                            value={rule.body_contains}
                            placeholder={t('quotaRuleBodyPlaceholder')}
                            onChange={(event) => update(index, { body_contains: event.target.value })}
                            className="flex-1 rounded-xl font-mono text-sm"
                        />
                        {/* 动作是枚举: 目前只有"停用该凭据", 故只读展示, 等后端加了新动作再放开选择。 */}
                        <span className="w-28 shrink-0 truncate rounded-xl border border-border px-2 py-1.5 text-xs text-muted-foreground">
                            {t('quotaActionDisableKey')}
                        </span>
                        <IconButton
                            onClick={() => replace(state.quota_rules.filter((_, i) => i !== index))}
                            className="size-9 hover:text-destructive"
                            tip={t('delete')}
                        >
                            <Trash2 className="size-4" />
                        </IconButton>
                    </div>
                ))}
            </div>
        </div>
    );
}