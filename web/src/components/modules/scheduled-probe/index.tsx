import { useMemo } from 'react';
import { useTranslations } from 'use-intl';
import {
    MorphingDialog,
    MorphingDialogContainer,
    MorphingDialogContent,
    MorphingDialogTrigger,
} from '@/components/ui/morphing-dialog';
import { Plus } from 'lucide-react';
import { PAGE_ACTION_BUTTON_CLASS } from '@/components/common/pageActionButton';
import { useScheduledProbeList } from '@/api/scheduled-probe';
import { useGroupList } from '@/api/group';
import { useModelList } from '@/api/model';
import { CreateDialogContent } from './Create';
import { IQSettingsButton } from './IQSettings';
import { Item } from './Item';
import { useProbeClock } from './clock';

// ScheduledProbeActions 向稳定顶栏提供新建入口与糖果测试设置入口。
// 这里没有搜索与视图选项: 列表是"几条到几十条"的手工维护清单, 排序由后端的轮转顺序定稿,
// 加上排序与筛选反而会让人以为改的是轮转次序。
export function ScheduledProbeActions() {
    const t = useTranslations('scheduledProbe');
    return (
        <div className="flex items-center gap-2">
            <IQSettingsButton />
            <MorphingDialog>
                <MorphingDialogTrigger className={PAGE_ACTION_BUTTON_CLASS} aria-label={t('createTitle')}>
                    <Plus className="size-5 transition-colors duration-300" />
                </MorphingDialogTrigger>
                <MorphingDialogContainer>
                    <MorphingDialogContent
                        className="relative flex h-[calc(100dvh-2rem)] w-screen max-w-full flex-col overflow-hidden rounded-3xl bg-card px-4 py-3 text-card-foreground md:h-auto md:max-h-[calc(100vh-2rem)] md:max-w-3xl md:px-6 md:py-4"
                    >
                        <CreateDialogContent />
                    </MorphingDialogContent>
                </MorphingDialogContainer>
            </MorphingDialog>
        </div>
    );
}

// ScheduledProbe 渲染模型监控页面: 任务是版块, 每条被监控的渠道凭据是版块里的监控卡片。
// 任务数只是几条到几十条, 直接全量渲染比分页或虚拟化更直观, 卡片自身就能上下滚。
export function ScheduledProbe() {
    const t = useTranslations('scheduledProbe');
    const { data: probes } = useScheduledProbeList();
    const { data: groups } = useGroupList();
    const { data: models } = useModelList();
    const now = useProbeClock();
    const items = useMemo(() => probes ?? [], [probes]);
    const groupList = useMemo(() => groups ?? [], [groups]);
    const modelList = useMemo(() => models ?? [], [models]);

    if (items.length === 0) {
        return (
            <div className="flex h-full min-h-0 items-center justify-center px-6">
                <p className="text-center text-sm text-muted-foreground">{t('empty')}</p>
            </div>
        );
    }

    return (
        <div className="@container/monitorPage h-full min-h-0 overflow-y-auto overscroll-contain rounded-t-3xl pb-4">
            <div className="grid min-w-0 grid-cols-1 items-start gap-x-4 gap-y-5 @2xl/monitorPage:grid-cols-2 @[1200px]/monitorPage:grid-cols-3">
                {items.map((probe) => (
                    <Item key={probe.id} probe={probe} now={now} groups={groupList} models={modelList} />
                ))}
            </div>
        </div>
    );
}
