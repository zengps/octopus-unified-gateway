import { useState } from 'react';
import { Candy, Check, Pencil, Trash2, X, Zap } from 'lucide-react';
import { useTranslations } from 'use-intl';
import { toast } from 'sonner';
import {
    useDeleteScheduledProbe,
    useProbeScheduledIQNow,
    useProbeScheduledNow,
    useUpdateScheduledProbe,
    type ScheduledProbe,
    type ScheduledProbeInput,
} from '@/api/scheduled-probe';
import type { Group } from '@/api/group';
import type { LLMInfo } from '@/api/model';
import { Switch } from '@/components/ui/switch';
import { IconButton } from '@/components/common/IconButton';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { getModelIcon } from '@/lib/model-icons';
import { cn } from '@/lib/utils';
import { describeWindow } from './format';
import { RowList } from './RowList';
import {
    MorphingDialog,
    MorphingDialogContainer,
    MorphingDialogContent,
    MorphingDialogTitle,
    MorphingDialogTrigger,
} from '@/components/ui/morphing-dialog';
import { EditDialogContent } from './Edit';

// toInput 把任务还原为编辑时提交的体：更新是整体替换，未列出的字段会被清空。
// enabled 交给调用方传入：开关在卡片上，表单本身不参与启停，否则勾一下框又被表单悄悄关掉。
function toInput(probe: ScheduledProbe, enabled: boolean): ScheduledProbeInput {
    return {
        name: probe.name,
        targets: probe.targets,
        interval_minutes: probe.interval_minutes,
        enabled,
        iq_disabled: probe.iq_disabled,
        weekdays: probe.weekdays,
        start_hour: probe.start_hour,
        end_hour: probe.end_hour,
    };
}

