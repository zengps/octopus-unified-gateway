import { useCallback, useMemo, useState } from 'react';
import { ArrowUpAZ, ArrowUpDown } from 'lucide-react';
import type { DragEndEvent } from '@dnd-kit/core';
import { SortableContext, rectSwappingStrategy } from '@dnd-kit/sortable';
import { useTranslations } from 'use-intl';
import { GroupCard } from './Card';
import { LIFTED_CLASS, SortableDndContext, useSortableRow } from '@/components/common/sortable';
import { CreateDialogContent } from './Create';
import { useRuntimeClock } from './MemberStatus';
import { readStoredGroupOrder, writeStoredGroupOrder, mergeGroupOrder } from './utils';
import { GROUP_LATENCY_REFRESH_INTERVAL_MS, useGroupList, probeDeadline, scoreDeadline, type Group } from '@/api/group';
import { PageActions, usePageActionsStore } from '@/components/common/PageActions';
import { cn } from '@/lib/utils';

// SortableGroupCard 是一张可拖动换位的分组卡: 按住卡片空白处挪一下即可拖动, 单击展开或收起;
// 卡里的成员列表各自带着自己的拖动上下文, 拖成员不会牵动卡片。
function SortableGroupCard({ group, now }: { group: Group; now: number }) {
    const sortable = useSortableRow({ id: group.id, scale: 1.01 });
    return (
        <div
            ref={sortable.setNodeRef}
            style={sortable.style}
            {...sortable.pressProps}
            className={cn('group/row rounded-2xl', sortable.isDragging && LIFTED_CLASS)}
        >
            <GroupCard group={group} now={now} sortable={sortable} />
        </div>
    );
}

// GroupActions 向稳定顶栏提供分组页面的搜索、视图选项和创建入口。
export function GroupActions() {
    const t = useTranslations('toolbar');
    const searchTerm = usePageActionsStore((state) => state.searchTerms.group || '');
    const sortOrder = usePageActionsStore((state) => state.sortOrders.group);
    const filter = usePageActionsStore((state) => state.groupFilter);
    const setSearchTerm = usePageActionsStore((state) => state.setSearchTerm);
    const setSort = usePageActionsStore((state) => state.setSort);
    const setFilter = usePageActionsStore((state) => state.setGroupFilter);

    return (
        <PageActions
            searchTerm={searchTerm}
            onSearchTermChange={(value) => setSearchTerm('group', value)}
            sortOptions={[
                { value: 'asc', label: t('popover.nameAsc'), icon: ArrowUpAZ },
                { value: 'desc', label: t('popover.nameDesc'), icon: ArrowUpAZ },
                // 拖动卡片后自动进入这一档: 顺序存在本机, 名称排序会把用户自己排的队形冲掉。
                { value: 'custom', label: t('popover.manualSort'), icon: ArrowUpDown },
            ]}
            sortValue={sortOrder === 'desc' || sortOrder === 'custom' ? sortOrder : 'asc'}
            onSortChange={(value) => {
                if (value === 'asc' || value === 'desc' || value === 'custom') setSort('group', value);
            }}
            filterOptions={[
                { value: 'all', label: t('popover.filter.group.all') },
                { value: 'with-members', label: t('popover.filter.group.withMembers') },
                { value: 'empty', label: t('popover.filter.group.empty') },
            ]}
            filterValue={filter}
            onFilterChange={(value) => {
                if (value === 'all' || value === 'with-members' || value === 'empty') setFilter(value);
            }}
        >
            <CreateDialogContent />
        </PageActions>
    );
}

