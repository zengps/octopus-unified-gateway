import { useEffect, useRef, useState } from 'react';
import { Copy, Download, Eye, EyeOff, Loader2, Share2, X } from 'lucide-react';
import { snapdom } from '@zumer/snapdom';
import { toast } from 'sonner';
import { useTranslations } from 'use-intl';
import dayjs from 'dayjs';
import { PAGE_ACTION_BUTTON_CLASS } from '@/components/common/pageActionButton';
import Logo from '@/components/modules/logo';
import { Activity } from './activity';
import { Total } from './total';
import { StatsChart } from './chart';
import { ChannelRank, GroupRank } from './rank';
import { useHomeViewStore } from './store';

// HomeSections 汇总首页各统计区块, 屏内正文与分享图舞台共用。
// 版式对齐 AxonHub 仪表盘: 顶部一行指标卡, 其下 7 列栅格。@5xl 起左 4 列竖排趋势图与日历热力图,
// 右 3 列竖排渠道榜与分组榜, 至少各留 22rem 以完整展示四行; 左侧趋势图吸收增高, 热力图保持内容高度。
// 右栏 contain-size 配合最低高度隔离长榜单的内容尺寸; 两榜平分栏高, 更多条目在卡内滚动。
// 不足 @5xl 时两个栏位是 contents, 四张卡直接落进外层栅格: 宽卡各占一行、两榜并排(@3xl), 更窄则单列堆叠。
function HomeSections() {
    return (
        <div className="@container/home space-y-4">
            <Total />
            <div className="grid grid-cols-1 gap-4 @3xl/home:grid-cols-2 @5xl/home:grid-cols-7">
                <div className="contents @5xl/home:col-span-4 @5xl/home:flex @5xl/home:flex-col @5xl/home:gap-4">
                    <StatsChart className="@3xl/home:col-span-2 @5xl/home:flex-1" />
                    <Activity className="@3xl/home:col-span-2" />
                </div>
                <div className="contents @5xl/home:col-span-3 @5xl/home:flex @5xl/home:min-h-[45rem] @5xl/home:flex-col @5xl/home:gap-4 @5xl/home:contain-size">
                    <ChannelRank className="@5xl/home:min-h-0 @5xl/home:flex-1" />
                    <GroupRank className="@5xl/home:min-h-0 @5xl/home:flex-1" />
                </div>
            </div>
        </div>
    );
}

// Home 渲染首页统计正文。
export function Home() {
    return (
        <div className="h-full min-h-0 overflow-y-auto overscroll-contain rounded-t-3xl pb-24 md:pb-4">
            <HomeSections />
        </div>
    );
}

