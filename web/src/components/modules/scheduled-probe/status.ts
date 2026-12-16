import type { Group } from '@/api/group';
import type { ScheduledProbePoint, ScheduledProbeRow } from '@/api/scheduled-probe';

export const HISTORY_WINDOW_MS = 24 * 60 * 60 * 1000;
export const STRIP_SLOTS = 48;
export type HealthLevel = 'healthy' | 'degraded' | 'failed' | 'none';

export function latestPoint(row: ScheduledProbeRow): ScheduledProbePoint | undefined {
    const point = row.history.points.at(-1);
    if (!row.probed) return point;
    if (!point || row.probed_at >= point.probed_at) {
        return { probed_at: row.probed_at, ok: row.ok, latency_ms: row.latency_ms, message: row.message };
    }
    return point;
}

// Latest failure is abnormal; a recovered but unreliable recent history is degraded.
// IQ correctness is independent of availability and keeps its own candy verdict.
export function describeHealth(row: ScheduledProbeRow, now: number): HealthLevel {
    const latest = latestPoint(row);
    if (!latest || now - latest.probed_at >= HISTORY_WINDOW_MS) return 'none';
    if (!latest.ok) return 'failed';
    const recent = row.history.points.slice(-10);
    if (recent.length > 0 && recent.filter((point) => point.ok).length / recent.length < 0.9) return 'degraded';
    return 'healthy';
}

export type CollectionKind = 'ok' | 'paused' | 'outside' | 'failed' | 'waiting';

export function describeCollection(enabled: boolean, inWindow: boolean, row: ScheduledProbeRow): { kind: CollectionKind; message: string } {
    if (!enabled) return { kind: 'paused', message: '' };
    if (!inWindow) return { kind: 'outside', message: '' };
    const latest = latestPoint(row);
    if (!latest) return { kind: 'waiting', message: '' };
    if (!latest.ok) return { kind: 'failed', message: latest.message };
    return { kind: 'ok', message: '' };
}

export function formatPrice(value: number | undefined): string {
    if (value === undefined || !Number.isFinite(value) || value < 0) return '—';
    return `$${Number(value.toPrecision(4))}`;
}

export function formatRate(history: ScheduledProbeRow['history']): string {
    if (history.total === 0) return '—';
    if (history.success === history.total) return '100%';
    // Never round a partial success rate up to a misleading 100%.
    return `${(Math.floor(history.success_rate * 1000) / 10).toFixed(1)}%`;
}

export type GroupChip = { id: number; name: string; count: number };

export function groupsOf(groups: Group[], grantId: number): GroupChip[] {
    const chips: GroupChip[] = [];
    for (const group of groups) {
        const count = group.items.filter((item) => item.channel_grant_id === grantId).length;
        if (count > 0) chips.push({ id: group.id, name: group.name, count });
    }
    return chips;
}

export const HEALTH_CLASSES: Record<HealthLevel, { edge: string; badge: string; dot: string }> = {
    healthy: { edge: 'border-l-emerald-500', badge: 'border-emerald-500/20 bg-emerald-500/10 text-emerald-700 dark:text-emerald-400', dot: 'bg-emerald-500' },
    degraded: { edge: 'border-l-amber-500', badge: 'border-amber-500/20 bg-amber-500/10 text-amber-700 dark:text-amber-400', dot: 'bg-amber-500' },
    failed: { edge: 'border-l-red-500', badge: 'border-red-500/20 bg-red-500/10 text-red-700 dark:text-red-400', dot: 'bg-red-500' },
    none: { edge: 'border-l-muted-foreground/40', badge: 'border-border bg-muted text-muted-foreground', dot: 'bg-muted-foreground/50' },
};