// Group 渲染分组列表正文。
export function Group() {
    // 每 30 秒重拉一次: 成员行上的延迟来自分组运行状态, 事件流负责即时推送,
    // 这里定时兜底, 保证推送万一没到页面也不会一直停在旧数字上(见 GROUP_LATENCY_REFRESH_INTERVAL_MS)。
    const { data: groups } = useGroupList(true, true, GROUP_LATENCY_REFRESH_INTERVAL_MS);
    const runtimeNow = useRuntimeClock(groups);
    const searchTerm = usePageActionsStore((state) => state.searchTerms.group || '');
    const sortOrder = usePageActionsStore((state) => state.sortOrders.group);
    const filter = usePageActionsStore((state) => state.groupFilter);
    const setSort = usePageActionsStore((state) => state.setSort);
    const t = useTranslations('group');

    // 本页持有手动顺序, 换位后同时更新本地状态与持久化偏好。
    const [storedOrder, setStoredOrder] = useState<number[]>(readStoredGroupOrder);

    // 手动顺序只在本机有存过顺序时生效; 没有存过的那一天按名称排, 不凭空发明一个顺序。
    const isManual = sortOrder === 'custom' && storedOrder.length > 0;

    const sortedGroups = useMemo(() => {
        if (!groups) return [];
        const byName = [...groups].sort((a, b) =>
            sortOrder === 'desc' ? b.name.localeCompare(a.name) : a.name.localeCompare(b.name)
        );
        if (!isManual) return byName;
        // 已存顺序里没有的新分组跟名称序一起追加到末尾, 相对顺序仍是名称序。
        const byId = new Map(byName.map((group) => [group.id, group]));
        return mergeGroupOrder(byName.map((group) => group.id), storedOrder)
            .map((id) => byId.get(id))
            .filter((group): group is Group => group !== undefined);
    }, [groups, sortOrder, isManual, storedOrder]);

    const visibleGroups = useMemo(() => {
        const term = searchTerm.toLowerCase().trim();
        const byName = !term ? sortedGroups : sortedGroups.filter((g) => g.name.toLowerCase().includes(term));

        if (filter === 'with-members') return byName.filter((g) => (g.items?.length || 0) > 0);
        if (filter === 'empty') return byName.filter((g) => (g.items?.length || 0) === 0);

        return byName;
    }, [sortedGroups, searchTerm, filter]);

    // 换位置而非插入: 两张卡直接对调, 其余卡片原地不动 —— 恰好是"左右/上下换一下"这个动作。
    const handleSwap = useCallback((fromId: number, toId: number) => {
        if (fromId === toId) return;
        const current = sortedGroups.map((group) => group.id);
        const from = current.indexOf(fromId);
        const to = current.indexOf(toId);
        if (from < 0 || to < 0) return;
        current[from] = toId;
        current[to] = fromId;
        setStoredOrder(current);
        writeStoredGroupOrder(current);
        // 用户刚亲手排过顺序, 名称排序会把它冲掉; 切到手动顺序, 落点立刻生效并一直生效。
        setSort('group', 'custom');
    }, [sortedGroups, setSort]);

    // 换位在松手时同步落库: 拖动途中卡片按 rectSwappingStrategy 直接对调, 松手就是新顺序, 没有拖影动画。
    const handleDragEnd = useCallback(({ active, over }: DragEndEvent) => {
        if (!over || active.id === over.id) return;
        handleSwap(Number(active.id), Number(over.id));
    }, [handleSwap]);

    if (visibleGroups.length === 0) {
        return <p className="grid h-full place-items-center px-4 text-sm text-muted-foreground">{t('card.empty')}</p>;
    }

    return (
        // 两列的门槛按内容宽度量(容器查询), 不按窗口宽度猜: 侧边导航与内边距都不算在容器里,
        // 1280px 的窗口里内容只有 1100px 出头, 按窗口断点得等到更宽的屏才两列。
        // 1100px 是内容宽度, 两列各 540px 上下, 卡片头部与成员行都还放得下; 再窄就单列整宽。
        //
        // 滚动留给这一层: 页面壳是 absolute inset-0 overflow-hidden, 正文必须自己出滚动条,
        // 否则卡片超出视口的部分会被裁掉、连拖柄都够不着。分组只有十几个, 不需要虚拟化, 全量铺开。
        <div className="h-full overflow-y-auto overscroll-contain px-1 pt-1 pb-3 @container/grid">
            <SortableDndContext onDragEnd={handleDragEnd}>
                {/* items-start: 卡片各按自己的成员数取高, 两列里较矮的一张不会被拉成和邻居一样高。 */}
                <SortableContext items={visibleGroups.map((group) => group.id)} strategy={rectSwappingStrategy}>
                    <div className="grid grid-cols-1 items-start gap-4 @min-[1100px]/grid:grid-cols-2">
                        {visibleGroups.map((group) => {
                            // now 是共享时钟的真实时间; 下面的截止时间只在时钟停摆时兜底:
                            // 时钟按 1 秒步进, 停下来时可能停在截止时间之前一点点, 冻在截止值上能让倒计时标记干净消失。
                            // 体检结论的有效期也要算进来 —— 分组里只有体检结论而没有冷却时, 若 deadline 仍是 0,
                            // 传 0 会让"结论是否已过期"的比较恒为真, 徽标就永远不消失(实测踩过这个坑)。
                            let deadline = 0;
                            for (const probe of Object.values(group.runtime.probes ?? {})) {
                                deadline = Math.max(deadline, probeDeadline(probe));
                            }
                            deadline = Math.max(deadline, group.runtime.affinity_until);
                            for (const cooldownUntil of Object.values(group.runtime.cooldowns)) {
                                deadline = Math.max(deadline, cooldownUntil);
                            }
                            // 健康分也要算进来：它自己会按 score_at 往 0 走，走到 0 可能比亲和/冷却晚得多
                            // （最重 -3 要 15 分钟）。漏掉这一项，时钟会停在亲和到期那一刻，
                            // 页面上的排名标记就不再往下降档 —— 实测就是这个症状。
                            for (const [itemID, score] of Object.entries(group.runtime.scores ?? {})) {
                                deadline = Math.max(deadline, scoreDeadline(score, group.runtime.score_at?.[Number(itemID)] ?? 0));
                            }

                            return (
                                <SortableGroupCard
                                    key={group.id}
                                    group={group}
                                    now={deadline === 0 ? runtimeNow : Math.min(runtimeNow, deadline)}
                                />
                            );
                        })}
                    </div>
                </SortableContext>
            </SortableDndContext>
        </div>
    );
}
