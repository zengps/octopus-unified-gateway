import { memo, useState, useMemo, useCallback, useEffect, useRef, type MouseEvent, type ReactNode } from 'react';
import { Activity, Candy, Check, ChevronDown, HeartPulse, LoaderCircle, Pencil, Trash2, X } from 'lucide-react';
import { type Group, type GroupMode, type GroupUpdateRequest, probeDeadline, useDeleteGroup, useUpdateGroup, useProbeGroup, useSetGroupItemDisabled, useProbeGroupIQ, useProbeGroupItem, useProbeGroupItemIQ } from '@/api/group';
import { useMonitorGroup, useScheduledProbeList } from '@/api/scheduled-probe';
import { useTranslations } from 'use-intl';
import { toast } from 'sonner';
import { cn, CARD_LIFT } from '@/lib/utils';
import { CopyIconButton } from '@/components/common/CopyButton';
import { IconButton } from '@/components/common/IconButton';
import { Button } from '@/components/ui/button';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { SortableHandle, type SortableRow } from '@/components/common/sortable';
import type { SelectedMember } from './ItemList';
import { usableFirst } from './utils';
import { MemberList } from './ItemList';
import { GroupEditor, type GroupEditorValues } from './Editor';
import {
    MorphingDialog,
    MorphingDialogContainer,
    MorphingDialogContent,
    MorphingDialogDescription,
    MorphingDialogTrigger,
    useMorphingDialog,
} from '@/components/ui/morphing-dialog';

// GroupCardShell 是分组卡的容器: 卡面单击即展开或收起成员列表。
// 分组动辄十几个、成员动辄六十几行的日子里, 十几张卡全摊开就是上千行 DOM, 又长又卡;
// 折起来只剩头部与一行摘要, 要翻哪一组一眼就够。编辑仍走头部那颗铅笔, 不再靠点整张卡误触打开。
// 划选文字后的那一下点击由外层 pressProps 吞掉, 所以复制名字不会顺手把卡展开或收起。
function GroupCardShell({ className, onToggle, children }: { className: string; onToggle: () => void; children: ReactNode }) {
    const toggle = (event: MouseEvent<HTMLElement>) => {
        if (!(event.target instanceof Element)) return;
        // 卡里的成员行各有去处(点选当前成员); 外层那条网格拖动行包着整张卡, 它不算"卡里的行"。
        const row = event.target.closest('[data-sortable-row]');
        if (row && event.currentTarget.contains(row)) return;
        if (event.target.closest('button, a[href], input, textarea, select, label, [role="button"], [role="switch"], [role="checkbox"], [role="combobox"], [role="slider"], [role="dialog"]')) return;
        onToggle();
    };
    return <article className={className} onClick={toggle}>{children}</article>;
}

interface EditDialogContentProps {
    group: Group;
    displayMembers: SelectedMember[];
    isSubmitting: boolean;
    onSubmit: (values: GroupEditorValues, onDone?: () => void) => void;
}

function EditDialogContent({ group, displayMembers, isSubmitting, onSubmit }: EditDialogContentProps) {
    const { setIsOpen } = useMorphingDialog();
    const t = useTranslations('group');
    return (
        <MorphingDialogDescription className="flex-1 min-h-0 overflow-hidden">
            <GroupEditor
                key={`edit-group-${group.id}`}
                initial={{
                    name: group.name,
                    mode: group.mode,
                    relay_config: group.relay_config,
                    members: displayMembers,
                }}
                submitText={t('detail.actions.save')}
                submittingText={t('create.submitting')}
                isSubmitting={isSubmitting}
                onCancel={() => setIsOpen(false)}
                onSubmit={(v) => onSubmit(v, () => setIsOpen(false))}
            />
        </MorphingDialogDescription>
    );
}

// 路由模式的两档, 顺序即分段开关从左到右的顺序。
const GROUP_MODES: GroupMode[] = ['manual', 'failover'];

