import { useEffect, useMemo } from 'react';
import { ChevronLeft, ChevronRight, Loader2, Logs } from 'lucide-react';
import { useTranslations } from 'use-intl';
import { create } from 'zustand';
import { persist } from 'zustand/middleware';
import { type RelayLogOverview, useLogHistory, useLogs } from '@/api/log';
import { VirtualizedGrid } from '@/components/common/VirtualizedGrid';
import { PAGE_ACTION_BUTTON_CLASS } from '@/components/common/pageActionButton';
import { Button } from '@/components/ui/button';
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select';
import { LogCard } from './Item';

// 每页条数与翻页在顶栏右上角(LogActions), 列表在页面正文(Log), 两处读同一份状态; 只有每页条数记在本机。
// 历史每次按所选条数取, 一页正好对应一次请求(后端单页上限 200)。loaded / hasMore / fetching 由 Log 写入, 顶栏据此判断能否翻页。
const PAGE_SIZES = [20, 50, 100, 200];
type LogPaging = {
    pageSize: number;
    page: number;
    loaded: number;
    hasMore: boolean;
    fetching: boolean;
    setPageSize: (size: number) => void;
    setPage: (page: number) => void;
    setStatus: (status: { loaded: number; hasMore: boolean; fetching: boolean }) => void;
};
const useLogPaging = create<LogPaging>()(persist(
    (set) => ({
        pageSize: 50, page: 0, loaded: 0, hasMore: false, fetching: false,
        setPageSize: (pageSize) => set({ pageSize, page: 0 }),
        setPage: (page) => set({ page }),
        setStatus: (status) => set(status),
    }),
    { name: 'log-paging-storage', partialize: (state) => ({ pageSize: state.pageSize }) },
));

// mergeLogs 把状态流里的实时窗口与库里的历史页合成一列。
// 两路都已按 ID 倒序, 线性归并即可, 不必在每次推送时整列重排; 同一 ID 两边都有时用实时那份,
// 它可能还在更新, 而历史页是落库那一刻的快照。
function mergeLogs(live: RelayLogOverview[], history: RelayLogOverview[]) {
    if (history.length === 0) return live;
    const merged: RelayLogOverview[] = [];
    let i = 0;
    let j = 0;
    while (i < live.length || j < history.length) {
        const a = live[i];
        const b = history[j];
        if (b === undefined || (a !== undefined && a.id > b.id)) {
            merged.push(a!);
            i++;
        } else if (a === undefined || b.id > a.id) {
            merged.push(b);
            j++;
        } else {
            merged.push(a);
            i++;
            j++;
        }
    }
    return merged;
}

