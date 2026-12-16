import { useMemo, useState } from 'react';
import { useTranslations } from 'use-intl';
import { ChevronDown, ChevronRight, ChevronsUpDown, Search } from 'lucide-react';
import type { ChannelGrantCandidate } from '@/api/channel';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Input } from '@/components/ui/input';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { cn } from '@/lib/utils';
import { groupTargetOptions, targetFromKey, targetKey, type TargetGroup } from './targets';

// TargetPicker 是监控目标的多选下拉：按渠道分组、可折叠，组头能一次勾掉整组。
//
// 之所以不沿用原来那条平铺的多选：候选是 (渠道, 凭据, 模型) 的三段组合，
// 一个渠道三个模型三把钥匙就是九行，几组渠道叠起来之后，"我刚才看到的那条"在长列表里根本找不着。
// 分组让"渠道"成为第一层定位，折叠把不相干的渠道压成一行，组头的三态勾选框省掉逐条点。
// 勾出来的值仍是原样的三段编码（见 targets.ts 的 targetKey），提交体不受界面形状影响。
export type TargetPickerProps = {
    id?: string;
    // candidates 是授权列表；同一 (渠道, 凭据, 模型) 只出一行（后端按凭据名定位，重复行只会让人以为漏勾）。
    candidates: ChannelGrantCandidate[];
    // disabledChannels 是已停用渠道号。停用的渠道照常可以勾——"停用的渠道也测活，测通了再去渠道页打开"
    // 正是这个页面存在的理由之一，所以这里只标出来，不挡选择。
    disabledChannels: ReadonlySet<number>;
    selected: string[];
    onChange: (selected: string[]) => void;
};

type FilteredGroup = TargetGroup & { selected: number };

