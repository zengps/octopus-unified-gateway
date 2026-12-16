import { type RefObject, useEffect, useEffectEvent } from 'react';

interface DismissLayer {
    ref: RefObject<HTMLElement | null>;
    dismiss: () => void;
    blocked: () => boolean;
    outside: boolean;
}

const layers = new Set<DismissLayer>();
const FLOATING_CONTENT = '[data-slot="select-content"]:not([data-state="closed"]), [data-slot="popover-content"]:not([data-state="closed"]), [role="listbox"]:not([data-state="closed"]), [role="menu"]:not([data-state="closed"])';

// A child panel can be mounted before its parent effect runs. DOM containment
// takes precedence over registration order; unrelated portals use open order.
function topLayer() {
    let top: DismissLayer | undefined;
    for (const layer of layers) {
        const panel = layer.ref.current;
        if (!panel?.isConnected) continue;
        const current = top?.ref.current;
        if (!current || !panel.contains(current)) top = layer;
    }
    return top;
}

function handlePointerDown(event: PointerEvent) {
    if (event.button !== 0 || event.defaultPrevented) return;
    const layer = topLayer();
    const panel = layer?.ref.current;
    if (!layer || !layer.outside || !panel || !(event.target instanceof Node)) return;
    if (panel.contains(event.target)) return;
    // A portal menu is part of the dialog. An outside click while it is open
    // dismisses that menu first, not the form behind it.
    if (document.querySelector(FLOATING_CONTENT) || layer.blocked()) return;
    // The same gesture must not click a parent control after removing a child.
    event.preventDefault();
    event.stopPropagation();
    const consumeClick = (click: MouseEvent) => {
        click.preventDefault();
        click.stopImmediatePropagation();
    };
    document.addEventListener('click', consumeClick, { capture: true, once: true });
    window.setTimeout(() => document.removeEventListener('click', consumeClick, true), 1000);
    layer.dismiss();
}

function handleKeyDown(event: KeyboardEvent) {
    if (event.key !== 'Escape' || event.defaultPrevented) return;
    const layer = topLayer();
    if (!layer || document.querySelector(FLOATING_CONTENT) || layer.blocked()) return;
    event.preventDefault();
    event.stopPropagation();
    layer.dismiss();
}

// Shared by morphing dialogs and small custom edit overlays. Only the topmost
// panel dismisses; pending form saves also protect any containing dialog.
export default function useDialogDismiss(
    ref: RefObject<HTMLElement | null>,
    onDismiss: () => void,
    { enabled = true, blocked = false, outside = true }: { enabled?: boolean; blocked?: boolean; outside?: boolean } = {},
) {
    const dismiss = useEffectEvent(onDismiss);
    const isBlocked = useEffectEvent(() => blocked || ref.current?.matches('[aria-busy="true"]') === true
        || !!ref.current?.querySelector('[aria-busy="true"]'));

    useEffect(() => {
        if (!enabled) return;
        const layer: DismissLayer = { ref, dismiss: () => dismiss(), blocked: () => isBlocked(), outside };
        if (layers.size === 0) {
            document.addEventListener('pointerdown', handlePointerDown, true);
            document.addEventListener('keydown', handleKeyDown, true);
        }
        layers.add(layer);
        return () => {
            layers.delete(layer);
            if (layers.size === 0) {
                document.removeEventListener('pointerdown', handlePointerDown, true);
                document.removeEventListener('keydown', handleKeyDown, true);
            }
        };
    }, [ref, enabled, outside]);
}
