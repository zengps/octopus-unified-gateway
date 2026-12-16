import { useState } from 'react';
import { Plus, Trash2, Pencil, Check, RefreshCw, ChevronDown } from 'lucide-react';
import { useTranslations } from 'use-intl';
import { Input } from '@/components/ui/input';
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover';
import { Switch } from '@/components/ui/switch';
import { IconButton } from '@/components/common/IconButton';
import { useModelProbe } from './probe';
import { grantKey, type ChannelFormState } from './state';

// maskKey 显示凭据尾部, 其余以点替代。
function maskKey(key: string) {
    return key.length <= 8 ? key : `${key.slice(0, 3)}••••${key.slice(-4)}`;
}

// FormKeys 渠道凭据的增删改。
// 凭据改名后其授权要跟着改名, 否则授权会指向已不存在的凭据; 删除凭据同时删掉它的全部授权。
export function FormKeys({ state, setState }: {
    state: ChannelFormState;
    setState: (next: ChannelFormState) => void;
}) {
    const t = useTranslations('channel.form');
    const { probe, pendingKey } = useModelProbe();
    const [editing, setEditing] = useState<number | null>(null);
    const [draft, setDraft] = useState({ name: '', key: '' });
    const [presetOpen, setPresetOpen] = useState(false);

    const renameGrants = (from: string, to: string) => {
        const grants = new Map(state.grants);
        for (const modelName of state.models) {
            const old = grantKey(modelName, from);
            const grant = grants.get(old);
            if (grant === undefined) continue;
            grants.delete(old);
            grants.set(grantKey(modelName, to), grant);
        }
        return grants;
    };

    const commit = (index: number) => {
        const name = draft.name.trim();
        if (!name || state.keys.some((k, i) => i !== index && k.name === name)) return;
        const previous = state.keys[index].name;
        setState({
            ...state,
            keys: state.keys.map((k, i) => (i === index ? { ...k, name, key: draft.key.trim() } : k)),
            grants: name === previous ? state.grants : renameGrants(previous, name),
        });
        setEditing(null);
    };

    const remove = (index: number) => {
        const removed = state.keys[index].name;
        const grants = new Map(state.grants);
        for (const modelName of state.models) grants.delete(grantKey(modelName, removed));
        setState({ ...state, keys: state.keys.filter((_, i) => i !== index), grants });
    };

    const grantCount = (keyName: string) =>
        state.models.filter((m) => (state.grants.get(grantKey(m, keyName)) ?? 0) !== 0).length;

    // 凭据统一按「号N」命名(语言包 keyNamePreset), 新凭据取本渠道最小的空号; 名称在渠道内唯一。
    const presetName = (n: number) => t('keyNamePreset', { n });
    const nextFreeName = () => {
        let n = 1;
        while (state.keys.some((k) => k.name === presetName(n))) n += 1;
        return presetName(n);
    };
    // namePresets 列出给第 index 条凭据挑的号: 去掉本渠道其他凭据已占用的, 至少给到比现有凭据数多三个。
    const namePresets = (index: number) => {
        const taken = new Set(state.keys.filter((_, i) => i !== index).map((k) => k.name));
        const names: string[] = [];
        for (let n = 1; n <= Math.max(5, state.keys.length + 3); n += 1) {
            if (!taken.has(presetName(n))) names.push(presetName(n));
        }
        return names;
    };

    const add = () => {
        const name = nextFreeName();
        setState({ ...state, keys: [...state.keys, { name, key: '', enabled: true, account_id: 0 }] });
        setDraft({ name, key: '' });
        setEditing(state.keys.length);
    };

    return (
        // 撑满步骤区高度, 凭据列表内部滚动。
        <div className="flex flex-col gap-3 h-full min-h-0">
            <div className="flex items-center justify-between shrink-0">
                <span className="text-sm font-medium">{t('keys')} ({state.keys.length})</span>
                <IconButton onClick={add} className="size-9" tip={t('keyAdd')}>
                    <Plus className="size-4" />
                </IconButton>
            </div>

            <div className="flex-1 min-h-0 overflow-y-auto overscroll-contain space-y-2">
                {state.keys.map((channelKey, index) => editing === index ? (
                    <div key={index} className="flex items-center gap-2 rounded-xl border border-border p-2">
                        {/* 名称可直接填, 也可从「号N」里挑: 同一渠道的凭据统一按号编, 列表里只给本渠道还没用过的号。 */}
                        <div className="flex w-36 shrink-0 items-center">
                            <Input
                                value={draft.name}
                                onChange={(e) => setDraft({ ...draft, name: e.target.value })}
                                placeholder={t('keyName')}
                                className="h-9 rounded-l-lg rounded-r-none"
                            />
                            <Popover open={presetOpen} onOpenChange={setPresetOpen}>
                                <PopoverTrigger asChild>
                                    <button
                                        type="button"
                                        aria-label={t('keyNamePresets')}
                                        className="flex h-9 shrink-0 items-center rounded-r-lg border border-l-0 border-input px-1.5 text-muted-foreground hover:bg-muted hover:text-foreground"
                                    >
                                        <ChevronDown className="size-4" />
                                    </button>
                                </PopoverTrigger>
                                <PopoverContent align="start" className="max-h-64 w-36 overflow-y-auto p-1">
                                    {namePresets(index).map((name) => (
                                        <button
                                            key={name}
                                            type="button"
                                            onClick={() => { setDraft({ ...draft, name }); setPresetOpen(false); }}
                                            className={`flex w-full rounded-md px-2 py-1.5 text-left text-sm hover:bg-muted ${name === draft.name.trim() ? 'font-semibold text-primary' : ''}`}
                                        >
                                            {name}
                                        </button>
                                    ))}
                                </PopoverContent>
                            </Popover>
                        </div>
                        <Input
                            value={draft.key}
                            onChange={(e) => setDraft({ ...draft, key: e.target.value })}
                            placeholder={t('apiKey')}
                            className="rounded-lg h-9 flex-1"
                        />
                        <IconButton
                            onClick={() => commit(index)}
                            disabled={!draft.name.trim()}
                            className="size-9"
                            tip={t('save')}
                        >
                            <Check className="size-4" />
                        </IconButton>
                    </div>
                ) : (
                    <div key={index} className="flex items-center gap-3 rounded-xl border border-border px-3 py-2">
                        <span className="text-sm font-medium truncate w-32">{channelKey.name}</span>
                        <span className="text-xs font-mono text-muted-foreground flex-1 truncate">
                            {channelKey.key ? maskKey(channelKey.key) : t('keyEmpty')}
                        </span>
                        {/* 只显示该凭据自己的授权数, 模型集合是渠道级共享的, 总数对每条凭据都一样, 摆出来会被误读成它已获取的模型数。 */}
                        <span className="text-xs text-muted-foreground tabular-nums">
                            {grantCount(channelKey.name)}
                        </span>
                        <Switch
                            checked={channelKey.enabled}
                            onCheckedChange={(checked) => setState({
                                ...state,
                                keys: state.keys.map((k, i) => (i === index ? { ...k, enabled: checked } : k)),
                            })}
                        />
                        {/* 逐条凭据探测: 各凭据在上游被授权的模型不同, 需按凭据分别取回。 */}
                        <IconButton
                            onClick={() => probe(state, setState, channelKey.name)}
                            disabled={pendingKey !== null || !channelKey.key.trim() || !state.base_url.trim()}
                            className="size-8"
                            tip={t('modelRefresh')}
                        >
                            <RefreshCw className={`size-4 ${pendingKey === channelKey.name ? 'animate-spin' : ''}`} />
                        </IconButton>
                        <IconButton
                            onClick={() => { setDraft({ name: channelKey.name, key: channelKey.key }); setEditing(index); }}
                            className="size-8"
                            tip={t('edit')}
                        >
                            <Pencil className="size-4" />
                        </IconButton>
                        <IconButton
                            onClick={() => remove(index)}
                            className="size-8 hover:text-destructive"
                            tip={t('delete')}
                        >
                            <Trash2 className="size-4" />
                        </IconButton>
                    </div>
                ))}
            </div>
        </div>
    );
}
