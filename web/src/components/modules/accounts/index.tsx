import { useCallback, useMemo, useState } from 'react';
import type { DragEndEvent } from '@dnd-kit/core';
import { SortableContext, verticalListSortingStrategy } from '@dnd-kit/sortable';
import { Plus } from 'lucide-react';
import { useTranslations } from 'use-intl';
import { toast } from 'sonner';
import { type Account, type AccountInput, useAccountList, useCreateAccount, useUpdateAccount, useDeleteAccount } from '@/api/account';
import { Button, buttonVariants } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { MorphingDialog, MorphingDialogContainer, MorphingDialogContent, MorphingDialogTrigger, useMorphingDialog } from '@/components/ui/morphing-dialog';
import { PAGE_ACTION_BUTTON_CLASS } from '@/components/common/pageActionButton';
import { LIFTED_CLASS, SortableDndContext, SortableHandle, useSortableRow } from '@/components/common/sortable';
import { moveItem } from '@/components/modules/channel/order';
import { cn } from '@/lib/utils';

const empty: AccountInput = { name: '', site: '', proxy_url: '', remark: '' };
// 弹窗给到 48rem: 出口地址是整条代理 URL, 备注常是一句话, 40rem 下两列各 18rem 一眼看不全。
const DIALOG_CLASS = 'flex max-h-[calc(100vh-2rem)] w-[min(48rem,calc(100vw-2rem))] max-w-full flex-col overflow-y-auto rounded-3xl bg-card px-6 py-5 text-card-foreground md:px-8 md:py-6';

// 账号列表一行一个: 拖柄、名称、站点、出口、备注、操作六列, md 以上各行共用同一套列宽, 上下对齐;
// 备注吃掉余下宽度。新建走右上角「+」, 编辑走行内按钮, 两者同一个弹窗表单, 与渠道、分组页一致。
const ROW_GRID = 'md:grid md:grid-cols-[1.5rem_minmax(8rem,12rem)_minmax(9rem,14rem)_minmax(10rem,15rem)_minmax(0,1fr)_auto] md:items-center md:gap-x-6';

// 账号顺序是本机的显示偏好, 与出口页按站方分组的顺序互不相干; 新账号追加到末尾, 已删除的 id 忽略。
const ACCOUNT_ORDER_STORAGE_KEY = 'octopus.accounts.order';

function readAccountOrder(): number[] {
    try {
        const raw = localStorage.getItem(ACCOUNT_ORDER_STORAGE_KEY);
        if (!raw) return [];
        const parsed: unknown = JSON.parse(raw);
        return Array.isArray(parsed) ? parsed.filter((id): id is number => typeof id === 'number') : [];
    } catch {
        return [];
    }
}

function writeAccountOrder(order: number[]) {
    try {
        localStorage.setItem(ACCOUNT_ORDER_STORAGE_KEY, JSON.stringify(order));
    } catch {
        // 隐私模式等写不进去的场景按不持久化处理, 不影响本次拖动。
    }
}


// AccountForm 是新建与编辑共用的弹窗表单; 保存成功后关闭弹窗。编辑时附带只读的身份命名空间。
function AccountForm({ account }: { account?: Account }) {
    const t = useTranslations('persona');
    const { setIsOpen } = useMorphingDialog();
    const create = useCreateAccount();
    const update = useUpdateAccount();
    const [form, setForm] = useState<AccountInput>(account ? { name: account.name, site: account.site, proxy_url: account.proxy_url, remark: account.remark } : empty);
    const pending = create.isPending || update.isPending;
    const save = async (event: React.FormEvent) => {
        event.preventDefault();
        try {
            if (account) await update.mutateAsync({ ...form, id: account.id });
            else await create.mutateAsync(form);
            toast.success(t('saved'));
            setIsOpen(false);
        } catch (error) { toast.error(error instanceof Error ? error.message : String(error)); }
    };
    // 名称与站点并排; 出口地址、备注各占一整行, 否则半行的输入框装不下一条代理 URL。
    const field = (name: keyof AccountInput, className?: string) => <label key={name} className={cn('space-y-1.5 text-sm', className)}>
        <span>{t(name)}</span><Input value={form[name]} required={name === 'name'} className="h-10" onChange={(event) => setForm({ ...form, [name]: event.target.value })} />
    </label>;
    return <form className="space-y-5" onSubmit={(event) => { void save(event); }}>
        <h3 className="text-lg font-semibold">{account ? t('edit') : t('create')}</h3>
        <div className="grid gap-4 sm:grid-cols-2">
            {field('name')}{field('site')}
            {field('proxy_url', 'sm:col-span-2')}{field('remark', 'sm:col-span-2')}
        </div>
        {account && <div className="space-y-1 text-xs text-muted-foreground"><p>{t('namespaces')}</p><p className="break-all font-mono">Claude: {account.claude_namespace}</p><p className="break-all font-mono">Codex: {account.codex_namespace}</p></div>}
        <div className="flex justify-end gap-2">
            <Button type="button" variant="outline" onClick={() => setIsOpen(false)}>{t('cancel')}</Button>
            <Button type="submit" disabled={pending || !form.name.trim()}>{t('save')}</Button>
        </div>
    </form>;
}

