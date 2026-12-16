import { useCallback, useMemo, useState } from 'react';
import { ArrowUpAZ, ArrowUpDown } from 'lucide-react';
import { useTranslations } from 'use-intl';
import type { DragEndEvent } from '@dnd-kit/core';
import { SortableContext, verticalListSortingStrategy } from '@dnd-kit/sortable';
import { useChannelStats, type ChannelStatsFormatted } from '@/api/channel';
import { LIFTED_CLASS, SortableDndContext, useSortableRow } from '@/components/common/sortable';
import { PageActions, usePageActionsStore } from '@/components/common/PageActions';
import { MorphingDialogDescription } from '@/components/ui/morphing-dialog';
import { mergeGroupOrder } from '@/components/modules/group/utils';
import { Card, ChannelRowHeader } from './Card';
import { ChannelForm } from './Form';
import { channelColumnStyle, compareChannels, useExitText } from './columns';
import { mergeDisplayedOrder, moveItem, readStoredChannelOrder, writeStoredChannelOrder } from './order';
import { useChannelViewStore } from './store';
import { cn } from '@/lib/utils';

// ChannelActions 向稳定顶栏提供渠道页面的搜索、排序筛选和创建入口。渠道固定按行列出, 不提供网格/列表切换。
// 顶栏的排序只有名称两种方向与手动顺序: 表头能按任意列排, 那些列在顶栏里没有对应选项。
export function ChannelActions() {
    const t = useTranslations('toolbar');
    const searchTerm = usePageActionsStore((state) => state.searchTerms.channel || '');
    const filter = usePageActionsStore((state) => state.channelFilter);
    const setSearchTerm = usePageActionsStore((state) => state.setSearchTerm);
    const setFilter = usePageActionsStore((state) => state.setChannelFilter);
    const sort = useChannelViewStore((state) => state.sort);
    const setSort = useChannelViewStore((state) => state.setSort);

    // 按其他列排序时名称的两个方向与手动顺序都不算选中, 给一个不会匹配任何选项的值, 三个按钮就都不亮。
    const sortValue = sort === 'manual' ? 'custom' : sort.key === 'name' ? (sort.desc ? 'desc' : 'asc') : '';

    return (
        <PageActions
            searchTerm={searchTerm}
            onSearchTermChange={(value) => setSearchTerm('channel', value)}
            sortOptions={[
                { value: 'asc', label: t('popover.nameAsc'), icon: ArrowUpAZ },
                { value: 'desc', label: t('popover.nameDesc'), icon: ArrowUpAZ },
                // 拖动行之后自动进入这一档: 顺序存在本机, 名称排序会把用户自己排的队形冲掉。
                { value: 'custom', label: t('popover.manualSort'), icon: ArrowUpDown },
            ]}
            sortValue={sortValue}
            onSortChange={(value) => {
                if (value === 'asc') setSort({ key: 'name', desc: false });
                else if (value === 'desc') setSort({ key: 'name', desc: true });
                else if (value === 'custom') setSort('manual');
            }}
            filterOptions={[
                { value: 'all', label: t('popover.filter.channel.all') },
                { value: 'enabled', label: t('popover.filter.channel.enabled') },
                { value: 'disabled', label: t('popover.filter.channel.disabled') },
            ]}
            filterValue={filter}
            onFilterChange={(value) => {
                if (value === 'all' || value === 'enabled' || value === 'disabled') setFilter(value);
            }}
        >
            <div className="w-screen max-w-full md:max-w-5xl flex flex-col">
                <MorphingDialogDescription disableLayoutAnimation>
                    <ChannelForm />
                </MorphingDialogDescription>
            </div>
        </PageActions>
    );
}