// HomeActions 向稳定顶栏提供渠道名模糊开关和分享入口, 并承载分享图舞台与预览。
export function HomeActions() {
    const t = useTranslations('toolbar');
    const tCommon = useTranslations('common');
    const isChannelNameHidden = useHomeViewStore((state) => state.isChannelNameHidden);
    const setChannelNameHidden = useHomeViewStore((state) => state.setChannelNameHidden);
    const [isStaged, setIsStaged] = useState(false); // 为真时屏外挂载正文副本供截图, 期间分享按钮转为加载态。
    const [preview, setPreview] = useState<{ url: string; blob: Blob } | null>(null); // url 用于展示, blob 用于复制和下载。
    const stageRef = useRef<HTMLDivElement>(null); // 屏外副本的根节点, 截图取材于此。

    // 预览关闭或组件卸载时释放临时对象 URL。
    useEffect(() => () => {
        if (preview) URL.revokeObjectURL(preview.url);
    }, [preview]);

    // 屏外副本在自身树内按固定宽度布局, 图表和栅格都不受当前窗口宽度影响; 等其动画结束后截图。
    useEffect(() => {
        if (!isStaged) return;

        let cancelled = false;
        const timer = window.setTimeout(async () => {
            if (cancelled || !stageRef.current) return;
            try {
                const blob = await snapdom.toBlob(stageRef.current, { type: 'png', scale: 2, embedFonts: true });
                if (!cancelled) setPreview({ url: URL.createObjectURL(blob), blob });
            } catch (error) {
                if (!cancelled) toast.error(error instanceof Error ? error.message : String(error));
            } finally {
                if (!cancelled) setIsStaged(false);
            }
            // snapdom 只序列化当前 DOM, 不推进动画, 故等副本自身动画跑完: 趋势图 1500ms, 数字 800ms, 余量 300ms。
        }, 1800);

        return () => {
            cancelled = true;
            window.clearTimeout(timer);
        };
    }, [isStaged]);

    const handleCopyImage = async () => {
        if (!preview) return;
        try {
            await navigator.clipboard.write([new ClipboardItem({ 'image/png': preview.blob })]);
            toast.success(tCommon('copy.success'));
        } catch {
            toast.error(tCommon('copy.failed'));
        }
    };

    const handleDownloadImage = () => {
        if (!preview) return;
        const link = document.createElement('a');
        link.href = preview.url;
        link.download = `octopus-${dayjs().format('YYYYMMDD')}.png`;
        link.click();
    };

    return (
        <div className="flex items-center gap-2">
            <button
                type="button"
                onClick={() => setChannelNameHidden(!isChannelNameHidden)}
                aria-pressed={isChannelNameHidden}
                aria-label={t('hideChannelName')}
                className={PAGE_ACTION_BUTTON_CLASS}
            >
                {isChannelNameHidden
                    ? <EyeOff className="size-5 transition-colors duration-300" />
                    : <Eye className="size-5 transition-colors duration-300" />}
            </button>

            <button
                type="button"
                onClick={() => setIsStaged(true)}
                disabled={isStaged}
                aria-label={t('share')}
                className={PAGE_ACTION_BUTTON_CLASS}
            >
                {isStaged
                    ? <Loader2 className="size-5 animate-spin" />
                    : <Share2 className="size-5 transition-colors duration-300" />}
            </button>

            {isStaged && (
                <div
                    ref={stageRef}
                    aria-hidden="true"
                    className="fixed top-0 rounded-3xl bg-background p-4 text-foreground"
                    // 宽度固定, 使截图不随窗口宽度变化。1002 是热力图恰好铺满且不横向溢出的宽度:
                    // 网格 54 列 × 14px + 53 × 4px 间隙 = 968px, 加滚动容器 p-4 的左右 16px, 再加卡片左右各 1px 边框。
                    // content-box 使该宽度落在正文上, 内边距向外扩展; 定位到屏外避免闪动。
                    style={{ left: '-10000px', boxSizing: 'content-box', width: '1002px' }}
                >
                    {/* 分享图抬头, 与应用顶栏一致的标识和名称。 */}
                    <div className="mb-4 flex items-center gap-x-2 px-2">
                        <Logo size={48} />
                        <span className="text-3xl font-bold">Octopus</span>
                    </div>
                    <HomeSections />
                </div>
            )}

            {preview && (
                <div className="fixed inset-0 z-60 flex flex-col items-center justify-center gap-3 bg-background/95 p-4 backdrop-blur-sm">
                    <img
                        src={preview.url}
                        alt=""
                        className="max-h-[75vh] min-h-0 w-auto max-w-full rounded-2xl border border-border object-contain"
                    />
                    <div className="flex shrink-0 items-center gap-2">
                        <button
                            type="button"
                            onClick={handleCopyImage}
                            className="flex size-10 items-center justify-center rounded-xl border border-border bg-card text-muted-foreground transition-colors hover:text-foreground active:scale-95"
                        >
                            <Copy className="size-4" />
                        </button>
                        <button
                            type="button"
                            onClick={handleDownloadImage}
                            className="flex size-10 items-center justify-center rounded-xl border border-border bg-card text-muted-foreground transition-colors hover:text-foreground active:scale-95"
                        >
                            <Download className="size-4" />
                        </button>
                        <button
                            type="button"
                            onClick={() => setPreview(null)}
                            className="flex size-10 items-center justify-center rounded-xl border border-border bg-card text-muted-foreground transition-colors hover:text-foreground active:scale-95"
                        >
                            <X className="size-4" />
                        </button>
                    </div>
                </div>
            )}
        </div>
    );
}