// 按住卡面空白处或头部拖柄拖动整张卡; 它属于分组网格自己的拖动上下文, 卡内成员行按在行上拖的是成员行。

// GroupCard 在分组网格里展示一个分组: 头部一行是名称、路由模式、监控与管理动作, 下面默认收起,
// 只剩一行摘要(成员数、当前跑的成员、测活结论计数); 点卡面或右侧折标才展开完整成员列表。
// 头部控制区按卡片实际宽度响应: 窄卡收起长标签, 宽卡保留完整文字。
export const GroupCard = memo(function GroupCard({ group, now, sortable }: { group: Group; now: number; sortable?: SortableRow }) {
    const t = useTranslations('group');
    const updateGroup = useUpdateGroup();
    const activateItem = useUpdateGroup(); // 与配置提交分开持有: 共用一个实例会让点选成员点亮编辑弹窗的提交态。
    const deleteGroup = useDeleteGroup();

    const updateMode = useUpdateGroup(); // 与配置提交和点选成员分开持有: 三者的 pending 各自驱动不同控件。

    const [confirmDelete, setConfirmDelete] = useState(false);
    // 展开状态只在本机: 分组卡默认折起来, 想看成员再点开。
    // 不落偏好也不进后端: 它只影响这一屏的观感, 与路由无关, 刷新后回到默认折叠即可。
    const [expanded, setExpanded] = useState(false);
    const isDragging = useRef(false);

    // 成员的名称, 所属渠道与可用性由后端随分组给出, 此处只做展示形状的转换。
    // 不可用的成员同样列出: 否则用户看不到它的存在也就无法移除; 但它们沉到列表末尾 —— 顺序即优先级,
    // 用不了的成员占着前面的位置只会让人误以为它在排队。停用/启用的开关一拨, 下一帧它就自己归位。
    const displayMembers = useMemo((): SelectedMember[] =>
        usableFirst((group.items || []).map((item) => ({
            id: String(item.channel_grant_id),
            channel_grant_id: item.channel_grant_id,
            name: item.model_name,
            enabled: item.available,
            disabled: item.disabled,
            channel_id: item.channel_id,
            channel_name: item.channel_name,
            key_name: item.key_name,
            protocols: item.protocols,
            item_id: item.id,
        }))),
        [group.items]
    );

    // 本地副本只为拖动服务: 落点后先按新顺序渲染, 服务端回来的分组再覆盖它; 拖动途中不被推送打断。
    // 初值直接取当前成员: 列表常驻, 首帧若是空数组会先闪一下空态。
    const [members, setMembers] = useState<SelectedMember[]>(displayMembers);
    useEffect(() => {
        if (!isDragging.current) setMembers([...displayMembers]);
    }, [displayMembers]);

    // 摘要行: 测活结论仍在有效期内的通过数与失败数、本组停用的成员数, 以及此刻在跑的成员。
    // 都从 group 现算, 不另存一份状态 —— 推送一到就跟着变, 展开后的成员行与它读的是同一份数据。
    const summary = useMemo(() => {
        let ok = 0;
        let failed = 0;
        let off = 0;
        for (const item of group.items || []) {
            if (item.disabled || !item.available) off += 1;
            const probe = group.runtime.probes?.[item.id];
            if (!probe || now >= probeDeadline(probe)) continue;
            if (probe.ok) ok += 1;
            else failed += 1;
        }
        const active = (group.items || []).find((item) => item.id === group.runtime.current_item_id);
        return { ok, failed, off, active };
    }, [group.items, group.runtime.current_item_id, group.runtime.probes, now]);

    const onSuccess = useCallback(() => toast.success(t('toast.updated')), [t]);
    const onError = useCallback((error: Error) => toast.error(t('toast.updateFailed'), { description: error.message }), [t]);

    const handleDragStart = useCallback(() => { isDragging.current = true; }, []);
    const handleDragFinish = useCallback(() => { isDragging.current = false; }, []);

    // 成员为整体替换, 拖拽与移除都直接提交当前排列, 优先级由提交顺序决定。
    // 提交前按可用性分段: 拖到停用成员下面也压不过"用不了就不排队", 落库的顺序与卡上看到的一致。
    const submitMembers = useCallback((next: SelectedMember[]) => {
        updateGroup.mutate(
            { id: group.id, items: usableFirst(next).map((m) => ({ channel_grant_id: m.channel_grant_id })) },
            { onSuccess, onError },
        );
    }, [group.id, updateGroup, onSuccess, onError]);

    const handleRemoveMember = useCallback((id: string) => {
        submitMembers(members.filter((m) => m.id !== id));
    }, [members, submitMembers]);

    // 点选成员在两种模式下语义不同: 手动模式指定当前成员, 故障转移模式强制优先使用该成员。
    // 两者都以"再点一次即取消"处理, 提交 0。
    const handleActivate = useCallback((itemId: number) => {
        if (activateItem.isPending) return;
        const payload: GroupUpdateRequest & { id: number } = { id: group.id };
        if (group.mode === 'manual') {
            payload.active_item_id = itemId === group.runtime.current_item_id ? 0 : itemId;
        } else {
            payload.pinned_item_id = itemId === group.pinned_item_id ? 0 : itemId;
        }
        activateItem.mutate(payload, { onSuccess, onError });
    }, [activateItem, group.id, group.mode, group.pinned_item_id, group.runtime.current_item_id, onError, onSuccess]);

    // 快捷切换路由模式; 点当前模式不提交。
    const handleModeChange = useCallback((value: GroupMode) => {
        if (value === group.mode || updateMode.isPending) return;
        updateMode.mutate({ id: group.id, mode: value }, { onSuccess, onError });
    }, [group.id, group.mode, updateMode, onSuccess, onError]);

    // 测活（体检）：拿最小的一次真实上游调用问一句"这个成员此刻通不通"。
    // 结论由后端写进路由状态并经事件流广播，前端不落本地副本 —— 单条与一键共用同一份结论展示。
    const probeOne = useProbeGroupItem();
    const probeAll = useProbeGroup();
    // 糖果测试（智商）：同一个落点、同一种结论结构，只是问的问题从基础测活的问候换成了一道要算的题。
    // 与测活分成两个 mutation 是有意的：点心跳和点糖果是两件不同的事，
    // 共用一个 isPending 会让糖果转圈时心跳按钮也跟着变灰。
    const probeIQOne = useProbeGroupItemIQ();
    const probeIQAll = useProbeGroupIQ();

    // 开启模型监控：把本分组下的模型按 (渠道, 模型) 归并后加进「模型监控」页。
    // 标题取分组名（分组名就是它对外提供的模型名），配置取默认值：用户要的是"盯上这些通道"，
    // 间隔与时段在监控页上还能改，先按默认值起手比先弹一张表单更省事。
    const monitorGroup = useMonitorGroup();
    const { data: monitorTasks } = useScheduledProbeList();
    // 名称匹配只表示已经加入监控, 是否运行还要看任务的 enabled。
    const monitorTask = (monitorTasks ?? []).find((task) => task.name === group.name);
    const isMonitored = monitorTask !== undefined;
    // 正在测活的成员集合。只做按钮级反馈，不设全局串行锁：后端一条与一键是各自独立的一次调用，
    // 用户点第二个成员不应该被第一条挡住。
    const [probingItemIds, setProbingItemIds] = useState<Set<number>>(() => new Set());
    const markProbing = useCallback((itemId: number, on: boolean) => {
        setProbingItemIds((previous) => {
            const next = new Set(previous);
            if (on) next.add(itemId);
            else next.delete(itemId);
            return next;
        });
    }, []);

    const handleProbe = useCallback((itemId: number) => {
        markProbing(itemId, true);
        probeOne.mutate(
            { groupId: group.id, itemId },
            {
                onError: (error) => toast.error(t('toast.probeFailed'), { description: error.message }),
                onSettled: () => markProbing(itemId, false),
            },
        );
    }, [group.id, probeOne, markProbing, t]);

    // 正在跑糖果测试的成员集合。与测活的集合各存一份: 两条请求互不相干,
    // 合成一个集合会让"糖果转圈"顺手把心跳按钮也按下去。
    const [probingIQItemIds, setProbingIQItemIds] = useState<Set<number>>(() => new Set());
    const markProbingIQ = useCallback((itemId: number, on: boolean) => {
        setProbingIQItemIds((previous) => {
            const next = new Set(previous);
            if (on) next.add(itemId);
            else next.delete(itemId);
            return next;
        });
    }, []);

    // handleProbeIQ 问单个成员一道智商题。
    // 三档分说: 没答上话(请求失败)既不是正常也不是降智 —— 后端这时不返回判分结论,
    // 所以只有拿到 iq 才能说"它笨"; 答错用 warning, 因为这是"模型变笨了"这个观察, 不是一次失败的操作。
    const handleProbeIQ = useCallback((itemId: number) => {
        markProbingIQ(itemId, true);
        probeIQOne.mutate(
            { groupId: group.id, itemId },
            {
                onSuccess: (result) => {
                    if (!result.iq) {
                        toast.error(t('toast.probeIQFailed'), { description: result.message || undefined });
                        return;
                    }
                    const conclusion = result.iq.correct
                        ? t('card.iqNormalHint', { answer: result.iq.answer })
                        : result.iq.answer === ''
                            ? t('card.iqDumbNoAnswerHint')
                            : t('card.iqDumbHint', { answer: result.iq.answer });
                    if (result.iq.correct) toast.success(conclusion);
                    else toast.warning(conclusion);
                },
                onError: (error) => toast.error(t('toast.probeFailed'), { description: error.message }),
                onSettled: () => markProbingIQ(itemId, false),
            },
        );
    }, [group.id, probeIQOne, markProbingIQ, t]);

    // 一键糖果测试: 不传成员即问全部。
    // 分三档数而不是"通/不通": 没答上话的既不是正常也不是降智, 混进任何一档都是假结论;
    // 有降智时用 warning 而不是 error —— 降智是观察结果, 不是这次操作失败了。
    const handleProbeIQAll = useCallback(() => {
        probeIQAll.mutate({ groupId: group.id }, {
            onSuccess: (results) => {
                if (results.length === 0) return;
                const dumb = results.filter((result) => result.iq && !result.iq.correct).length;
                const normal = results.filter((result) => result.iq?.correct).length;
                const failed = results.length - normal - dumb;
                const summary = t('toast.probeIQDone', { normal, dumb });
                const description = failed > 0 ? t('toast.probeIQPartialFailed', { count: failed }) : undefined;
                if (dumb > 0) toast.warning(summary, { description });
                else if (failed > 0) toast.error(summary, { description });
                else toast.success(summary);
            },
            onError: (error) => toast.error(t('toast.probeFailed'), { description: error.message }),
        });
    }, [group.id, probeIQAll, t]);

    // 一键测活：不传成员即测全部。结论本身由后端推送，这里只汇报"几条通几条不通"。
    const handleProbeAll = useCallback(() => {
        probeAll.mutate({ groupId: group.id }, {
            onSuccess: (results) => {
                const failed = results.filter((result) => !result.ok).length;
                if (results.length === 0) return;
                if (failed === 0) toast.success(t('toast.probeAllOk', { count: results.length }));
                else toast.warning(t('toast.probeAllPartial', { ok: results.length - failed, failed }));
            },
            onError: (error) => toast.error(t('toast.probeFailed'), { description: error.message }),
        });
    }, [group.id, probeAll, t]);

    // 成员开关: 只在本组停用或启用这个成员; 结果经返回值与事件流写回, 不做乐观更新, 失败时开关停在原处。
    const setItemDisabled = useSetGroupItemDisabled();
    const handleToggleDisabled = useCallback((itemId: number, disabled: boolean) => {
        setItemDisabled.mutate({ groupId: group.id, itemId, disabled }, {
            onError: (error) => toast.error(t('toast.memberSwitchFailed'), { description: error.message }),
        });
    }, [group.id, setItemDisabled, t]);

    // 开启模型监控：标题取分组名，配置取默认值（间隔 10 分钟、工作日 08:00–20:00）。
    // 传成员而不是折算好的目标：折算要用到"某 (渠道, 模型) 下有哪些凭据"，那份候选列表在 hook 里取，
    // 由它算 excluded_keys 才能保证只监控分组里真正用到的那几条凭据。
    // 成功后只提示，不跳转：用户可能想连着给几个分组都点上，跳走反而打断这一串动作。
    const handleMonitor = useCallback(() => {
        monitorGroup.mutate({ name: group.name, items: group.items }, {
            onSuccess: (result) => {
                if (result.created) toast.success(t('toast.monitorCreated', { name: result.name, count: result.addedTargets }));
                else if (result.addedTargets > 0) toast.success(t('toast.monitorMerged', { name: result.name, count: result.addedTargets }));
                else if (result.narrowedTargets > 0) toast.success(t('toast.monitorNarrowed', { name: result.name, count: result.narrowedTargets }));
                else toast.info(t('toast.monitorExists', { name: result.name }));
            },
            onError: (error) => toast.error(t('toast.monitorFailed'), { description: error.message }),
        });
    }, [group.name, group.items, monitorGroup, t]);

    const handleSubmitEdit = useCallback((values: GroupEditorValues, onDone?: () => void) => {
        const payload: GroupUpdateRequest & { id: number } = { id: group.id };

        if (values.name !== group.name) payload.name = values.name;
        if (values.mode !== group.mode) payload.mode = values.mode;
        if (
            values.relay_config.member_max_attempts !== group.relay_config.member_max_attempts ||
            values.relay_config.member_retry_interval_seconds !== group.relay_config.member_retry_interval_seconds ||
            values.relay_config.member_non_stream_response_timeout_seconds !== group.relay_config.member_non_stream_response_timeout_seconds ||
            values.relay_config.member_stream_first_event_timeout_seconds !== group.relay_config.member_stream_first_event_timeout_seconds ||
            values.relay_config.member_stream_total_timeout_seconds !== group.relay_config.member_stream_total_timeout_seconds ||
            values.relay_config.member_cooldown_seconds !== group.relay_config.member_cooldown_seconds ||
            values.relay_config.member_affinity_seconds !== group.relay_config.member_affinity_seconds ||
            values.relay_config.reasoning_filter !== group.relay_config.reasoning_filter ||
            values.relay_config.hold_on_total_failure !== group.relay_config.hold_on_total_failure
        ) payload.relay_config = values.relay_config;
        // 成员集合与顺序有任一处不同就整体提交; 后端按授权主键匹配, 已有成员保留其主键与统计。
        const nextGrantIDs = values.members.map((m) => m.channel_grant_id);
        const currentGrantIDs = (group.items || []).map((item) => item.channel_grant_id);
        if (nextGrantIDs.length !== currentGrantIDs.length || nextGrantIDs.some((id, i) => id !== currentGrantIDs[i])) {
            payload.items = nextGrantIDs.map((channel_grant_id) => ({ channel_grant_id }));
        }

        if (Object.keys(payload).length === 1) {
            onDone?.();
            return;
        }

        updateGroup.mutate(payload, {
            onSuccess: () => {
                onSuccess();
                onDone?.();
            },
            onError,
        });
    }, [group.id, group.items, group.mode, group.name, group.relay_config, onSuccess, onError, updateGroup]);

    return (
        <MorphingDialog>
        <GroupCardShell onToggle={() => setExpanded((value) => !value)} className={cn('@container/card h-full rounded-2xl border border-border bg-card px-4 py-3 text-card-foreground', CARD_LIFT)}>
            {/* 头部: 名称与卡片拖柄在左, 状态与管理在右。
                卡片宽约 540px, 头部控件占掉大半; 容器查询以卡片实际宽度为准, 两列布局同样成立:
                3xl(48rem) 以下控区收起标签只剩图标, md(28rem) 以下控区再折到第二行。
                拖柄是唯一的拖动起手, 单击卡面空白处展开或收起成员列表(成员区标题栏那颗折标也做同一件事)。 */}
            <header className="flex flex-wrap items-center gap-x-3 gap-y-2">
                {sortable && (
                    <SortableHandle
                        label={t('card.reorder')}
                        row={sortable}
                        className="-ml-1 p-1"
                        iconClassName="size-4"
                    />
                )}
                <Tooltip>
                    <TooltipTrigger asChild>
                        <h3 className="min-w-24 flex-1 truncate text-base font-semibold">{group.name}</h3>
                    </TooltipTrigger>
                    <TooltipContent key={group.name} side="top" sideOffset={10} align="start">
                        {group.name}
                    </TooltipContent>
                </Tooltip>

                <div className="flex min-w-0 flex-wrap items-center gap-2 max-@md/card:order-first max-@md/card:w-full">
                    {/* 路由模式: 两档并排、当前档点亮, 不必先读图标再猜当前是哪一种; 点另一档即切换。
                        样式与渠道统计弹窗里的排序切换同一套。 */}
                    <Tooltip>
                        <TooltipTrigger asChild>
                            <div role="group" aria-label={t('form.mode')} className="flex shrink-0 items-center gap-0.5 rounded-xl bg-muted p-0.5 text-[11px] @3xl/card:text-xs">
                                {GROUP_MODES.map((mode) => (
                                    <button
                                        key={mode}
                                        type="button"
                                        onClick={() => handleModeChange(mode)}
                                        disabled={updateMode.isPending}
                                        aria-pressed={group.mode === mode}
                                        className={cn(
                                            'rounded-lg px-2.5 py-1 transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:opacity-50',
                                            group.mode === mode
                                                ? 'bg-card font-medium text-card-foreground shadow-sm'
                                                : 'text-muted-foreground hover:text-foreground',
                                        )}
                                    >
                                        {t(mode === 'manual' ? 'form.manual' : 'form.failover')}
                                    </button>
                                ))}
                            </div>
                        </TooltipTrigger>
                        <TooltipContent side="top" sideOffset={8} className="max-w-xs">{t('form.modeHint')}</TooltipContent>
                    </Tooltip>

                    {/* 监控按钮显示任务的启停状态, 点击仍只负责创建或补齐成员; 启停由模型监控页管理。 */}
                    <Tooltip>
                        <TooltipTrigger asChild>
                            <Button
                                type="button"
                                size="xs"
                                variant="outline"
                                onClick={handleMonitor}
                                disabled={monitorGroup.isPending || group.items.length === 0}
                                className={cn('rounded-lg', monitorTask?.enabled && 'text-primary')}
                            >
                                {monitorGroup.isPending
                                    ? <LoaderCircle className="animate-spin" />
                                    : <Activity />}
                                {/* 两列卡片放不下"开启模型监控"这类长标签, 3xl 以下收起为纯图标; 提示里仍有全文。 */}
                                <span className="hidden @3xl/card:inline">
                                    {t(isMonitored ? monitorTask.enabled ? 'card.monitoring' : 'card.monitorPaused' : 'card.monitor')}
                                </span>
                            </Button>
                        </TooltipTrigger>
                        <TooltipContent side="top" sideOffset={8} className="max-w-xs">
                            {isMonitored ? t(monitorTask.enabled ? 'card.monitorOnHint' : 'card.monitorPausedHint') : t('card.monitorHint')}
                        </TooltipContent>
                    </Tooltip>

                    <span aria-hidden="true" className="mx-1 h-4 w-px bg-border" />

                    <div className="flex shrink-0 items-center gap-0.5">
                        {/* 弹窗的上下文在整张卡外层(GroupCardShell 单击也能打开); trigger 自身渲染 motion.div 承担弹窗形变, 故由它出元素, IconButton 只补样式。 */}
                            <IconButton asChild className="size-7">
                                <MorphingDialogTrigger>
                                    <Pencil className="size-4" />
                                </MorphingDialogTrigger>
                            </IconButton>

                            <MorphingDialogContainer>
                                <MorphingDialogContent
                                    className="relative w-screen max-w-full md:max-w-5xl bg-card text-card-foreground px-4 py-3 md:px-6 md:py-4 rounded-3xl h-[calc(100dvh-2rem)] md:h-[calc(100vh-2rem)] flex flex-col overflow-hidden"
                                >
                                    <EditDialogContent
                                        group={group}
                                        displayMembers={displayMembers}
                                        isSubmitting={updateGroup.isPending}
                                        onSubmit={handleSubmitEdit}
                                    />
                                </MorphingDialogContent>
                            </MorphingDialogContainer>

                        {/* CopyIconButton 自带按钮元素与复制成功的图标切换, 故以 asChild 交给它渲染。 */}
                        <IconButton asChild className="size-7">
                            <CopyIconButton
                                text={group.name}
                                copyIconClassName="size-4"
                                checkIconClassName="size-4 text-primary"
                            />
                        </IconButton>

                        {/* 删除确认与渠道、模型监控同一套: 垃圾桶换成取消与确认两个紧邻的按钮,
                            整宽区块里不再拉出横贯标题的红条。确认用危险色, 仍需第二次点击才删除。 */}
                        {confirmDelete ? (
                            <>
                                <IconButton
                                    onClick={() => setConfirmDelete(false)}
                                    tip={t('detail.actions.cancel')}
                                    aria-label={t('detail.actions.cancel')}
                                    className="size-7"
                                >
                                    <X className="size-4" />
                                </IconButton>
                                <IconButton
                                    onClick={() => deleteGroup.mutate(group.id, { onSuccess: () => toast.success(t('toast.deleted')) })}
                                    disabled={deleteGroup.isPending}
                                    tip={t('detail.actions.confirmDelete')}
                                    aria-label={t('detail.actions.confirmDelete')}
                                    className="size-7 text-destructive hover:text-destructive/70"
                                >
                                    <Check className="size-4" />
                                </IconButton>
                            </>
                        ) : (
                            <IconButton onClick={() => setConfirmDelete(true)} className="size-7 hover:text-destructive">
                                <Trash2 className="size-4" />
                            </IconButton>
                        )}
                    </div>
                </div>
            </header>

            {/* 折着的时候这一行就是全部内容: 成员数、停用数、仍有效的测活结论(绿通过、红失败)、此刻在跑的成员。
                全是普通文字, 能划选复制; 展开与收起靠右侧那颗折标或单击卡面空白处。 */}
            <div className="mt-2.5 flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 rounded-xl bg-muted/40 py-1 pl-3 pr-1 text-xs text-muted-foreground">
                <span className="tabular-nums"><span className="font-medium text-foreground">{members.length}</span> {t('card.summary.members')}</span>
                {summary.off > 0 && <span className="tabular-nums">{t('card.summary.off', { count: summary.off })}</span>}
                {(summary.ok > 0 || summary.failed > 0) && (
                    <span className="flex items-center gap-2 tabular-nums" title={t('card.summary.verdicts', { ok: summary.ok, failed: summary.failed })}>
                        {summary.ok > 0 && <span className="flex items-center gap-1"><span aria-hidden="true" className="size-1.5 rounded-full bg-emerald-500" />{summary.ok}</span>}
                        {summary.failed > 0 && <span className="flex items-center gap-1"><span aria-hidden="true" className="size-1.5 rounded-full bg-red-500" />{summary.failed}</span>}
                    </span>
                )}
                {summary.active && (
                    <span className="min-w-0 truncate" title={`${summary.active.channel_name} · ${summary.active.key_name} · ${summary.active.model_name}`}>
                        {t('card.summary.active', { name: `${summary.active.channel_name} · ${summary.active.key_name}` })}
                    </span>
                )}
                <IconButton
                    onClick={() => setExpanded((value) => !value)}
                    aria-expanded={expanded}
                    tip={expanded ? t('card.collapseHint') : t('card.expandHint')}
                    aria-label={expanded ? t('card.collapseHint') : t('card.expandHint')}
                    className="ml-auto size-6 shrink-0"
                >
                    <ChevronDown className={cn('size-4 transition-transform duration-200', expanded && 'rotate-180')} />
                </IconButton>
            </div>

            {/* 成员区与编辑弹窗里的「成员顺序」同一个面板: 浅底圆角框, 顶部一条标题栏。
                标题栏左边是标题与成员数, 一键测活与一键糖果测试靠右: 它们是对这份名单做的事, 与上面那排管理动作不同层。
                折起来时不渲染名单本身: 十几个分组的成员行合起来上千行 DOM, 那才是这一页又长又卡的根源。 */}
            {expanded && (
            <section className="mt-2 overflow-hidden rounded-xl border border-border/50 bg-muted/30">
                <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5 border-b border-border/30 bg-muted/50 px-3 py-1.5">
                    <h4 className="text-sm font-medium text-foreground">
                        {t('form.items')}
                        <span className="ml-1.5 text-xs font-normal tabular-nums text-muted-foreground">({members.length})</span>
                    </h4>
                    <div className="ml-auto flex items-center gap-1.5">
                        <Tooltip>
                            <TooltipTrigger asChild>
                                <Button type="button" size="xs" variant="outline" className="rounded-lg" disabled={probeAll.isPending} onClick={handleProbeAll}>
                                    {probeAll.isPending
                                        ? <LoaderCircle className="animate-spin" />
                                        : <HeartPulse />}
                                    {t(probeAll.isPending ? 'card.probingAll' : 'card.probeAll')}
                                </Button>
                            </TooltipTrigger>
                            <TooltipContent side="top" sideOffset={8}>
                                {t('card.probeAllHint')}
                            </TooltipContent>
                        </Tooltip>
                        {/* 一键糖果测试与一键测活并排, 各自独立转圈: 两个按钮问的是两件事,
                            共用 loading 会让人以为"测活还没回来", 其实是糖果在跑。 */}
                        <Tooltip>
                            <TooltipTrigger asChild>
                                <Button type="button" size="xs" variant="outline" className="rounded-lg" disabled={probeIQAll.isPending} onClick={handleProbeIQAll}>
                                    {probeIQAll.isPending
                                        ? <LoaderCircle className="animate-spin" />
                                        : <Candy />}
                                    {t(probeIQAll.isPending ? 'card.probingIQAll' : 'card.probeIQAll')}
                                </Button>
                            </TooltipTrigger>
                            <TooltipContent side="top" sideOffset={8}>
                                {t('card.probeIQAllHint')}
                            </TooltipContent>
                        </Tooltip>
                    </div>
                </div>

                {/* 高度随成员数走, 不在区块里另开滚动: 页面本身就是唯一的滚动容器, 拖拽的自动滚动也只认它。 */}
                <MemberList
                    members={members}
                    onReorder={setMembers}
                    onRemove={handleRemoveMember}
                    // 两种模式都可点选: 手动模式指定当前成员, 故障转移模式强制优先使用。
                    onActivate={handleActivate}
                    onProbe={handleProbe}
                    onToggleDisabled={handleToggleDisabled}
                    probingItemIds={probingItemIds}
                    onProbeIQ={handleProbeIQ}
                    probingIQItemIds={probingIQItemIds}
                    activeItemId={group.runtime.current_item_id}
                    group={group}
                    now={now}
                    onDragStart={handleDragStart}
                    onDrop={submitMembers}
                    onDragFinish={handleDragFinish}
                    autoScrollOnAdd={false}
                    fitContent
                    layoutScope={`card-${group.id}`}
                />
            </section>
            )}
        </GroupCardShell>
        </MorphingDialog>
    );
});
