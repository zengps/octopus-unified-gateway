import type { ScheduledProbeTarget } from '@/api/scheduled-probe';
import type { ChannelGrantCandidate } from '@/api/channel';

// 多选值把三个字段都编进去：渠道、凭据、模型。
// 后端的目标粒度只到 (渠道, 模型)，凭据那一段不进提交体，而是在提交前折算成
// excluded_keys —— 用户勾选的是"哪把钥匙"，目标仍然是"哪条通道的哪个模型"。
//
// 分隔符用不可见字符而不是 ':' 之类：模型名里带冒号、斜杠的都不罕见，
// 拿可见字符拼接迟早会撞键，把两个不同的目标解码成同一个。
const SEP = '\u0000';

// ParsedTargetOption 是一条选项解码后的全部信息。
export type ParsedTargetOption = {
    channelId: number;
    keyName: string;
    modelName: string;
    target: ScheduledProbeTarget;
};

// targetKey 生成多选值。keyName 为空表示"整条目标"（按渠道与模型复原，不带凭据筛选）。
export function targetKey(channelId: number, keyName: string, modelName: string): string {
    return `${channelId}${SEP}${keyName}${SEP}${modelName}`;
}

// targetFromKey 解码多选值。
//
// 与后端 targetKey（internal/op/scheduled_probe.go:333）同名但不是同一个东西：那个是 (渠道, 模型) 两段，
// 用于目标去重；这里是三段，多一段凭据名供界面使用。
//
// 校验渠道号必须是正整数、模型名非空；凭据名允许为空，但要能解码出第三段
// —— 少一段说明这不是本界面产生的值，宁可当作无效（返回 null）也不要猜。
export function targetFromKey(value: string): ParsedTargetOption | null {
    const parts = value.split(SEP);
    if (parts.length !== 3) return null;
    const [channel, keyName, modelName] = parts;
    const channelId = Number(channel);
    if (!/^[1-9]\d*$/.test(channel) || !Number.isSafeInteger(channelId)) return null;
    if (!modelName.trim()) return null;
    return { channelId, keyName, modelName, target: { channel_id: channelId, model_name: modelName } };
}

// targetValueOf 把后端的 (渠道, 模型) 目标还原成界面上的多选值，用于编辑时回填。
//
// 目标上不记凭据，故这里只能填一个空凭据段：回填出来的选项不带 key 名，
// 调用方必须再用 targetValueForKey 换成一条真实存在的凭据 —— 否则
// 用户在编辑框里会看到一个"空的凭据名"，而目标本身其实是有 key 的。
export function targetValueOf(target: ScheduledProbeTarget): string {
    return targetKey(target.channel_id, '', target.model_name);
}

// TargetRow 是下拉里的一行: 一个 (渠道, 凭据, 模型) 目标, value 是 targetKey 的三段编码。
export type TargetRow = {
    value: string;
    keyName: string;
    modelName: string;
};

// TargetGroup 是下拉里的一个渠道分组。
export type TargetGroup = {
    channelId: number;
    channelName: string;
    rows: TargetRow[];
    // keyNames 是该渠道出现过的凭据名。只有一把时行内不再重复写凭据名：
    // "一个渠道配一把钥匙"是最常见的情形，每条都标一遍只会把模型名挤窄。
    keyNames: string[];
};

// groupTargetOptions 把候选授权按渠道分组，每个 (渠道, 凭据, 模型) 一行。
//
// 同名凭据去重：后端按名字定位凭据，重复的名字会指向同一条，渲染两遍只会让用户以为漏勾了其中一条。
// 排序定死在渠道名与模型名上：候选的到达顺序取决于后端拼装，每次打开下拉换一个次序会让人以为选项变了。
export function groupTargetOptions(candidates: ChannelGrantCandidate[]): TargetGroup[] {
    const byChannel = new Map<number, TargetGroup>();
    const seen = new Set<string>();
    for (const candidate of candidates) {
        const value = targetKey(candidate.channel_id, candidate.key_name, candidate.model_name);
        if (seen.has(value)) continue;
        seen.add(value);
        let group = byChannel.get(candidate.channel_id);
        if (!group) {
            group = { channelId: candidate.channel_id, channelName: candidate.channel_name, rows: [], keyNames: [] };
            byChannel.set(candidate.channel_id, group);
        }
        group.rows.push({ value, keyName: candidate.key_name, modelName: candidate.model_name });
        if (!group.keyNames.includes(candidate.key_name)) group.keyNames.push(candidate.key_name);
    }
    const groups = [...byChannel.values()];
    groups.sort((left, right) => left.channelName.localeCompare(right.channelName));
    for (const group of groups) {
        group.rows.sort(
            (left, right) =>
                left.modelName.localeCompare(right.modelName) || left.keyName.localeCompare(right.keyName),
        );
    }
    return groups;
}

