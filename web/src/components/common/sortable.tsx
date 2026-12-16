import { GripVertical } from 'lucide-react';
import type { CSSProperties, MouseEvent as ReactMouseEvent, PointerEvent as ReactPointerEvent, ReactNode } from 'react';
import {
    closestCenter,
    DndContext,
    KeyboardSensor,
    PointerSensor,
    useSensors,
    type CollisionDetection,
    type DragCancelEvent,
    type DragEndEvent,
    type DragStartEvent,
    type DraggableAttributes,
    type DraggableSyntheticListeners,
    type Modifier,
    type PointerSensorOptions,
    type UniqueIdentifier,
} from '@dnd-kit/core';
import { sortableKeyboardCoordinates, useSortable } from '@dnd-kit/sortable';
import { CSS } from '@dnd-kit/utilities';
import { cn } from '@/lib/utils';

// 全站的拖动排序都走这里, 各页面只负责"放下之后把新顺序交给谁":
// 传感器、让位时长与拖柄样式只写一份, 手感不会一页一个样。

// 让位 150ms: dnd-kit 默认 250ms, 拖起来看着像在等它。曲线前段快、尾段收敛, 兄弟行顺势让开。
const SORTABLE_TRANSITION = { duration: 150, easing: 'cubic-bezier(0.25, 1, 0.5, 1)' };

// 纵向列表只让行上下走: 指针左右晃不会把行甩出列。
// 等价于 @dnd-kit/modifiers 里的 restrictToVerticalAxis, 为了一个函数不再多装一个包。
export const restrictToVerticalAxis: Modifier = ({ transform }) => ({ ...transform, x: 0 });

// 拖起来的行: 抬起来(阴影加一道细描边)而不是变淡, 其余行照常滑开。
// z-index 由 useSortableRow 内联在 style 上, 这里只管视觉。
export const LIFTED_CLASS = 'shadow-lg ring-1 ring-border';

// 各列表共用的输入方式:
// 鼠标按在卡/行的空白处、挪出 5px 就拖动; 按在字上是划选, 按在按钮、开关、输入框上是点它们, 都不起拖。
// 拖柄照旧能拖; 触摸只认拖柄, 在别处按下是滚动页面。键盘仍从拖柄起手: 空格拿起、方向键挪、空格放下,
// 位置按行在屏幕上的方位算, 网格里左右上下都对。
// 试过的两种都不行: 整卡按住 180ms 起拖, 在字上按住稍一停顿就被当成拖动, 刚开始的划选被清掉;
// 只认拖柄, 字能选了, 卡却只能瞄着那颗小抓手拖。按下那一点是字还是空白, 由 pressKind 分流。
// 两个选项对象写在模块级: 传感器按字段身份记忆, 每次渲染新建对象会让它重挂监听。
const POINTER_ACTIVATION = { activationConstraint: { distance: 5 } };

// 卡/行里真正的控件: 按在它们身上是点它们。role="button" 另有一种是行面本身, 见 pressKind。
const CONTROL = 'button, a[href], input, textarea, select, label, [contenteditable="true"], [role="button"], [role="link"], [role="switch"], [role="checkbox"], [role="radio"], [role="combobox"], [role="slider"], [role="tab"], [role="menuitem"], [role="option"]';

type PressKind = 'drag' | 'text' | 'control';

// selectable 取元素实际生效的 user-select: 往上找第一个不是 auto 的取值。select-none 的字按空白算, 按住照样拖。
function selectable(element: Element) {
    for (let node: Element | null = element; node; node = node.parentElement) {
        const value = getComputedStyle(node).userSelect;
        if (value && value !== 'auto') return value !== 'none';
    }
    return true;
}

// pointOnText 判断指针是否正落在 element 自己的某段文字的字形框里; 行距、行尾空白与内边距都算空白。
function pointOnText(element: Element, x: number, y: number) {
    const range = document.createRange();
    for (let child = element.firstChild; child; child = child.nextSibling) {
        if (child.nodeType !== Node.TEXT_NODE || !child.textContent?.trim()) continue;
        range.selectNodeContents(child);
        const rects = range.getClientRects();
        for (let index = 0; index < rects.length; index++) {
            const rect = rects[index];
            if (x >= rect.left && x <= rect.right && y >= rect.top && y <= rect.bottom) return true;
        }
    }
    return false;
}