// AccountActions 是顶栏右上角的新建入口, 与其他页面的「+」同一套按钮外观。
export function AccountActions() {
    return <MorphingDialog>
        <MorphingDialogTrigger className={PAGE_ACTION_BUTTON_CLASS}>
            <Plus className="size-5 transition-colors duration-300" />
        </MorphingDialogTrigger>
        <MorphingDialogContainer>
            <MorphingDialogContent className={DIALOG_CLASS}><AccountForm /></MorphingDialogContent>
        </MorphingDialogContainer>
    </MorphingDialog>;
}

// AccountRow 是一行账号: 拖柄在最前, 其余五列与表头共用 ROW_GRID。按住行内空白也能拖。
function AccountRow({ account, onDelete, deleting }: { account: Account; onDelete: () => void; deleting: boolean }) {
    const t = useTranslations('persona');
    const sortable = useSortableRow({ id: account.id });
    return <li ref={sortable.setNodeRef} style={sortable.style} {...sortable.pressProps}
        className={cn('group/row flex flex-wrap items-center gap-x-4 gap-y-1 px-4 py-2.5 text-sm', ROW_GRID, sortable.isDragging && LIFTED_CLASS)}>
        <SortableHandle label={t('dragAccountRow')} row={sortable} className="justify-self-start" />
        <strong className="min-w-0 flex-1 truncate text-base md:flex-none" title={account.name}>{account.name}</strong>
        <span className="order-last min-w-0 basis-full truncate text-muted-foreground md:order-none md:basis-auto" title={account.site}>{account.site || '—'}</span>
        <span className="order-last min-w-0 basis-full truncate font-mono text-xs md:order-none md:basis-auto" title={account.proxy_url || t('noProxy')}>{account.proxy_url || t('noProxy')}</span>
        <span className="order-last min-w-0 basis-full truncate text-muted-foreground md:order-none md:basis-auto" title={account.remark}>{account.remark}</span>
        <span className="flex shrink-0 justify-end gap-1.5">
            <MorphingDialog>
                <MorphingDialogTrigger className={buttonVariants({ size: 'xs', variant: 'outline' })}>{t('edit')}</MorphingDialogTrigger>
                <MorphingDialogContainer>
                    <MorphingDialogContent className={DIALOG_CLASS}><AccountForm account={account} /></MorphingDialogContent>
                </MorphingDialogContainer>
            </MorphingDialog>
            <Button size="xs" variant="destructive" disabled={deleting} onClick={onDelete}>{t('delete')}</Button>
        </span>
    </li>;
}

export function Accounts() {
    const t = useTranslations('persona');
    const list = useAccountList();
    const remove = useDeleteAccount();
    const accounts = useMemo(() => list.data ?? [], [list.data]);
    const [storedOrder, setStoredOrder] = useState<number[]>(readAccountOrder);
    const ordered = useMemo(() => {
        const byID = new Map(accounts.map((account) => [account.id, account]));
        const seen = new Set<number>();
        const result: Account[] = [];
        for (const id of storedOrder) {
            const account = byID.get(id);
            if (account && !seen.has(id)) {
                seen.add(id);
                result.push(account);
            }
        }
        for (const account of accounts) {
            if (!seen.has(account.id)) result.push(account);
        }
        return result;
    }, [accounts, storedOrder]);
    const handleDragEnd = useCallback(({ active, over }: DragEndEvent) => {
        if (!over || active.id === over.id) return;
        const ids = ordered.map((account) => account.id);
        const from = ids.indexOf(Number(active.id));
        const to = ids.indexOf(Number(over.id));
        if (from < 0 || to < 0) return;
        const next = moveItem(ids, from, to);
        setStoredOrder(next);
        writeAccountOrder(next);
    }, [ordered]);
    return <div className="h-full overflow-y-auto overscroll-contain space-y-4 pb-28 md:pb-6">
        <h2 className="text-lg font-semibold">{t('accountsPage')}</h2>
        {list.error && <p role="alert" className="text-destructive">{list.error.message}</p>}
        {list.isPending && <p>{t('loading')}</p>}
        {accounts.length > 0 && <div className="overflow-hidden rounded-2xl border">
            <div className={cn('hidden border-b bg-muted/40 px-4 py-2 text-xs font-medium text-muted-foreground', ROW_GRID)}>
                <span /><span>{t('name')}</span><span>{t('site')}</span><span>{t('proxy_url')}</span><span>{t('remark')}</span><span className="sr-only">{t('edit')}</span>
            </div>
            <SortableDndContext onDragEnd={handleDragEnd}>
                <SortableContext items={ordered.map((account) => account.id)} strategy={verticalListSortingStrategy}>
                    <ul className="divide-y">
                        {ordered.map((account) => <AccountRow key={account.id} account={account} deleting={remove.isPending}
                            onDelete={() => { void remove.mutateAsync(account.id).catch((error: unknown) => toast.error(error instanceof Error ? error.message : String(error))); }} />)}
                    </ul>
                </SortableContext>
            </SortableDndContext>
        </div>}
    </div>;
}
