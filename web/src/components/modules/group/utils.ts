import { probeDeadline, type Group, type GroupProbeResult } from '@/api/group';

export function normalizeKey(value: string) {
    return value.trim().toLowerCase();
}

export function memberKey(member: { channel_grant_id: number }) {
    return String(member.channel_grant_id);
}

export function matchesGroupName(modelName: string, groupKey: string) {
    if (!groupKey) return false;
    return modelName.toLowerCase().includes(groupKey);
}

// usableFirst 把能用的成员排到前面, 用不了的(本组停用、渠道或凭据停用)沉到后面。
// 成员顺序就是优先级, 而只有能用的成员参与选路: 一张卡上几十行, 停用的混在中间既插不上队,
// 也让人看不出"下一个是谁"。两段内部各自保持原有先后, 不重排已经排好的队列。
// 展示与提交都走这一个函数, 落库的优先级因此与看到的顺序一致。
export function usableFirst<T extends { enabled: boolean }>(members: T[]): T[] {
    const usable: T[] = [];
    const unusable: T[] = [];
    for (const member of members) (member.enabled ? usable : unusable).push(member);
    return [...usable, ...unusable];
}

// freshProbe 取该成员仍在有效期内的体检结论：过期的结论一律当没有，要看就重新测活。
// 有效期以结论自带的 expires_at 为准（定时测活按任务轮转周期给出），缺失时回落到兜底值。
// 后端读出来时已经滤过一遍（刷新、换设备都一致），这里再滤一次是为了页面开着不动时到点自己消失。
export function freshProbe(group: Group, itemId: number | undefined, now: number): GroupProbeResult | undefined {
    if (itemId === undefined) return undefined;
    const probe = group.runtime.probes?.[itemId];
    if (!probe) return undefined;
    return now < probeDeadline(probe) ? probe : undefined;
}

// 分组卡片顺序的本地存储键: 分组顺序是展示偏好, 不是后端数据, 存在本机。
const GROUP_ORDER_STORAGE_KEY = 'octopus.group.order';

// readStoredGroupOrder 读出已存的卡片顺序; 读不到或内容损坏时按没有存过处理。
export function readStoredGroupOrder(): number[] {
    try {
        const raw = localStorage.getItem(GROUP_ORDER_STORAGE_KEY);
        if (!raw) return [];
        const parsed: unknown = JSON.parse(raw);
        if (!Array.isArray(parsed)) return [];
        return parsed.filter((id): id is number => typeof id === 'number');
    } catch {
        return [];
    }
}

// writeStoredGroupOrder 把当前卡片顺序写回存储; 拖动落点后即写, 不等下一次渲染。
export function writeStoredGroupOrder(order: number[]) {
    try {
        localStorage.setItem(GROUP_ORDER_STORAGE_KEY, JSON.stringify(order));
    } catch {
        // 隐私模式等写不进去的场景按不持久化处理, 不影响本次拖动。
    }
}

// mergeGroupOrder 按已存顺序排列当前分组:
// 已删除的分组 id 被丢弃, 没进过存储的新分组保持相对顺序追加到末尾。
export function mergeGroupOrder(currentIds: number[], stored: number[]): number[] {
    const current = new Set(currentIds);
    const seen = new Set<number>();
    const result: number[] = [];
    for (const id of stored) {
        if (current.has(id) && !seen.has(id)) {
            seen.add(id);
            result.push(id);
        }
    }
    for (const id of currentIds) {
        if (!seen.has(id)) result.push(id);
    }
    return result;
}
