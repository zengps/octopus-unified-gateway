import { useId, useState, type ReactNode } from 'react';
import { ChevronRight, Info } from 'lucide-react';
import { useTranslations } from 'use-intl';
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip';

// Explanations stay behind one small icon so the page body holds only data.
export function InfoTip({ title, help }: { title: string; help: string[] }) {
    const t = useTranslations('persona');
    return <Tooltip>
        <TooltipTrigger asChild>
            <button type="button" aria-label={`${title} · ${t('help')}`} className="inline-flex size-6 shrink-0 items-center justify-center rounded-full text-muted-foreground transition-colors hover:bg-muted hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-none">
                <Info className="size-3.5" aria-hidden="true" />
            </button>
        </TooltipTrigger>
        <TooltipContent side="top" sideOffset={8} className="max-w-[min(28rem,calc(100vw-2rem))] space-y-2">
            {help.map((text, index) => <p key={index}>{text}</p>)}
        </TooltipContent>
    </Tooltip>;
}

// 只有箭头按钮负责展开: 摘要是普通文本, 拖选复制不会触发折叠, 测出口也不受影响。
export function ExpandableRow({ summary, children, action }: { summary: ReactNode; children: ReactNode; action?: ReactNode }) {
    const [open, setOpen] = useState(false);
    const id = useId();
    return <article className="min-w-0 select-text rounded-xl border border-border bg-card text-card-foreground">
        <div className="flex min-w-0 items-center gap-2 px-3 py-2">
            <button type="button" aria-expanded={open} aria-controls={id} aria-labelledby={`${id}-summary`} onClick={() => setOpen((value) => !value)} className="flex size-6 shrink-0 items-center justify-center rounded-md text-muted-foreground transition-colors hover:bg-muted hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring">
                <ChevronRight aria-hidden="true" className={`size-3.5 shrink-0 transition-transform ${open ? 'rotate-90' : ''}`} />
            </button>
            <div id={`${id}-summary`} className="min-w-0 flex-1 select-text">{summary}</div>
            {/* 动作按钮与摘要最后一列(连接数等)拉开距离, 不贴在一起。 */}
            {action && <div className="ml-4 shrink-0">{action}</div>}
        </div>
        <div id={id} hidden={!open} className="min-w-0 border-t border-border/60 px-3 py-3">
            {open && children}
        </div>
    </article>;
}

// FingerprintFields 是一份指纹的字段区: UA / JA3 / JA4 共用一列标签宽度, 值左缘对齐; 完整 JA3 串小一号放在最后。
// 账号详情的 TLS 卡与指纹模板卡共用它, 两处排法一致。
export function FingerprintFields({ userAgent, ja3, ja4, ja3String, unmeasured }: { userAgent?: string; ja3?: string; ja4?: string; ja3String?: string; unmeasured: string }) {
    return <div className="min-w-0 space-y-1.5">
        <dl className="grid min-w-0 grid-cols-[2.5rem_minmax(0,1fr)] gap-x-2 gap-y-1 text-sm">
            {userAgent && <><dt className="text-muted-foreground">UA</dt><dd className="min-w-0 break-all font-mono">{userAgent}</dd></>}
            <dt className="text-muted-foreground">JA3</dt><dd className="min-w-0 break-all font-mono">{ja3 || unmeasured}</dd>
            {ja4 && <><dt className="text-muted-foreground">JA4</dt><dd className="min-w-0 break-all font-mono">{ja4}</dd></>}
        </dl>
        {ja3String && <p className="break-all font-mono text-xs leading-4 text-muted-foreground">{ja3String}</p>}
    </div>;
}