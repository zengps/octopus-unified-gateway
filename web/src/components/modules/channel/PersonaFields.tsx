import { useTranslations } from 'use-intl';
import { useAccountList } from '@/api/account';
import { useEgressProfiles } from '@/api/egress';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import type { ChannelFormState } from './state';

const selectClass = 'h-9 w-full rounded-lg border border-input bg-background px-2 text-sm';
const GATES = ['basic', 'any', 'ag'] as const;

export function PersonaFields({ state, setState }: { state: ChannelFormState; setState: (state: ChannelFormState) => void }) {
    const t = useTranslations('persona');
    const accounts = useAccountList();
    const profiles = useEgressProfiles(state.persona !== 'none');
    const change = (patch: Partial<ChannelFormState>) => setState({ ...state, ...patch });
    const gateLabel: Record<ChannelFormState['persona_gate'], string> = { basic: t('gateBasic'), any: t('gateAny'), ag: t('gateAg') };
    const gateHelp: Record<ChannelFormState['persona_gate'], string> = { basic: t('gateBasicHelp'), any: t('gateAnyHelp'), ag: t('gateAgHelp') };
    const moveOperation = (index: number, delta: number) => {
        const next = [...state.body_operations];
        [next[index], next[index + delta]] = [next[index + delta], next[index]];
        change({ body_operations: next });
    };
    return <div className="space-y-4 pb-2">
        <Label>{t('title')}</Label>
        <select aria-label={t('title')} className={selectClass} value={state.persona} onChange={(event) => change({ persona: event.target.value as ChannelFormState['persona'], persona_profile: '' })}>
            <option value="none">{t('none')}</option><option value="claude-code">Claude Code</option><option value="codex-cli">Codex CLI</option>
        </select>
        <p className="text-xs text-muted-foreground">{state.persona === 'none' ? t('personaNoneHelp') : t('personaHelp')}</p>
        {state.persona !== 'none' && <div className="space-y-2">
            <Label>{t('profile')}</Label>
            <select aria-label={t('profile')} className={selectClass} value={state.persona_profile} onChange={(event) => change({ persona_profile: event.target.value })}>
                <option value="">{t('familyDefault')}</option>
                {state.persona_profile && !profiles.data?.some((profile) => profile.id === state.persona_profile) && <option value={state.persona_profile}>{state.persona_profile}</option>}
                {profiles.data?.filter((profile) => profile.family === state.persona).map((profile) => <option key={profile.id} value={profile.id}>{profile.id}{profile.default ? ' *' : ''}</option>)}
            </select>
            {profiles.isPending && <p className="text-xs text-muted-foreground">{t('loading')}</p>}
            {profiles.error && <p role="alert" className="text-xs text-destructive">{t('profileUnavailable')}: {profiles.error.message}</p>}
            {profiles.data && !profiles.data.some((profile) => profile.family === state.persona) && <p className="text-xs text-muted-foreground">{t('profileEmpty')}</p>}
        </div>}
        {state.persona === 'claude-code' && <div className="grid grid-cols-2 gap-3">
            <label className="space-y-2 text-sm">{t('gate')}<select className={selectClass} value={state.persona_gate} onChange={(event) => change({ persona_gate: event.target.value as ChannelFormState['persona_gate'] })}>{GATES.map((value) => <option key={value} value={value}>{gateLabel[value]}</option>)}</select></label>
            <label className="space-y-2 text-sm">{t('auth')}<select className={selectClass} value={state.persona_auth} onChange={(event) => change({ persona_auth: event.target.value as ChannelFormState['persona_auth'] })}>{['x-api-key', 'bearer'].map((value) => <option key={value}>{value}</option>)}</select></label>
            <p className="col-span-2 text-xs text-muted-foreground">{gateHelp[state.persona_gate]}</p>
        </div>}
        {state.persona === 'codex-cli' && <label className="block space-y-2 text-sm">{t('instructions')}<select className={selectClass} value={state.persona_instructions} onChange={(event) => change({ persona_instructions: event.target.value as ChannelFormState['persona_instructions'] })}><option value="top">top</option><option value="fold">fold</option></select></label>}
        <label className="block space-y-2 text-sm">{t('isolation')}<select className={selectClass} value={state.isolation} onChange={(event) => change({ isolation: event.target.value as ChannelFormState['isolation'] })}><option value="standard">{t('standard')}</option><option value="strict">{t('strict')}</option></select></label>
        <p className="text-xs text-muted-foreground">{state.isolation === 'strict' ? t('strictHelp') : t('standardHelp')}</p>
        <Label>{t('accountBinding')}</Label>
        {accounts.error && <p role="alert" className="text-xs text-destructive">{accounts.error.message}</p>}
        {state.keys.map((key, index) => <label key={key.name} className="grid grid-cols-[1fr_2fr] items-center gap-2 text-sm"><span className="truncate">{key.name}</span><select className={selectClass} value={key.account_id} onChange={(event) => change({ keys: state.keys.map((item, position) => position === index ? { ...item, account_id: Number(event.target.value) } : item) })}>
            <option value={0}>{state.persona !== 'none' && state.isolation === 'standard' ? t('autoCreate') : t('unbound')}</option>
            {accounts.data?.map((account) => <option key={account.id} value={account.id}>{account.name}</option>)}
        </select></label>)}
        <div className="flex items-center justify-between"><Label>{t('bodyOperations')}</Label><Button type="button" size="sm" variant="outline" onClick={() => change({ body_operations: [...state.body_operations, { op: 'set', path: '', value: '' }] })}>{t('add')}</Button></div>
        {state.body_operations.map((operation, index) => <div key={index} className="space-y-2 rounded-lg border p-2">
            <div className="flex gap-2"><select aria-label={t('operation')} className={selectClass} value={operation.op} onChange={(event) => change({ body_operations: state.body_operations.map((item, position) => position === index ? { ...item, op: event.target.value as typeof operation.op } : item) })}>{['set', 'delete', 'array_prepend'].map((value) => <option key={value}>{value}</option>)}</select><Input aria-label={t('path')} placeholder={t('path')} value={operation.path} onChange={(event) => change({ body_operations: state.body_operations.map((item, position) => position === index ? { ...item, path: event.target.value } : item) })} /></div>
            {operation.op !== 'delete' && <Input aria-label={t('value')} placeholder={t('value')} value={operation.value ?? ''} onChange={(event) => change({ body_operations: state.body_operations.map((item, position) => position === index ? { ...item, value: event.target.value } : item) })} />}
            <div className="flex gap-2"><Button type="button" variant="ghost" size="sm" disabled={index === 0} onClick={() => moveOperation(index, -1)}>↑</Button><Button type="button" variant="ghost" size="sm" disabled={index === state.body_operations.length - 1} onClick={() => moveOperation(index, 1)}>↓</Button><Button type="button" variant="ghost" size="sm" onClick={() => change({ body_operations: state.body_operations.filter((_, position) => position !== index) })}>{t('delete')}</Button></div>
        </div>)}
    </div>;
}
