import { queryOptions, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { apiRequest } from './client';

/**
 * Account 是一个真实的站方账号(与后端 model.Account 对齐), 跨渠道、跨凭据共享同一套身份与出口。
 * 两个命名空间是 Claude Code 与 Codex CLI 身份派生的输入, 创建时由后端生成, 之后只读:
 * 改了它们站方就会看到一台新机器, 后端对改动命名空间的更新直接回 400。
 */
export type Account = {
    id: number;
    name: string; // 全局唯一。
    site: string; // 站方主体, 通常是上游域名。
    proxy_url: string; // 账号自有出口; 严格渠道必填。
    claude_namespace: string;
    codex_namespace: string;
    remark: string;
};

// AccountInput 是创建与更新共用的可编辑字段; 命名空间不在其中, 界面从不提交它们。
export type AccountInput = Pick<Account, 'name' | 'site' | 'proxy_url' | 'remark'>;

// accountListQueryOptions 供账号页、渠道凭据的账号选择与出口状态页共享同一份缓存。
export const accountListQueryOptions = queryOptions({
    queryKey: ['accounts', 'list'],
    queryFn: () => apiRequest<Account[]>('/api/v1/account/list'),
    refetchOnMount: 'always',
});

/**
 * 获取全部逻辑账号 Hook。
 *
 * @example
 * const { data: accounts = [] } = useAccountList();
 */
export function useAccountList(enabled = true) {
    return useQuery({ ...accountListQueryOptions, enabled });
}

/**
 * 创建逻辑账号 Hook; 命名空间由后端生成。
 *
 * @example
 * createAccount.mutate({ name: 'any-main', site: 'anyrouter.top', proxy_url: 'http://127.0.0.1:7001', remark: '' });
 */
export function useCreateAccount() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (data: AccountInput) =>
            apiRequest<Account>('/api/v1/account/create', { method: 'POST', body: data }),
        onSuccess: () => queryClient.invalidateQueries({ queryKey: ['accounts'] }),
    });
}

/**
 * 更新逻辑账号 Hook; 只提交可编辑字段, 命名空间保持不变。
 *
 * @example
 * updateAccount.mutate({ id: 1, name: 'any-main', site: 'anyrouter.top', proxy_url: '', remark: '' });
 */
export function useUpdateAccount() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (data: AccountInput & { id: number }) =>
            apiRequest<Account>('/api/v1/account/update', { method: 'POST', body: data }),
        onSuccess: () => queryClient.invalidateQueries({ queryKey: ['accounts'] }),
    });
}

/**
 * 删除逻辑账号 Hook; 仍有凭据绑定该账号时后端拒绝, 错误信息原样抛出。
 *
 * @example
 * deleteAccount.mutate(1);
 */
export function useDeleteAccount() {
    const queryClient = useQueryClient();
    return useMutation({
        mutationFn: (id: number) =>
            apiRequest<null>(`/api/v1/account/delete/${id}`, { method: 'DELETE' }),
        onSuccess: () => queryClient.invalidateQueries({ queryKey: ['accounts'] }),
    });
}
