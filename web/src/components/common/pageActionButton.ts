import { buttonVariants } from '@/components/ui/button';

// PAGE_ACTION_BUTTON_CLASS 是各页面右上角动作按钮的统一外观: 40px 点击区, 无底, 悬浮变亮; 里面的图标一律 size-5(20px)。
// 顶栏按钮由各页面自己挂进 AppShell 的 actions, 尺寸只能靠这一份常量对齐。
// PageActions 的搜索框带宽度动画, 是另写的按钮, 高度与图标沿用同一组数值。
export const PAGE_ACTION_BUTTON_CLASS = buttonVariants({
    variant: 'ghost',
    size: 'icon-lg',
    className: 'rounded-xl transition-none hover:bg-transparent text-muted-foreground hover:text-foreground',
});
