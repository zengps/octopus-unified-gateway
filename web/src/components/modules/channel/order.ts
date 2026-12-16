// 渠道行顺序的本地存储键: 顺序是展示偏好, 不是后端数据, 也和路由优先级无关, 存在本机。
const CHANNEL_ORDER_STORAGE_KEY = 'octopus.channel.order';

// readStoredChannelOrder 读出已存的行顺序; 读不到或内容损坏时按没有存过处理(回落名称正序)。
export function readStoredChannelOrder(): number[] {
    try {
        const raw = localStorage.getItem(CHANNEL_ORDER_STORAGE_KEY);
        if (!raw) return [];
        const parsed: unknown = JSON.parse(raw);
        if (!Array.isArray(parsed)) return [];
        return parsed.filter((id): id is number => typeof id === 'number');
    } catch {
        return [];
    }
}

// writeStoredChannelOrder 把当前行顺序写回存储; 拖动落点后即写, 不等下一次渲染。
export function writeStoredChannelOrder(order: number[]) {
    try {
        localStorage.setItem(CHANNEL_ORDER_STORAGE_KEY, JSON.stringify(order));
    } catch {
        // 隐私模式等写不进去的场景按不持久化处理, 不影响本次拖动。
    }
}

// moveItem 把一项从 from 挪到 to, 其余项的先后不变。
export function moveItem<T>(list: T[], from: number, to: number): T[] {
    const result = [...list];
    const [moved] = result.splice(from, 1);
    result.splice(to, 0, moved);
    return result;
}

// mergeDisplayedOrder 把搜索/筛选后看到的新顺序写回完整顺序:
// 显示中的渠道按新顺序依次占住它们原来的位置, 被藏起来的渠道原地不动 —— 一次拖动不该打乱看不见的那些行的相对位置。
// next 里若有完整列表还不认识的 id(例如刚出现、尚未进存储的渠道), 按顺序追加到末尾, 不会丢。
export function mergeDisplayedOrder(full: number[], displayed: number[], next: number[]): number[] {
    const displayedSet = new Set(displayed);
    let cursor = 0;
    const merged = full.map((id) => (displayedSet.has(id) ? next[cursor++] : id));
    while (cursor < next.length) merged.push(next[cursor++]);
    return merged;
}