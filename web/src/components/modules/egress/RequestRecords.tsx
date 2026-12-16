import { formatSeconds } from '@/lib/utils';
import { useMemo } from 'react';
import { useFormatter, useTranslations } from 'use-intl';
import type { EgressAccount, EgressTransport } from '@/api/egress';

const FIELDS = ['time', 'account', 'channelKey', 'eventProxy', 'httpStatus', 'outcome', 'duration', 'bytesOut', 'bytesIn', 'error'] as const;
const CELL = 'block min-w-0 break-words lg:table-cell lg:px-2 lg:py-3';

// History keeps each event beside its immutable generation snapshot. In
// particular, never attach the account's current observed IP to an old event.
export function RequestRecords({ transports, accounts }: { transports: EgressTransport[]; accounts: EgressAccount[] }) {
    const t = useTranslations('persona');
    const format = useFormatter();
    const names = useMemo(() => new Map(accounts.map((account) => [account.account_id, account.name])), [accounts]);
    const events = useMemo(() => transports.flatMap((transport) =>
        (transport.status.recent ?? []).map((event, index) => ({ transport, event, index }))
    ).sort((a, b) => new Date(b.event.at).getTime() - new Date(a.event.at).getTime()).slice(0, 100), [transports]);

    const label = (field: typeof FIELDS[number]) => <span className="mb-1 block text-xs text-muted-foreground lg:hidden">{t(field)}</span>;
    return <section className="min-w-0 rounded-xl border border-border bg-card p-3 text-card-foreground">
        {events.length === 0 ? <p className="text-base text-muted-foreground">{t('noEventsYet')}</p> : <table className="block w-full text-left text-sm lg:table lg:table-fixed">
            <colgroup className="hidden lg:table-column-group">
                {[8, 10, 14, 17, 5, 10, 8, 5, 5, 18].map((width, index) => <col key={FIELDS[index]} style={{ width: `${width}%` }} />)}
            </colgroup>
            <thead className="hidden lg:table-header-group"><tr>
                {FIELDS.map((field) => <th key={field} scope="col" className="px-2 pb-2 font-medium text-muted-foreground [overflow-wrap:anywhere]">{t(field)}</th>)}
            </tr></thead>
            <tbody className="block space-y-3 lg:table-row-group lg:space-y-0">{events.map(({ transport, event, index }) => <tr key={`${transport.generation}/${index}`} className="grid min-w-0 grid-cols-2 gap-x-3 gap-y-2 rounded-xl border border-border p-3 align-top lg:table-row lg:rounded-none lg:border-x-0 lg:border-b-0 lg:p-0">
                <td className={`${CELL} tabular-nums`} title={format.dateTime(new Date(event.at), { dateStyle: 'medium', timeStyle: 'medium' })}>
                    {label('time')}
                    {format.dateTime(new Date(event.at), { hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false })}
                </td>
                <td className={`${CELL} [overflow-wrap:anywhere]`}>{label('account')}{names.get(transport.status.account_id ?? 0) ?? (transport.status.account_id ? `#${transport.status.account_id}` : '—')}</td>
                <td className={`${CELL} [overflow-wrap:anywhere]`}>{label('channelKey')}{transport.channel_name} / {transport.key_name}</td>
                <td className={`${CELL} font-mono [overflow-wrap:anywhere]`}>{label('eventProxy')}{transport.status.proxy === 'direct' ? t('directExit') : transport.status.proxy || '—'}</td>
                <td className={`${CELL} tabular-nums`}>{label('httpStatus')}{event.status || '—'}</td>
                <td className={`${CELL} [overflow-wrap:anywhere] ${event.outcome === 'ok' ? 'text-emerald-600 dark:text-emerald-400' : 'text-destructive'}`} title={event.outcome}>{label('outcome')}{t.has(`eventOutcome.${event.outcome}`) ? t(`eventOutcome.${event.outcome}`) : t('eventOutcome.unknown')}</td>
                <td className={`${CELL} tabular-nums [overflow-wrap:anywhere]`}>{label('duration')}{formatSeconds(event.duration_ms)}</td>
                <td className={`${CELL} tabular-nums [overflow-wrap:anywhere]`}>{label('bytesOut')}{format.number(event.bytes_out)}</td>
                <td className={`${CELL} tabular-nums [overflow-wrap:anywhere]`}>{label('bytesIn')}{format.number(event.bytes_in)}</td>
                <td className={`${CELL} col-span-2 text-destructive [overflow-wrap:anywhere]`}>{label('error')}{event.error || event.retry_after || '—'}</td>
            </tr>)}</tbody>
        </table>}
    </section>;
}
