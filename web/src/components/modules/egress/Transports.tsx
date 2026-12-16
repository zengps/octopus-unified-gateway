import { formatSeconds } from '@/lib/utils';
import { Layers } from 'lucide-react';
import { useFormatter, useTranslations } from 'use-intl';
import type { EgressTransport } from '@/api/egress';
import { Badge } from '@/components/ui/badge';
import { ExpandableRow } from './Visuals';

const POOL_FIELDS = ['inFlight', 'idle', 'active', 'dials', 'reused', 'resumed'] as const;
const EVENT_FIELDS = ['time', 'httpStatus', 'outcome', 'duration', 'bytesOut', 'bytesIn', 'error'] as const;
const EVENT_CELL = 'block min-w-0 break-words lg:table-cell lg:px-2 lg:py-2';

export function TransportGenerations({ transports }: { transports: EgressTransport[] }) {
    const t = useTranslations('persona');
    const format = useFormatter();
    return <section className="min-w-0 space-y-1.5">
        {transports.length === 0 && <p className="text-base text-muted-foreground">{t('noTransports')}</p>}
        {transports.map((transport) => {
            const poolValues = [transport.status.in_flight, transport.status.pool.idle, transport.status.pool.active, transport.status.pool.dials, transport.status.pool.reused, transport.status.pool.resumed];
            const proxy = !transport.status.proxy || transport.status.proxy === 'direct' ? t('directExit') : transport.status.proxy;
            const persona = transport.status.kind === 'plain' ? t('none') : transport.status.kind === 'claude-code' ? 'Claude Code' : transport.status.kind === 'codex-cli' ? 'Codex CLI' : transport.status.kind;
            return <ExpandableRow key={transport.generation} summary={<span className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-sm xl:flex-nowrap">
                <Layers className="size-3.5 shrink-0 text-muted-foreground" aria-hidden="true" />
                <span className="min-w-0 max-w-[16rem] truncate text-base font-medium" title={`${transport.channel_name} / ${transport.key_name}`}>{transport.channel_name} / {transport.key_name}</span>
                <span className="shrink-0 text-muted-foreground tabular-nums">#{transport.generation}</span>
                <span className="min-w-0 flex-1 truncate font-mono text-muted-foreground" title={proxy}>{proxy}</span>
                <span className="min-w-0 max-w-[10rem] truncate text-muted-foreground" title={transport.status.profile}>{transport.status.profile || persona}</span>
                <span className="shrink-0 text-muted-foreground tabular-nums">{t('inFlight')} {format.number(transport.status.in_flight)}</span>
                {transport.retired && <Badge variant="outline" className="shrink-0 px-1.5 py-0 text-xs text-amber-600 dark:text-amber-400">{t('retired')}</Badge>}
            </span>}>
                <p className="mb-3 break-all text-sm text-muted-foreground">{[persona, transport.status.profile, proxy].filter(Boolean).join(' · ')}</p>
                <dl className="grid grid-cols-2 gap-2 rounded-lg bg-muted/40 p-3 sm:grid-cols-6">
                    {POOL_FIELDS.map((field, index) => <div key={field} className="min-w-0 space-y-1">
                        <dt className="break-words text-xs text-muted-foreground">{t(field)}</dt>
                        <dd className="break-all text-base font-semibold tabular-nums">{format.number(poolValues[index])}</dd>
                    </div>)}
                </dl>
                <details className="min-w-0 border-t border-border pt-3">
                    <summary className="cursor-pointer text-sm font-medium text-muted-foreground">{t('recentEvents')} ({format.number(transport.status.recent?.length ?? 0)})</summary>
                    {!transport.status.recent?.length ? <p className="mt-3 text-sm text-muted-foreground">{t('noEventsYet')}</p> : <table className="mt-3 block w-full text-left text-sm lg:table lg:table-fixed">
                        <colgroup className="hidden lg:table-column-group">
                            {[9, 7, 14, 9, 9, 9, 43].map((width, index) => <col key={EVENT_FIELDS[index]} style={{ width: `${width}%` }} />)}
                        </colgroup>
                        <thead className="hidden lg:table-header-group"><tr>
                            {EVENT_FIELDS.map((field) => <th key={field} scope="col" className="px-2 pb-2 font-medium text-muted-foreground [overflow-wrap:anywhere]">{t(field)}</th>)}
                        </tr></thead>
                        <tbody className="block space-y-2 lg:table-row-group lg:space-y-0">{transport.status.recent.map((event, index) => <tr key={index} className="grid min-w-0 grid-cols-2 gap-x-3 gap-y-2 rounded-lg border border-border p-3 align-top lg:table-row lg:rounded-none lg:border-x-0 lg:border-b-0 lg:p-0">
                            <td className={`${EVENT_CELL} tabular-nums`} title={format.dateTime(new Date(event.at), { dateStyle: 'medium', timeStyle: 'medium' })}>
                                <span className="mb-1 block text-xs text-muted-foreground lg:hidden">{t('time')}</span>
                                {format.dateTime(new Date(event.at), { hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false })}
                            </td>
                            <td className={`${EVENT_CELL} tabular-nums`}><span className="mb-1 block text-xs text-muted-foreground lg:hidden">{t('httpStatus')}</span>{event.status}</td>
                            <td className={`${EVENT_CELL} [overflow-wrap:anywhere] ${event.outcome === 'ok' ? 'text-emerald-600 dark:text-emerald-400' : 'text-destructive'}`} title={event.outcome}><span className="mb-1 block text-xs text-muted-foreground lg:hidden">{t('outcome')}</span>{t.has(`eventOutcome.${event.outcome}`) ? t(`eventOutcome.${event.outcome}`) : t('eventOutcome.unknown')}</td>
                            <td className={`${EVENT_CELL} tabular-nums`}><span className="mb-1 block text-xs text-muted-foreground lg:hidden">{t('duration')}</span>{formatSeconds(event.duration_ms)}</td>
                            <td className={`${EVENT_CELL} tabular-nums [overflow-wrap:anywhere]`}><span className="mb-1 block text-xs text-muted-foreground lg:hidden">{t('bytesOut')}</span>{format.number(event.bytes_out)}</td>
                            <td className={`${EVENT_CELL} tabular-nums [overflow-wrap:anywhere]`}><span className="mb-1 block text-xs text-muted-foreground lg:hidden">{t('bytesIn')}</span>{format.number(event.bytes_in)}</td>
                            <td className={`${EVENT_CELL} col-span-2 text-destructive [overflow-wrap:anywhere]`}><span className="mb-1 block text-xs text-muted-foreground lg:hidden">{t('error')}</span>{event.error || event.retry_after || '—'}</td>
                        </tr>)}</tbody>
                    </table>}
                </details>
            </ExpandableRow>;
        })}
    </section>;
}
