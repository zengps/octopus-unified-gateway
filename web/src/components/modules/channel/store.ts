import { create } from 'zustand';
import { createJSONStorage, persist } from 'zustand/middleware';
import { toggleChannelSort, type ChannelSort, type ChannelSortKey, type ChannelSortState } from './columns';

// 渠道列表的排序状态。渠道比顶栏的 asc/desc/custom 多一个"按哪一列排"的维度:
// 表头各列都能排(成功与失败拆成两个), 顶栏只认名称的两种方向与手动顺序, 两处要读同一个当前列, 所以由这里统一持有。
// 原先写在 usePageActionsStore.sortOrders.channel 的值不再使用, 免得同一件事在两个 store 里各存一半。
//
// base 是表头第三下要回到的排序: 顶栏选项与拖动排序定下它, 表头点击只改 sort 不改 base。
interface ChannelViewState {
    sort: ChannelSortState;
    base: ChannelSortState;
    headerSort: ChannelSort | null; // null 表示没有表头覆盖, 即使默认顺序恰好等于某一列的首选方向也能区分。
    setSort: (value: ChannelSortState) => void; // 顶栏与拖动: 同时作为表头第三下的回落点。
    toggleColumn: (key: ChannelSortKey) => void; // 表头: 首选方向 → 反向 → base。
}

// 与改动前一致: 默认按名称正序。
const DEFAULT_SORT: ChannelSortState = { key: 'name', desc: false };

export const useChannelViewStore = create<ChannelViewState>()(
    persist(
        (set, get) => ({
            sort: DEFAULT_SORT,
            base: DEFAULT_SORT,
            headerSort: null,
            setSort: (value) => set({ sort: value, base: value, headerSort: null }),
            toggleColumn: (key) => {
                const headerSort = toggleChannelSort(get().headerSort, key);
                set({ headerSort, sort: headerSort ?? get().base });
            },
        }),
        {
            name: 'channel-view-options-storage',
            storage: createJSONStorage(() => localStorage),
            partialize: (state) => ({ sort: state.sort, base: state.base, headerSort: state.headerSort }),
            // 旧版本只存了 sort: 它若是顶栏能选的(手动顺序或名称排序), 那就是用户当时的默认, 作为第三下的回落点;
            // 停在某个表头列上的旧值才回落到名称正序。
            merge: (persisted, current) => {
                const saved = (persisted ?? {}) as Partial<Pick<ChannelViewState, 'sort' | 'base' | 'headerSort'>>;
                const sort = saved.sort ?? current.sort;
                const fromToolbar = sort === 'manual' || sort.key === 'name';
                const base = saved.base ?? (fromToolbar ? sort : DEFAULT_SORT);
                const sameAsBase = sort === 'manual' || base === 'manual'
                    ? sort === base : sort.key === base.key && sort.desc === base.desc;
                const headerSort = saved.headerSort !== undefined ? saved.headerSort
                    : sameAsBase || sort === 'manual' ? null : sort;
                return { ...current, base, headerSort, sort: headerSort ?? base };
            },
        }
    )
);