// pressKind 给卡/行根节点 surface 上的一次按下分类。
// 包着本行拖柄的 role="button" 是行面(渠道行的统计弹窗触发器、分组成员行的"点选当前成员"), 越过它接着往外找。
// 下拉、提示、弹窗由 portal 渲染在别处, 事件却按 React 树冒泡到这一行: 不在行的 DOM 里的一律交还。
function pressKind(surface: HTMLElement, target: EventTarget | null, x: number, y: number): PressKind {
    if (!(target instanceof Element) || !surface.contains(target)) return 'control';
    for (let node = target.closest(CONTROL); node && surface.contains(node); node = node.parentElement?.closest(CONTROL) ?? null) {
        if (node.getAttribute('role') !== 'button' || !node.querySelector('[data-sortable-handle]')) return 'control';
    }
    return pointOnText(target, x, y) && selectable(target) ? 'text' : 'drag';
}

// RowPointerSensor 是 PointerSensor 加一道分流: 拖柄上按下照旧起拖; 卡/行上只有鼠标按在空白处才起拖。
// 嵌套列表(分组卡里的成员行)里内层的监听先跑, 它接下的按下外层不再接(dnd-kit 在原生事件上记了 capturedBy)。
class RowPointerSensor extends PointerSensor {
    static activators = [{
        eventName: 'onPointerDown' as const,
        handler: (event: ReactPointerEvent, { onActivation }: PointerSensorOptions) => {
            const { nativeEvent } = event;
            if (!nativeEvent.isPrimary || nativeEvent.button !== 0) return false;
            const surface = event.currentTarget;
            if (!(surface instanceof HTMLElement)) return false;
            if (!surface.hasAttribute('data-sortable-handle')
                && (nativeEvent.pointerType === 'touch' || pressKind(surface, nativeEvent.target, nativeEvent.clientX, nativeEvent.clientY) !== 'drag')) return false;
            onActivation?.({ event: nativeEvent });
            return true;
        },
    }];
}

const POINTER_SENSOR = { sensor: RowPointerSensor, options: POINTER_ACTIVATION };
const KEYBOARD_SENSOR = { sensor: KeyboardSensor, options: { coordinateGetter: sortableKeyboardCoordinates } };

// 卡/行里可点可开的控件: 拖完松手那一下的点击若落在它们身上, 不该被当成选字而吞掉。
const INTERACTIVE = 'button, a[href], input, textarea, select, label, [role="switch"], [role="checkbox"], [role="combobox"], [role="slider"], [contenteditable="true"]';
// 刚拖完松手那一下的点击要吞掉, 否则拖完会顺手打开编辑弹窗或触发行内动作。
const dragClock = { endedAt: 0 };

// 根节点只接指针按下, 交给 RowPointerSensor 分流; 指针形状一律是系统原生的,
// 不按指针下的字或空白改光标: 一卡密密麻麻的字上, 逐像素换形状会闪, 大手掌也会盖住内容。
export type SortablePressProps = {
    'data-sortable-row': true;
    onClickCapture: (event: ReactMouseEvent<HTMLElement>) => void;
    onPointerDown?: (event: ReactPointerEvent<HTMLElement>) => void;
};

export function useSortableSensors() {
    return useSensors(POINTER_SENSOR, KEYBOARD_SENSOR);
}

// SortableDndContext 把传感器、碰撞判定与回调收成一处。
// 每个列表各开一个: 分组卡里的成员行这类嵌套场景, 按在成员行上拖的是成员行(内层先接下按下), 按在卡的其他空白处才拖整张卡。
export function SortableDndContext({ children, onDragStart, onDragEnd, onDragCancel, modifiers, collisionDetection = closestCenter }: {
    children: ReactNode;
    onDragStart?: (event: DragStartEvent) => void;
    onDragEnd?: (event: DragEndEvent) => void;
    onDragCancel?: (event: DragCancelEvent) => void;
    modifiers?: Modifier[];
    collisionDetection?: CollisionDetection;
}) {
    const sensors = useSortableSensors();
    return (
        <DndContext
            sensors={sensors}
            collisionDetection={collisionDetection}
            modifiers={modifiers}
            onDragStart={(event) => { window.getSelection()?.removeAllRanges(); onDragStart?.(event); }}
            onDragEnd={(event) => { dragClock.endedAt = Date.now(); onDragEnd?.(event); }}
            onDragCancel={(event) => { dragClock.endedAt = Date.now(); onDragCancel?.(event); }}
        >
            {children}
        </DndContext>
    );
}