// Channel 渲染渠道列表正文: 列标题加每渠道一行。
export function Channel() {
    const { data: statsData } = useChannelStats();
    const searchTerm = usePageActionsStore((state) => state.searchTerms.channel || '');
    const filter = usePageActionsStore((state) => state.channelFilter);
    const sort = useChannelViewStore((state) => state.sort);
    const setSort = useChannelViewStore((state) => state.setSort);
    const tCard = useTranslations('channel.card');
    const exitText = useExitText();
    // 列宽按全部渠道算, 不随搜索与筛选变化: 输入搜索词时各列不跟着跳。
    const columnStyle = useMemo(
        () => channelColumnStyle(statsData ?? [], exitText, { name: tCard('name'), exit: tCard('exit') }),
        [statsData, exitText, tCard],
    );

    // 本页持有手动顺序, 换位后同时更新本地状态与持久化偏好。
    const [storedOrder, setStoredOrder] = useState<number[]>(readStoredChannelOrder);

    // 名称正序是各处的兜底顺序: 手动顺序没存过、以及新渠道追加时都用它。
    const byName = useMemo(
        () => [...(statsData ?? [])].sort((a, b) => a.channel_name.localeCompare(b.channel_name)),
        [statsData],
    );

    // 先算出完整列表的先后, 再按搜索词和启用状态挑选; 隐藏掉的行不参与显示, 但仍留在完整顺序里。
    const orderedChannels = useMemo((): ChannelStatsFormatted[] => {
        if (sort === 'manual') {
            // 手动顺序没有存过的那一天按名称正序, 不凭空发明一个顺序(与分组页一致)。
            if (storedOrder.length === 0) return byName;
            // 已存顺序里没有的新渠道按名称序追加到末尾, 已删除的 id 丢弃。
            const byId = new Map(byName.map((channel) => [channel.channel_id, channel]));
            return mergeGroupOrder(byName.map((channel) => channel.channel_id), storedOrder)
                .map((id) => byId.get(id))
                .filter((channel): channel is ChannelStatsFormatted => channel !== undefined);
        }
        return [...(statsData ?? [])].sort((a, b) => compareChannels(a, b, sort, exitText));
    }, [statsData, sort, storedOrder, exitText, byName]);

    const visibleChannels = useMemo(() => {
        const term = searchTerm.toLowerCase().trim();
        return orderedChannels.filter((channel) => {
            if (term && !channel.channel_name.toLowerCase().includes(term)) return false;
            if (filter === 'enabled') return channel.enabled;
            if (filter === 'disabled') return !channel.enabled;
            return true;
        });
    }, [orderedChannels, searchTerm, filter]);

    // 落点后把看到的新顺序写回完整顺序: 被搜索/筛选藏起来的渠道原地不动。
    // 这是本机的展示偏好, 不改变路由优先级(那条规则在渠道排序后端里, 与这里无关)。
    const handleDragEnd = useCallback(({ active, over }: DragEndEvent) => {
        if (!over || active.id === over.id) return;
        const displayed = visibleChannels.map((channel) => channel.channel_id);
        const from = displayed.indexOf(Number(active.id));
        const to = displayed.indexOf(Number(over.id));
        if (from < 0 || to < 0) return;
        const full = mergeGroupOrder(byName.map((channel) => channel.channel_id), storedOrder);
        const next = mergeDisplayedOrder(full, displayed, moveItem(displayed, from, to));
        setStoredOrder(next);
        writeStoredChannelOrder(next);
        // 用户刚亲手排过顺序, 名称或数值排序会把它冲掉; 切到手动顺序, 落点立刻生效并一直生效。
        setSort('manual');
    }, [visibleChannels, byName, storedOrder, setSort]);

    return (
        <div className="flex h-full min-h-0 flex-col" style={columnStyle}>
            <ChannelRowHeader />
            {/* 渠道一直是几十条, 不做虚拟化: 拖动排序要每一行都在场, 虚拟列表会把屏外的行卸掉。
                滚动容器沿用 VirtualizedGrid 列表布局的那两层(外层撑满, 内层自己出滚动条), 表头与行共用同一组列宽;
                行间距 8px 与 VirtualizedGrid 的 gap 一致。
                不锁竖轴: 按住拖起来后行跟着指针自由晃动; 顺序只按上下位置算, 左右甩多远都不影响落点。 */}
            <div className="relative min-h-0 flex-1">
                <div className="relative h-full w-full overflow-y-auto overscroll-contain rounded-t-3xl">
                    <SortableDndContext onDragEnd={handleDragEnd}>
                        <SortableContext
                            items={visibleChannels.map((channel) => channel.channel_id)}
                            strategy={verticalListSortingStrategy}
                        >
                            <div className="flex flex-col gap-2">
                                {visibleChannels.map((channel) => (
                                    <ChannelRow key={channel.channel_id} channel={channel} />
                                ))}
                            </div>
                        </SortableContext>
                    </SortableDndContext>
                </div>
            </div>
        </div>
    );
}

// ChannelRow 是一行可拖动的渠道: 位置与让位由 dnd-kit 算, 卡片只负责内容与拖柄。
function ChannelRow({ channel }: { channel: ChannelStatsFormatted }) {
    const sortable = useSortableRow({ id: channel.channel_id });
    return (
        <div
            ref={sortable.setNodeRef}
            style={sortable.style}
            {...sortable.pressProps}
            className={cn('group/row min-w-0 rounded-2xl', sortable.isDragging && LIFTED_CLASS)}
        >
            <Card channel={channel} sortable={sortable} />
        </div>
    );
}