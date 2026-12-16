import { useTranslations } from 'use-intl';
import type { EgressProfile } from '@/api/egress';
import { PersonaTag } from '@/components/common/PersonaTags';
import { TAG_CLASS } from '@/lib/persona-tags';
import { FingerprintFields } from './Visuals';

// 目录只读: 每个抓包模板一张卡, 宽屏两列。头行左边是模板名与「默认」, 右边是客户端与 ALPN, 两枚标签同高;
// 下面 UA / JA3 / JA4 共用一列标签宽度, 完整 JA3 串与抓包来源放在最后。JA3 只出现一次。
export function Profiles({ profiles }: { profiles: EgressProfile[] }) {
    const t = useTranslations('persona');
    if (profiles.length === 0) return <p className="text-base text-muted-foreground">{t('profileEmpty')}</p>;
    return <div className="grid gap-3 lg:grid-cols-2">
        {profiles.map((profile) => <article key={profile.id} className="flex min-w-0 flex-col gap-3 rounded-2xl border border-border bg-card p-4 text-card-foreground">
            <header className="flex min-w-0 flex-wrap items-center gap-2">
                <h3 className="min-w-0 break-all font-mono text-base font-semibold">{profile.id}</h3>
                {profile.default && <span className={`${TAG_CLASS.xs} border-emerald-500/25 bg-emerald-500/10 text-emerald-600 dark:text-emerald-400`}>{t('familyDefault')}</span>}
                <span className="ml-auto flex shrink-0 items-center gap-1.5">
                    <PersonaTag size="xs" persona={profile.family} />
                    {(profile.alpn ?? []).map((protocol) => <span key={protocol} title={t('offeredALPN')} className={`${TAG_CLASS.xs} border-border bg-muted/50 font-mono text-muted-foreground`}>{protocol}</span>)}
                </span>
            </header>
            <FingerprintFields userAgent={profile.user_agent} ja3={profile.ja3} ja4={profile.ja4} ja3String={profile.ja3_string} unmeasured={t('tlsUnmeasured')} />
            {profile.source && <p className="mt-auto line-clamp-2 break-all border-t border-border/60 pt-2 text-xs text-muted-foreground" title={profile.source}>{profile.source}</p>}
        </article>)}
    </div>;
}