// Log 展示日志: 在途与最近结束的请求来自状态流并实时更新, 更早的从库里按页往回翻。
// 分页而不是无限下拉: 顶栏右上角选每页条数并翻页; 翻到还没取到的页时再向库里要下一批。
export function Log() {
    const t = useTranslations('log');
    const pageSize = useLogPaging((state) => state.pageSize);
    const page = useLogPaging((state) => state.page);
    const setStatus = useLogPaging((state) => state.setStatus);
    const { logs: live, isLoading, error } = useLogs();
    const history = useLogHistory(pageSize);
    const { hasNextPage, isFetchingNextPage, fetchNextPage } = history;

    const historyItems = useMemo(() => history.data?.pages.flatMap((page) => page.items) ?? [], [history.data]);
    const logs = useMemo(() => mergeLogs(live, historyItems), [live, historyItems]);
    // 已取到的行不够填满当前页、库里又还有时, 自动再取一批; 取完或出错就停。
    const start = page * pageSize;
    const short = logs.length < start + pageSize;
    useEffect(() => {
        if (short && hasNextPage && !isFetchingNextPage && !history.isError) void fetchNextPage();
    }, [short, hasNextPage, isFetchingNextPage, history.isError, fetchNextPage]);
    // 顶栏的翻页按钮要知道已取到多少行、库里还有没有; 离开日志页时回到第一页。
    useEffect(() => {
        setStatus({ loaded: logs.length, hasMore: Boolean(hasNextPage), fetching: isFetchingNextPage });
    }, [logs.length, hasNextPage, isFetchingNextPage, setStatus]);
    useEffect(() => () => useLogPaging.getState().setPage(0), []);

    if (isLoading || (history.isPending && live.length === 0)) {
        return (
            <div className="flex h-full items-center justify-center">
                <Loader2 className="size-6 animate-spin text-muted-foreground" />
            </div>
        );
    }

    if (logs.length === 0) {
        return (
            <div className="flex h-full flex-col items-center justify-center gap-3 text-muted-foreground">
                {!error && !history.isError && <Logs className="size-8" />}
                <span className="text-sm">
                    {error ? t('list.disconnected') : history.isError ? t('list.historyFailed') : t('list.empty')}
                </span>
            </div>
        );
    }

    const visible = logs.slice(start, start + pageSize);
    // 页脚只在取历史出错时出现, 给一个重试。
    const footer = history.isError ? (
        <div className="flex items-center justify-center gap-2 py-3 text-sm text-destructive">
            <span>{t('list.historyFailed')}</span>
            <Button variant="outline" size="sm" onClick={() => void (history.data ? fetchNextPage() : history.refetch())}>
                {t('list.loadMore')}
            </Button>
        </div>
    ) : null;

    return (
        <div className="flex h-full min-h-0 flex-col gap-3">
            {error && (
                <div className="flex shrink-0 items-center justify-center px-1 pb-3 text-xs text-destructive">
                    <span>{t('list.disconnected')}</span>
                </div>
            )}
            <div className="min-h-0 flex-1">
                <VirtualizedGrid
                    items={visible}
                    layout="list"
                    columns={{ default: 1 }}
                    estimateItemHeight={104}
                    overscan={8}
                    getItemKey={(log) => `log-${log.id}`}
                    renderItem={(log) => <LogCard log={log} />}
                    footer={footer}
                />
            </div>
        </div>
    );
}

// LogActions 是日志页顶栏右上角的分页: 每页条数、当前范围与上一页 / 下一页; 字号与粗细同正文标题, 不用淡色。
export function LogActions() {
    const t = useTranslations('log');
    const { pageSize, page, loaded, hasMore, fetching, setPageSize, setPage } = useLogPaging();
    const start = page * pageSize;
    const to = Math.max(start, Math.min(loaded, start + pageSize));
    const hasNext = loaded > start + pageSize || hasMore;
    return (
        <div className="flex items-center gap-2 text-base font-semibold text-foreground">
            <span>{t('list.perPage')}</span>
            <Select value={String(pageSize)} onValueChange={(value) => setPageSize(Number(value))}>
                <SelectTrigger className="w-20 text-base font-semibold" aria-label={t('list.perPage')}><SelectValue /></SelectTrigger>
                <SelectContent>{PAGE_SIZES.map((size) => <SelectItem key={size} value={String(size)}>{size}</SelectItem>)}</SelectContent>
            </Select>
            <span className="ml-1 tabular-nums">{t('list.pageInfo', { page: page + 1, from: to > start ? start + 1 : 0, to })}</span>
            {fetching && <Loader2 className="size-4 animate-spin text-muted-foreground" />}
            <button type="button" className={PAGE_ACTION_BUTTON_CLASS} aria-label={t('list.prevPage')} disabled={page === 0} onClick={() => setPage(page - 1)}><ChevronLeft className="size-5" /></button>
            <button type="button" className={PAGE_ACTION_BUTTON_CLASS} aria-label={t('list.nextPage')} disabled={!hasNext || to - start < pageSize} onClick={() => setPage(page + 1)}><ChevronRight className="size-5" /></button>
        </div>
    );
}