// Item 展示一条模型监控任务：一个自定义名字下挂多张卡片，每张卡片一条凭据。
// 三个控制按钮(图标的测一次 / 编辑 / 删除)与启用开关排在同一行；编辑弹窗由卡片自身管理。
export function Item({ probe, now, groups, models }: { probe: ScheduledProbe; now: number; groups: Group[]; models: LLMInfo[] }) {
    const t = useTranslations('scheduledProbe');
    const updateProbe = useUpdateScheduledProbe();
    const deleteProbe = useDeleteScheduledProbe();
    const probeNow = useProbeScheduledNow();
    const probeIQ = useProbeScheduledIQNow();
    const [confirmDelete, setConfirmDelete] = useState(false);

    const window = describeWindow(probe, t);
    // 图标按任务实际监控的模型取: 任务名是自定义的(常是站名, 如「林夕」), 拿它匹配会全部落到默认的 OpenAI 图标。
    const { Icon, className: iconClassName, color: brandColor } = getModelIcon(probe.targets?.[0]?.model_name ?? probe.name);
    const titleHint = `${probe.name} · ${t('intervalValue', { minutes: probe.interval_minutes })} · ${window}`;

    const handleEnableChange = (checked: boolean) => {
        updateProbe.mutate({ ...toInput(probe, checked), id: probe.id }, {
            onSuccess: () => toast.success(checked ? t('enabled') : t('disabled')),
            onError: (error) => toast.error(error.message),
        });
    };

    const handleCandyChange = (checked: boolean) => {
        updateProbe.mutate({ ...toInput(probe, probe.enabled), iq_disabled: !checked, id: probe.id }, {
            onSuccess: () => toast.success(t('toast.updated')),
            onError: (error) => toast.error(error.message),
        });
    };

    const handleConfirmDelete = () => {
        deleteProbe.mutate(probe.id, {
            onSuccess: () => {
                setConfirmDelete(false);
                toast.success(t('toast.deleted'));
            },
            onError: (error) => {
                setConfirmDelete(false);
                toast.error(error.message);
            },
        });
    };

    const handleProbeAll = () => {
        probeNow.mutate(probe.id, {
            onSuccess: (rows) => {
                const failed = rows.filter((row) => !row.ok);
                if (failed.length === 0) {
                    toast.success(t('toast.probeDone'));
                    return;
                }
                toast.error(t('toast.probeFailed', { message: failed[0]!.message }), {
                    description: failed.length > 1 ? t('toast.probePartialFailed', { count: failed.length }) : undefined,
                });
            },
            onError: (error) => toast.error(error.message),
        });
    };

    const handleProbeIQ = () => {
        probeIQ.mutate(probe.id, {
            onSuccess: (rows) => {
                const normal = rows.filter((row) => row.iq_asked && row.iq_correct).length;
                const dumb = rows.filter((row) => row.iq_asked && !row.iq_correct).length;
                const failed = rows.length - normal - dumb;
                const summary = t('toast.iqDone', { normal, dumb });
                const description = failed > 0 ? t('toast.iqPartialFailed', { count: failed }) : undefined;
                if (dumb === 0 && failed === 0) toast.success(summary);
                else if (dumb > 0) toast.warning(summary, { description });
                else toast.error(summary, { description });
            },
            onError: (error) => toast.error(error.message),
        });
    };

    return (
        <section className={cn('@container/monitor flex min-w-0 flex-col gap-2.5', probe.rows.length <= 1
            ? '' : probe.rows.length === 2
                ? '@2xl/monitorPage:col-span-2'
                : '@2xl/monitorPage:col-span-2 @[1200px]/monitorPage:col-span-3')}>
            <div className="flex items-center gap-1.5 px-0.5">
                <Icon aria-hidden="true" className={cn('size-5 shrink-0', iconClassName)} style={{ color: brandColor }} />
                <Tooltip>
                    <TooltipTrigger asChild>
                        <span className="min-w-0 flex-1 truncate text-sm font-semibold leading-tight">{probe.name}</span>
                    </TooltipTrigger>
                    <TooltipContent side="top" sideOffset={10} align="start">{titleHint}</TooltipContent>
                </Tooltip>

                <div className="flex shrink-0 items-center gap-0.5">
                    <IconButton
                        onClick={handleProbeAll}
                        disabled={probeNow.isPending || probe.rows.length === 0}
                        tip={t('probeNow')}
                        aria-label={t('probeNow')}
                        className="size-7"
                    >
                        <Zap className={cn('size-3.5', probeNow.isPending && 'animate-pulse')} />
                    </IconButton>
                    <IconButton
                        onClick={handleProbeIQ}
                        disabled={probeIQ.isPending || probe.rows.length === 0}
                        tip={t('iqNow')}
                        aria-label={t('iqNow')}
                        className="size-7"
                    >
                        <Candy className={cn('size-3.5', probeIQ.isPending && 'animate-pulse')} />
                    </IconButton>
                    <MorphingDialog>
                        <IconButton asChild tip={t('edit')} className="size-7">
                            <MorphingDialogTrigger aria-label={t('edit')}>
                                <Pencil className="size-3.5" />
                            </MorphingDialogTrigger>
                        </IconButton>
                        <MorphingDialogContainer>
                            <MorphingDialogContent
                                className="relative flex h-[calc(100dvh-2rem)] w-screen max-w-full flex-col overflow-hidden rounded-3xl bg-card px-4 py-3 text-card-foreground md:h-auto md:max-h-[calc(100vh-2rem)] md:max-w-3xl md:px-6 md:py-4"
                            >
                                <MorphingDialogTitle className="shrink-0">{t('editTitle', { name: probe.name })}</MorphingDialogTitle>
                                <EditDialogContent initial={probe} />
                            </MorphingDialogContent>
                        </MorphingDialogContainer>
                    </MorphingDialog>
                    {confirmDelete ? (
                        <>
                            <IconButton onClick={() => setConfirmDelete(false)} tip={t('cancel')} aria-label={t('cancel')} className="size-7">
                                <X className="size-3.5" />
                            </IconButton>
                            <IconButton
                                onClick={handleConfirmDelete}
                                disabled={deleteProbe.isPending}
                                tip={t('confirmDelete')}
                                aria-label={t('confirmDelete')}
                                className="size-7 text-destructive hover:text-destructive/70"
                            >
                                <Check className="size-3.5" />
                            </IconButton>
                        </>
                    ) : (
                        <IconButton
                            onClick={() => setConfirmDelete(true)}
                            disabled={deleteProbe.isPending}
                            tip={t('delete')}
                            aria-label={t('delete')}
                            className="size-7 hover:text-destructive"
                        >
                            <Trash2 className="size-3.5" />
                        </IconButton>
                    )}
                    <Switch
                        checked={probe.enabled}
                        onCheckedChange={handleEnableChange}
                        disabled={updateProbe.isPending || deleteProbe.isPending}
                        aria-label={t('enable')}
                    />
                </div>
            </div>
            <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 px-0.5 text-xs text-muted-foreground">
                <span className="min-w-0 flex-1 truncate" title={titleHint}>{t('intervalValue', { minutes: probe.interval_minutes })} · {window}</span>
                <label className="flex shrink-0 cursor-pointer items-center gap-1.5" title={t('form.iqHint')}>
                    {t('form.iq')}
                    <Switch checked={!probe.iq_disabled} onCheckedChange={handleCandyChange} disabled={updateProbe.isPending || deleteProbe.isPending} aria-label={t('form.iq')} />
                </label>
            </div>

            <RowList probeId={probe.id} rows={probe.rows} now={now} groups={groups} models={models} enabled={probe.enabled} inWindow={probe.in_window} />
        </section>
    );
}