export interface SortableRow {
    setNodeRef: (node: HTMLElement | null) => void;
    // pressProps 铺在整张卡/整行的根节点上: 空白处按下起拖, 拖完松手与划选文字后的那一下点击不往里传。
    pressProps: SortablePressProps;
    setActivatorNodeRef: (element: HTMLElement | null) => void;
    listeners: DraggableSyntheticListeners | undefined;
    attributes: DraggableAttributes;
    style: CSSProperties;
    isDragging: boolean;
    isSorting: boolean;
    disabled: boolean;
    onKeyboardMove?: (direction: -1 | 1) => void;
}

// useSortableRow 给行算出可拖动的 ref/props/style。
// 落点由 onDragEnd 同步提交: 没有拖影动画, 松手就是新顺序。
// scale 只在卡片这类有边界的块上用一点点(1.01), 整行表格那种通栏行保持原尺寸, 不抖动。
export function useSortableRow({ id, disabled = false, scale = 1, onKeyboardMove }: {
    id: UniqueIdentifier;
    disabled?: boolean;
    scale?: number;
    onKeyboardMove?: (direction: -1 | 1) => void;
}): SortableRow {
    const { attributes, listeners, setNodeRef, setActivatorNodeRef, transform, transition, isDragging, isSorting } = useSortable({
        id,
        disabled,
        transition: SORTABLE_TRANSITION,
    });
    const pressProps: SortablePressProps = {
        'data-sortable-row': true,
        // 根节点也接指针按下, 是不是按在空白处由 RowPointerSensor 判断; 键盘起手仍只在拖柄。
        onPointerDown: listeners?.onPointerDown as SortablePressProps['onPointerDown'],
        onClickCapture: (event) => {
            const selection = window.getSelection();
            const onControl = event.target instanceof Element && event.target.closest(INTERACTIVE) !== null;
            const selecting = !onControl && selection !== null && !selection.isCollapsed && selection.anchorNode !== null && event.currentTarget.contains(selection.anchorNode);
            if (Date.now() - dragClock.endedAt < 300 || selecting) {
                event.preventDefault();
                event.stopPropagation();
            }
        },
    };
    return {
        setNodeRef,
        pressProps,
        setActivatorNodeRef,
        listeners,
        attributes,
        style: {
            transform: transform ? `${CSS.Transform.toString(transform)}${isDragging && scale !== 1 ? ` scale(${scale})` : ''}` : undefined,
            transition,
            zIndex: isDragging ? 30 : undefined,
            position: isDragging ? 'relative' : undefined,
        },
        isDragging,
        isSorting,
        disabled,
        onKeyboardMove,
    };
}

// SortableHandle 是一颗抓手: 平时 40% 不抢镜, 行一悬停或键盘聚焦就亮起来。
// 鼠标在卡/行的空白处也能拖; 触摸与键盘只从这里拿起。
export function SortableHandle({ label, row, className, iconClassName }: {
    label: string;
    row: SortableRow;
    className?: string;
    iconClassName?: string;
}) {
    const { listeners } = row;
    return (
        <button
            ref={row.setActivatorNodeRef}
            type="button"
            data-sortable-handle=""
            {...row.attributes}
            {...listeners}
            aria-label={label}
            title={label}
            disabled={row.disabled}
            // 拖柄夹在渠道行、成员行这类自身可点可开的容器里: 松手那一下的点击与键盘的拿起/放下都不再往上冒泡。
            onClick={(event) => event.stopPropagation()}
            onKeyDown={(event) => {
                // 监控拖柄保留原先的方向键即移位; 空格拿起之后则交给键盘传感器, 不重复提交。
                if (!row.isSorting && !row.disabled && row.onKeyboardMove) {
                    const direction = event.key === 'ArrowLeft' || event.key === 'ArrowUp' ? -1
                        : event.key === 'ArrowRight' || event.key === 'ArrowDown' ? 1 : null;
                    if (direction !== null) {
                        event.preventDefault();
                        event.stopPropagation();
                        row.onKeyboardMove(direction);
                        return;
                    }
                }
                listeners?.onKeyDown?.(event);
                event.stopPropagation();
            }}
            // touch-none: 触摸拖动时不要同时滚动页面; 指针形状也是系统原生的, 不摆抓手。
            className={cn(
                'inline-flex shrink-0 touch-none items-center justify-center rounded p-0.5',
                'text-muted-foreground opacity-40 transition-[opacity,background-color,color] duration-150',
                'hover:bg-muted hover:text-foreground hover:opacity-100',
                'focus-visible:bg-muted focus-visible:text-foreground focus-visible:opacity-100 focus-visible:outline-none',
                'group-hover/row:opacity-100',
                className,
            )}
        >
            <GripVertical aria-hidden="true" className={cn('size-3.5', iconClassName)} />
        </button>
    );
}