export function TargetPicker({ id, candidates, disabledChannels, selected, onChange }: TargetPickerProps) {
    const t = useTranslations('scheduledProbe');
    const [open, setOpen] = useState(false);
    const [query, setQuery] = useState('');
    const [onlySelected, setOnlySelected] = useState(false);
    // overrides 记用户手动展开/收起过的渠道。换搜索词或切换「只看已选」时清空：
    // 否则此前收起来的渠道会挡住刚刚搜到的那几条，"搜得到却看不见"。
    const [overrides, setOverrides] = useState<Record<number, boolean>>({});

    const groups = useMemo(() => groupTargetOptions(candidates), [candidates]);
    const selectedSet = useMemo(() => new Set(selected), [selected]);
    const totalRows = groups.reduce((sum, group) => sum + group.rows.length, 0);

    // 搜索命中渠道名时整组都留下（"搜渠道，看它下面有什么"），只命中凭据或模型时只留那几行。
    const needle = query.trim().toLowerCase();
    const filtered = useMemo(() => {
        const list: FilteredGroup[] = [];
        for (const group of groups) {
            const channelHit = needle !== '' && group.channelName.toLowerCase().includes(needle);
            let rows = group.rows;
            if (needle !== '' && !channelHit) {
                rows = rows.filter(
                    (row) =>
                        row.modelName.toLowerCase().includes(needle) || row.keyName.toLowerCase().includes(needle),
                );
            }
            if (onlySelected) rows = rows.filter((row) => selectedSet.has(row.value));
            if (rows.length === 0) continue;
            list.push({
                ...group,
                rows,
                selected: rows.filter((row) => selectedSet.has(row.value)).length,
            });
        }
        return list;
    }, [groups, needle, onlySelected, selectedSet]);

    // 全选与清空只作用于当前筛选出来的行：搜完再点全选，选上的就是搜索结果，
    // 而不是把被筛掉的那些也一并塞进选中项（用户看到的和提交的对不上）。
    const visibleValues = useMemo(
        () => filtered.flatMap((group) => group.rows.map((row) => row.value)),
        [filtered],
    );
    const allVisibleSelected = visibleValues.length > 0 && visibleValues.every((value) => selectedSet.has(value));
    const selectedVisible = visibleValues.filter((value) => selectedSet.has(value)).length;

    // 列表很长时默认收起没被选中的渠道：几十行铺开，要找的那几条反而更难。
    // 搜索态、有选中的渠道、以及本来就不长的列表保持展开。
    const longList = groups.length > 1 && totalRows > 24;

    const setRowsSelected = (values: string[], next: boolean) => {
        if (!next) {
            const drop = new Set(values);
            onChange(selected.filter((value) => !drop.has(value)));
            return;
        }
        const merged = new Set(selected);
        values.forEach((value) => merged.add(value));
        onChange([...merged]);
    };

    const clearFiltered = () => {
        // 没有任何筛选时就是"清空全部"：选中项里可能有候选列表里已经不存在的旧值（渠道被删或停用），
        // 只删可见行会留下一条谁也看不见、也取消不掉的目标，提交时却仍然生效。
        if (needle === '' && !onlySelected) {
            onChange([]);
            return;
        }
        setRowsSelected(visibleValues, false);
    };

    const changeQuery = (value: string) => {
        setQuery(value);
        setOverrides({});
    };

    const toggleOnlySelected = () => {
        setOnlySelected((previous) => !previous);
        setOverrides({});
    };

    // 触发器只报摘要而不铺满徽标：勾了十几条时，一屏徽标既撑高了控件又把"已选多少"淹没了。
    // 摘要按 (渠道, 模型) 去重——同一个模型的多把钥匙写两遍没有信息量。
    const channelNames = useMemo(
        () => new Map(groups.map((group) => [group.channelId, group.channelName])),
        [groups],
    );
    const summary = useMemo(() => {
        const names: string[] = [];
        const seen = new Set<string>();
        for (const value of selected) {
            const parsed = targetFromKey(value);
            if (!parsed) continue;
            const pair = `${parsed.channelId} ${parsed.modelName}`;
            if (seen.has(pair)) continue;
            seen.add(pair);
            const channelName = channelNames.get(parsed.channelId);
            names.push(channelName ? `${channelName} · ${parsed.modelName}` : parsed.modelName);
        }
        return names;
    }, [selected, channelNames]);
    const shownNames = summary.slice(0, 2);
    const truncated = selected.length > shownNames.length;
    const triggerNames = truncated ? shownNames : summary;

    return (
        <Popover open={open} onOpenChange={setOpen}>
            <PopoverTrigger
                id={id}
                type="button"
                className={cn(
                    'flex min-h-9 w-full items-center justify-between gap-2 rounded-xl border border-input bg-transparent px-3 py-2 text-sm shadow-xs transition-[color,box-shadow] outline-none',
                    'focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/50',
                    'disabled:cursor-not-allowed disabled:opacity-50 dark:bg-input/30',
                )}
            >
                <span className="min-w-0 flex-1 truncate text-left">
                    {selected.length === 0 ? (
                        <span className="text-muted-foreground">{t('form.targetPlaceholder')}</span>
                    ) : triggerNames.length === 0 ? (
                        t('form.selectedCount', { count: selected.length })
                    ) : (
                        <>
                            {triggerNames.join(t('form.summarySeparator'))}
                            {truncated && (
                                <span className="text-muted-foreground">
                                    {' '}
                                    {t('form.summaryMore', { count: selected.length })}
                                </span>
                            )}
                        </>
                    )}
                </span>
                <ChevronsUpDown className="size-4 shrink-0 opacity-50" />
            </PopoverTrigger>

            <PopoverContent align="start" className="w-[var(--radix-popover-trigger-width)] min-w-72 p-0">
                <div className="flex items-center gap-2 border-b border-border px-3 py-2">
                    <Search className="size-4 shrink-0 opacity-50" />
                    <Input
                        autoFocus
                        value={query}
                        onChange={(event) => changeQuery(event.target.value)}
                        placeholder={t('form.searchTarget')}
                        className="h-7 border-0 bg-transparent p-0 shadow-none focus-visible:ring-0 dark:bg-transparent"
                    />
                </div>

                <div className="flex items-center justify-between gap-2 border-b border-border px-3 py-1.5 text-xs">
                    <span className="flex items-center gap-3">
                        <button
                            type="button"
                            onClick={() => setRowsSelected(visibleValues, true)}
                            disabled={visibleValues.length === 0 || allVisibleSelected}
                            className="text-muted-foreground transition-colors hover:text-foreground disabled:opacity-40"
                        >
                            {t('form.selectAll')}
                        </button>
                        <button
                            type="button"
                            onClick={clearFiltered}
                            disabled={selectedVisible === 0}
                            className="text-muted-foreground transition-colors hover:text-foreground disabled:opacity-40"
                        >
                            {t('form.clear')}
                        </button>
                    </span>
                    <button
                        type="button"
                        aria-pressed={onlySelected}
                        onClick={toggleOnlySelected}
                        className={cn(
                            'rounded-full px-2 py-0.5 transition-colors',
                            onlySelected
                                ? 'bg-primary/10 text-primary'
                                : 'text-muted-foreground hover:text-foreground',
                        )}
                    >
                        {t('form.onlySelected')}
                    </button>
                </div>

                <div className="max-h-80 overflow-y-auto overscroll-contain p-1">
                    {filtered.length === 0 ? (
                        <p className="px-2 py-6 text-center text-xs text-muted-foreground">
                            {onlySelected && selected.length === 0 ? t('form.selectedEmpty') : t('form.targetEmpty')}
                        </p>
                    ) : (
                        filtered.map((group) => {
                            const expanded =
                                overrides[group.channelId] ?? (needle !== '' || group.selected > 0 || !longList);
                            const groupValues = group.rows.map((row) => row.value);
                            const allGroupSelected = group.selected === group.rows.length;
                            return (
                                <div key={group.channelId} className="mb-0.5">
                                    {/* 组头是一个三态勾选框加一个折叠按钮，而不是包在一层 label 里：
                                        套 label 的话点"渠道名"会顺带勾选整组，而那里最该发生的是展开/收起。 */}
                                    <div className="flex items-center gap-0.5 rounded-lg pr-2 transition-colors hover:bg-muted/50">
                                        <Checkbox
                                            checked={
                                                allGroupSelected
                                                    ? true
                                                    : group.selected > 0
                                                      ? 'indeterminate'
                                                      : false
                                            }
                                            onCheckedChange={() => setRowsSelected(groupValues, !allGroupSelected)}
                                            aria-label={t('form.groupSelect', { name: group.channelName })}
                                            className="ml-2"
                                        />
                                        <button
                                            type="button"
                                            onClick={() =>
                                                setOverrides((previous) => ({
                                                    ...previous,
                                                    [group.channelId]: !expanded,
                                                }))
                                            }
                                            aria-expanded={expanded}
                                            aria-label={
                                                expanded
                                                    ? t('form.groupCollapse', { name: group.channelName })
                                                    : t('form.groupExpand', { name: group.channelName })
                                            }
                                            className="flex min-w-0 flex-1 items-center gap-1.5 py-1.5 pl-1 text-left"
                                        >
                                            {expanded ? (
                                                <ChevronDown className="size-3.5 shrink-0 text-muted-foreground" />
                                            ) : (
                                                <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" />
                                            )}
                                            <span className="min-w-0 truncate text-sm font-medium">
                                                {group.channelName}
                                            </span>
                                            {disabledChannels.has(group.channelId) && (
                                                <Badge
                                                    variant="outline"
                                                    className="shrink-0 px-1 py-0 text-[10px] font-normal text-muted-foreground"
                                                >
                                                    {t('form.channelDisabled')}
                                                </Badge>
                                            )}
                                        </button>
                                        <span className="shrink-0 text-[11px] tabular-nums text-muted-foreground">
                                            {t('form.groupSelected', {
                                                selected: group.selected,
                                                total: group.rows.length,
                                            })}
                                        </span>
                                    </div>

                                    {expanded &&
                                        group.rows.map((row) => (
                                            // 行内容按"模型为主、凭据为辅"排：循环时真正要挑的是模型，
                                            // 凭据是在同一模型下换一把钥匙，小字放在右侧就不会抢主标题。
                                            <label
                                                key={row.value}
                                                className="flex cursor-pointer items-center gap-2 rounded-md py-1 pl-8 pr-2 text-sm transition-colors hover:bg-muted/50"
                                            >
                                                <Checkbox
                                                    checked={selectedSet.has(row.value)}
                                                    onCheckedChange={() =>
                                                        setRowsSelected([row.value], !selectedSet.has(row.value))
                                                    }
                                                />
                                                <span className="min-w-0 flex-1 truncate">{row.modelName}</span>
                                                {group.keyNames.length > 1 && (
                                                    <span className="max-w-[45%] shrink-0 truncate text-xs text-muted-foreground">
                                                        {row.keyName}
                                                    </span>
                                                )}
                                            </label>
                                        ))}
                                </div>
                            );
                        })
                    )}
                </div>

                <div className="flex items-center justify-between gap-2 border-t border-border px-3 py-2 text-xs">
                    <span className="text-muted-foreground">{t('form.selectedCount', { count: selected.length })}</span>
                    <Button
                        type="button"
                        variant="default"
                        size="sm"
                        onClick={() => setOpen(false)}
                        className="h-11 px-3 text-xs font-medium sm:h-7"
                    >
                        {t('form.confirm')}
                    </Button>
                </div>
            </PopoverContent>
        </Popover>
    );
}