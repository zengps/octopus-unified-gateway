import type { LucideIcon } from 'lucide-react';
import { cn } from '@/lib/utils';

// CardHeading 是首页各卡片共用的横排标题行: 带底色的图标块在左, 加粗标题在右, 样式取自 AxonHub 仪表盘。
// 指标卡用 sm 标题, 让下方的大号数值做视觉主体; 图表与榜单卡用 base 标题。
export function CardHeading({ icon: Icon, title, size = 'base' }: { icon: LucideIcon; title: string; size?: 'sm' | 'base' }) {
    return (
        <div className="flex min-w-0 items-center gap-2">
            <div className="flex size-7 shrink-0 items-center justify-center rounded-lg bg-primary/10 text-primary dark:bg-primary/20">
                <Icon className="size-4" />
            </div>
            <h3 className={cn('truncate font-semibold', size === 'sm' ? 'text-sm' : 'text-base')}>{title}</h3>
        </div>
    );
}
