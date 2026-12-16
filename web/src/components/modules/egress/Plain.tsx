import type { ReactNode } from 'react';
import { useTranslations } from 'use-intl';
import type { EgressPlainChannel, EgressStackCapture } from '@/api/egress';
import { Badge } from '@/components/ui/badge';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';
import { ExpandableRow } from './Visuals';

// One stack row inside the header: the measurement that every plain channel
// shares. A failed capture is stated once here instead of on every row.
function Capture({ title, capture }: { title: string; capture: EgressStackCapture }) {
    const t = useTranslations('persona');
    const detail = capture.err
        ? t('captureFailed', { error: capture.err })
        : [capture.ja3_string && `JA3: ${capture.ja3_string}`, capture.ja4 && `JA4: ${capture.ja4}`, capture.alpn?.length ? `ALPN: ${capture.alpn.join(', ')}` : ''].filter(Boolean).join('\n');
    return <div className="min-w-0 text-sm">
        <span className="text-muted-foreground">{title}: </span>
        {capture.err
            ? <span className="break-words text-destructive">{detail}</span>
            : capture.ja3
                ? <Tooltip><TooltipTrigger asChild><span tabIndex={0} className="break-all font-mono">{capture.ja3}</span></TooltipTrigger><TooltipContent side="top" sideOffset={6} className="max-w-[min(30rem,calc(100vw-2rem))] whitespace-pre-line break-all">{detail}</TooltipContent></Tooltip>
                : <span className="text-muted-foreground">{t('tlsUnmeasured')}</span>}
    </div>;
}

function Field({ label, children }: { label: string; children: ReactNode }) {
    return <div className="min-w-0 space-y-0.5">
        <dt className="text-xs text-muted-foreground">{label}</dt>
        <dd className="min-w-0">{children}</dd>
    </div>;
}

// 摘要行四列: 序号与渠道名、出口、TLS 栈、连接复用; 指纹与协议细节点开再看。
// xl 以上各行共用同一套列宽, 序号与出口上下对齐; 余下宽度平均分到列间距(与账号页签一致), 不再让出口列独吞成一大段空白。
// 按基线对齐, 名称与小字落在同一条底线上。序号定宽放在名称前: 名称长短不一, 序号跟在名称后面时各行错位。
const SUMMARY_GRID = 'xl:grid xl:items-baseline xl:justify-between xl:gap-x-4 xl:[grid-template-columns:minmax(12rem,17rem)_minmax(11rem,16rem)_minmax(9rem,14rem)_minmax(8rem,11rem)]';

function Channel({ channel }: { channel: EgressPlainChannel }) {
    const t = useTranslations('persona');
    const ja3Hint = [channel.ja3_string && `JA3: ${channel.ja3_string}`, channel.ja4 && `JA4: ${channel.ja4}`].filter(Boolean).join('\n');
    const exit = channel.exit === 'direct' ? t('directExit') : channel.exit || '—';
    return <ExpandableRow summary={<span className={`flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-sm ${SUMMARY_GRID}`}>
        <span className="flex min-w-0 items-baseline gap-2">
            <span aria-hidden="true" className={`size-2 shrink-0 self-center rounded-full ${channel.tls ? 'bg-emerald-500' : 'bg-amber-500'}`} />
            <span className="w-11 shrink-0 rounded border border-border py-0.5 text-center text-xs text-muted-foreground tabular-nums">#{channel.channel_id}</span>
            <span className="min-w-0 max-w-[14rem] truncate text-base font-medium xl:max-w-none" title={channel.name}>{channel.name}</span>
        </span>
        <span className="min-w-0 flex-1 truncate font-mono text-muted-foreground xl:flex-none" title={exit}>{exit}</span>
        <span className="flex min-w-0 items-baseline gap-1.5">
            <span className="min-w-0 truncate text-muted-foreground" title={channel.stack}>{channel.stack}</span>
            {!channel.tls && <Badge variant="outline" className="shrink-0 border-amber-500/25 bg-amber-500/10 px-1.5 py-0 text-xs text-amber-600 dark:text-amber-400">{t('plainHTTP')}</Badge>}
        </span>
        <span className="shrink-0 whitespace-nowrap text-muted-foreground tabular-nums xl:justify-self-end">{t('newVsReused', { new: channel.new, reused: channel.reused })}</span>
    </span>}>
        <dl className="grid gap-x-4 gap-y-3 sm:grid-cols-2 xl:grid-cols-5">
            <Field label={t('exitColumn')}><span className="block break-all font-mono text-sm">{exit}</span></Field>
            <Field label={t('stack')}><span className="block break-words text-sm">{channel.stack}</span></Field>
            <Field label="JA3">{channel.ja3
                ? <Tooltip><TooltipTrigger asChild><span tabIndex={0} className="block break-all font-mono text-xs">{channel.ja3}</span></TooltipTrigger><TooltipContent side="top" sideOffset={6} className="max-w-[min(30rem,calc(100vw-2rem))] whitespace-pre-line break-all">{ja3Hint}</TooltipContent></Tooltip>
                : <span className="text-sm text-muted-foreground">{t('tlsUnmeasured')}</span>}</Field>
            <Field label={t('offeredALPN')}>{channel.alpn?.length
                ? <p className="flex flex-wrap gap-1">{channel.alpn.map((protocol) => <Badge key={protocol} variant="outline" className="px-1.5 py-0 text-xs">{protocol}</Badge>)}</p>
                : <span className="text-sm text-muted-foreground">—</span>}</Field>
            <Field label={t('negotiated')}>{channel.protocols?.length
                ? <p className="flex flex-wrap gap-1">{channel.protocols.map((protocol) => <Badge key={protocol} variant="outline" className="border-sky-500/25 bg-sky-500/10 px-1.5 py-0 text-xs text-sky-700 dark:text-sky-300">{protocol}</Badge>)}</p>
                : <span className="text-sm text-muted-foreground">{t('noEventsYet')}</span>}</Field>
        </dl>
        <p className="mt-3 flex flex-wrap items-baseline gap-x-3 gap-y-1 text-sm text-muted-foreground tabular-nums">
            <span>{t('newVsReused', { new: channel.new, reused: channel.reused })}</span>
            <span>{t('resumed')} {channel.resumed}</span>
        </p>
    </ExpandableRow>;
}

// PlainChannels 列出非伪装渠道: 共用的 Go 默认 ClientHello 自捕只在顶部说一次, 每个渠道一行。
export function PlainChannels({ plain, stacks }: { plain: EgressPlainChannel[]; stacks: { go: EgressStackCapture; codex: EgressStackCapture } }) {
    const t = useTranslations('persona');
    return <section className="min-w-0 space-y-2">
        <div className="min-w-0 rounded-lg bg-muted/40 px-3 py-2">
            <Capture title={t('goStack')} capture={stacks.go} />
        </div>
        {plain.length === 0
            ? <p className="px-1 text-base text-muted-foreground">{t('plainEmpty')}</p>
            : <div className="space-y-1.5">{plain.map((channel) => <Channel key={channel.channel_id} channel={channel} />)}</div>}
    </section>;
}