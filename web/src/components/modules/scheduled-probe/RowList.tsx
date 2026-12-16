import { useState } from 'react';
import { useTranslations } from 'use-intl';
import { toast } from 'sonner';
import type { DragEndEvent } from '@dnd-kit/core';
import { SortableContext } from '@dnd-kit/sortable';
import { useSetScheduledProbeOrder, type ScheduledProbeRow } from '@/api/scheduled-probe';
import type { Group } from '@/api/group';
import type { LLMInfo } from '@/api/model';
import { LIFTED_CLASS, SortableDndContext, useSortableRow } from '@/components/common/sortable';
import { cn } from '@/lib/utils';
import { ChannelCard } from './Card';

// 监控行按网格铺开, 次序就是测活轮转的顺序。
// 拖动由 dnd-kit 接管: 网格里换位用插入语义(其余行顺次让开), 落点先改本地顺序、同时提交后端, 失败再退回。
export function RowList({ probeId, rows, now, groups, models, enabled, inWindow }: {
    probeId: number;
    rows: ScheduledProbeRow[];
    now: number;
    groups: Group[];
    models: LLMInfo[];
    enabled: boolean;
    inWindow: boolean;
}) {
    const t = useTranslations('scheduledProbe');
    const setOrder = useSetScheduledProbeOrder();
    const [order, setOrderView] = useState<number[] | null>(null);
    const rowById = new Map(rows.map((row) => [row.grant_id, row]));
    // Keep fresh verdict data during the optimistic order update, rather than retaining stale rows.
    const credits = order && order.length === rows.length && order.every((id) => rowById.has(id))
        ? order.map((id) => rowById.get(id)!) : rows;
    // 按分区容器而不是页面容器算列: 目标是一张卡至少约 380px 宽,
    // 1280px 下分区两列, 1568px 起三列, 避免卡片被压到 300px 以下。
    const gridClass = rows.length < 2 ? 'grid-cols-1'
        : rows.length === 2 ? 'grid-cols-1 @[700px]/monitor:grid-cols-2'
            : 'grid-cols-1 @[700px]/monitor:grid-cols-2 @[1100px]/monitor:grid-cols-3';

    const move = (from: number, to: number) => {
        if (setOrder.isPending || from < 0 || from === to || to < 0 || to >= credits.length) return;
        const next = [...credits];
        const [moved] = next.splice(from, 1);
        next.splice(to, 0, moved);
        setOrderView(next.map((row) => row.grant_id));
        setOrder.mutate({ id: probeId, credits: next.map((row) => ({ channel_id: row.channel_id, model_name: row.model_name, key_name: row.key_name })) }, {
            onSuccess: () => setOrderView(null),
            onError: (error) => {
                setOrderView(null);
                toast.error(error.message);
            },
        });
    };

    // 拖柄上的方向键直接挪一格: 这是这一页原来的键盘操作, 保留它, 不强迫先按空格拿起。
    const moveBy = (grantId: number, direction: -1 | 1) => {
        const from = credits.findIndex((row) => row.grant_id === grantId);
        if (from >= 0) move(from, from + direction);
    };

    // 松手即提交: 没有拖影动画, 新顺序在下一次渲染就位。
    const handleDragEnd = ({ active, over }: DragEndEvent) => {
        if (!over || active.id === over.id) return;
        const from = credits.findIndex((row) => row.grant_id === active.id);
        const to = credits.findIndex((row) => row.grant_id === over.id);
        if (from < 0 || to < 0) return;
        move(from, to);
    };

    if (rows.length === 0) return <p className="py-3 text-xs text-muted-foreground">{t('noTarget')}</p>;
    return (
        <SortableDndContext onDragEnd={handleDragEnd}>
            <SortableContext items={credits.map((row) => row.grant_id)}>
                <ul className={cn('grid gap-3', gridClass)}>
                    {credits.map((row) => (
                        <SortableCreditRow
                            key={row.grant_id}
                            row={row}
                            probeId={probeId}
                            now={now}
                            groups={groups}
                            models={models}
                            enabled={enabled}
                            inWindow={inWindow}
                            // 只有一行时没有可换的位置, 也就不给拖柄。
                            reorderable={credits.length > 1}
                            disabled={setOrder.isPending}
                            onKeyboardMove={(direction) => moveBy(row.grant_id, direction)}
                        />
                    ))}
                </ul>
            </SortableContext>
        </SortableDndContext>
    );
}

// SortableCreditRow 是一张可拖动的监控卡: 位移与让位由 dnd-kit 算, 卡片本身只负责内容与拖柄。
function SortableCreditRow({ row, probeId, now, groups, models, enabled, inWindow, reorderable, disabled, onKeyboardMove }: {
    row: ScheduledProbeRow;
    probeId: number;
    now: number;
    groups: Group[];
    models: LLMInfo[];
    enabled: boolean;
    inWindow: boolean;
    reorderable: boolean;
    disabled: boolean;
    onKeyboardMove: (direction: -1 | 1) => void;
}) {
    const sortable = useSortableRow({ id: row.grant_id, disabled: disabled || !reorderable, scale: 1.01, onKeyboardMove });
    return (
        <li
            ref={sortable.setNodeRef}
            style={sortable.style}
            {...sortable.pressProps}
            className={cn('group/row min-w-0 rounded-2xl', sortable.isDragging && LIFTED_CLASS)}
        >
            <ChannelCard
                row={row}
                probeId={probeId}
                now={now}
                groups={groups}
                models={models}
                enabled={enabled}
                inWindow={inWindow}
                sortable={reorderable ? sortable : undefined}
            />
        </li>
    );
}