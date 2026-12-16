import type { ReactNode } from 'react';
import { Globe2, Layers, RefreshCw, Target, Users, type LucideIcon } from 'lucide-react';
import { useFormatter, useTranslations } from 'use-intl';
import type { EgressStatus } from '@/api/egress';
import { InfoTip } from './Visuals';

function Tile({ icon: Icon, title, help, children }: { icon: LucideIcon; title: string; help?: string; children: ReactNode }) {
    return <section className="flex min-w-0 flex-col gap-2 rounded-2xl border border-border bg-card p-4 text-card-foreground">
        <h3 className="flex min-h-5 items-center gap-1.5 text-xs text-muted-foreground">
            <Icon className="size-3.5 shrink-0" aria-hidden="true" />
            <span className="min-w-0 truncate">{title}</span>
            {help && <span className="ml-auto"><InfoTip title={title} help={[help]} /></span>}
        </h3>
        {children}
    </section>;
}

// Ratios are drawn as a thin bar so measured and total counts read at a glance.
function RatioBar({ value, total }: { value: number; total: number }) {
    const percent = total > 0 ? Math.min(value / total, 1) * 100 : 0;
    return <div aria-hidden="true" className="h-1 w-full overflow-hidden rounded-full bg-muted">
        <span className="block h-full rounded-full bg-emerald-500" style={{ width: `${percent}%` }} />
    </div>;
}

// EgressSummary states five distinct facts: how many accounts exist, how many
// exits were measured, how many transport generations are live, how often
// account-bound handshakes resumed a session, and how many plain channels
// exist. Run counters and health checks are not repeated here — the channel
// list owns the former and the check section owns the latter.
export function EgressSummary({ status }: { status: EgressStatus }) {
    const t = useTranslations('persona');
    const format = useFormatter();
    const accounts = status.accounts;
    const transports = status.transports ?? [];
    const plain = status.plain;
    const withExit = accounts.filter((account) => account.proxy !== '');
    const measured = withExit.filter((account) => account.exit.status === 'ok').length;
    const sites = new Set(accounts.map((account) => account.site).filter(Boolean)).size;

    const handshakes = transports.reduce((sum, transport) => sum + transport.status.pool.dials, 0);
    const resumed = transports.reduce((sum, transport) => sum + transport.status.pool.resumed, 0);
    const resumeRate = handshakes > 0 ? Math.round(resumed / handshakes * 100) : null;
    const plainNew = plain.reduce((sum, channel) => sum + channel.new, 0);
    const plainReused = plain.reduce((sum, channel) => sum + channel.reused, 0);

    return <div className="grid grid-cols-2 gap-3 lg:grid-cols-5">
        <Tile icon={Users} title={t('account')}>
            <p className="text-2xl font-semibold tabular-nums">{format.number(accounts.length)}</p>
            <p className="text-xs text-muted-foreground tabular-nums">{t('siteCount', { count: sites })}</p>
        </Tile>
        <Tile icon={Target} title={t('exitColumn')} help={t('exitCacheHelp')}>
            <p className="flex flex-wrap items-baseline gap-x-1.5">
                <span className="text-2xl font-semibold tabular-nums">{format.number(measured)}</span>
                <span className="text-xs text-muted-foreground">/</span>
                <span className="text-base font-semibold tabular-nums text-muted-foreground">{format.number(withExit.length)}</span>
            </p>
            <div className="space-y-1">
                <p className="text-xs text-muted-foreground tabular-nums">{t('measuredExits', { measured, total: withExit.length })}</p>
                <RatioBar value={measured} total={withExit.length} />
            </div>
        </Tile>
        <Tile icon={Layers} title={t('liveGenerations')} help={t('transportHelp')}>
            <p className="text-2xl font-semibold tabular-nums">{format.number(transports.length)}</p>
            <p className="text-xs text-muted-foreground tabular-nums">{t('retiredCount', { count: transports.filter((transport) => transport.retired).length })}</p>
        </Tile>
        <Tile icon={RefreshCw} title={t('tlsResumeRate')} help={t('resumeRateHint')}>
            <p className="flex min-w-0 flex-wrap items-baseline gap-x-1">
                <span className="text-2xl font-semibold tabular-nums">{resumeRate === null ? '—' : `${resumeRate}%`}</span>
            </p>
            <p className="text-xs text-muted-foreground tabular-nums">{t('resumedOf', { resumed, total: handshakes })}</p>
        </Tile>
        <Tile icon={Globe2} title={t('plainChannels')} help={t('plainChannelsHelp')}>
            <p className="text-2xl font-semibold tabular-nums">{format.number(plain.length)}</p>
            <p className="text-xs text-muted-foreground tabular-nums">{t('newVsReused', { new: plainNew, reused: plainReused })}</p>
        </Tile>
    </div>;
}