// targetValuesFor 列出一个目标"实际在测的每一把钥匙"，用于编辑框回填多选。
//
// 回填只给一条是不行的: 提交时没勾到的凭据会进 excluded_keys(见 targetsOf), 于是原样打开、
// 原样保存也会把多凭据的目标收窄成一条 —— 用户只想改个间隔, 监控范围却被改小了。
// 因此这里必须把"未被排除的凭据"全部回填, 让这次往返是恒等的。
//
// 两种退回情形都保持"只给一条", 因为多选值直接决定提交体:
// 候选还没到(首次渲染)或该 (渠道, 模型) 在候选里查不到时, 回填整条目标的空凭据值;
// 该目标下的凭据被全部排除时, 只回填第一条 —— 全填上等于把用户明确排除掉的凭据又打开。
export function targetValuesFor(
    target: ScheduledProbeTarget,
    candidates: ChannelGrantCandidate[],
): string[] {
    const keys: string[] = [];
    for (const candidate of candidates) {
        if (candidate.channel_id !== target.channel_id || candidate.model_name !== target.model_name) continue;
        if (!keys.includes(candidate.key_name)) keys.push(candidate.key_name);
    }
    if (keys.length === 0) return [targetValueOf(target)];
    const excluded = target.excluded_keys ?? [];
    const kept = keys.filter((keyName) => !excluded.includes(keyName));
    if (kept.length === 0) return [targetKey(target.channel_id, keys[0], target.model_name)];
    return kept.map((keyName) => targetKey(target.channel_id, keyName, target.model_name));
}

// targetsOf 把界面上的多选值折算成后端提交体。
//
// 关键：同一个 (渠道, 模型) 下的多条凭据必须折成一个目标，没勾到的凭据进 excluded_keys。
// 目标粒度就是 (渠道, 模型)，直接按 (渠道, 凭据, 模型) 一条条提交会提交出重复目标，
// 后端的校验会拒绝，或者把同一对渠道模型拆成两条互相覆盖的目标。
// 勾到该 (渠道, 模型) 下的全部凭据时留空 excluded_keys 而不是列出所有名字：
// 空表示"没有排除项"，将来渠道新增凭据也会自动纳入监控；列全了则把将来的新凭据也一并挡在门外。
export function targetsOf(values: string[], candidates: ChannelGrantCandidate[]): ScheduledProbeTarget[] {
    const allKeys = new Map<string, string[]>();
    for (const candidate of candidates) {
        const pair = `${candidate.channel_id}${SEP}${candidate.model_name}`;
        const keys = allKeys.get(pair) ?? [];
        if (!keys.includes(candidate.key_name)) keys.push(candidate.key_name);
        allKeys.set(pair, keys);
    }

    const order: { channelId: number; modelName: string }[] = [];
    const picked = new Map<string, Set<string>>();
    for (const value of values) {
        const parsed = targetFromKey(value);
        if (!parsed) continue;
        const pair = `${parsed.channelId}${SEP}${parsed.modelName}`;
        if (!picked.has(pair)) {
            picked.set(pair, new Set());
            order.push({ channelId: parsed.channelId, modelName: parsed.modelName });
        }
        picked.get(pair)?.add(parsed.keyName);
    }

    return order.map(({ channelId, modelName }) => {
        const pair = `${channelId}${SEP}${modelName}`;
        const chosen = picked.get(pair) ?? new Set<string>();
        const keys = allKeys.get(pair) ?? [];
        // 候选里查不到这一对（渠道刚被停用或删除）时保持空排除项：宁可不排除，
        // 也不要凭一份过期的候选列表给出一条错误的监控范围。
        const excluded = keys.filter((keyName) => !chosen.has(keyName));
        return { channel_id: channelId, model_name: modelName, excluded_keys: excluded };
    });
}
