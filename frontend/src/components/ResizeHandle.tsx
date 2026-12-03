import { useCallback, useEffect, useRef, useState } from "react";
import { cx } from "./ui";

/**
 * Width of a side panel docked on the right, resizable by the user and remembered in this browser (localStorage, not
 * the server profile: the right width depends on the screen). The stored value is the user's choice; the width used is
 * that choice clamped to [min, window width - minRest], so a smaller window shrinks the panel without forgetting it.
 */
export function usePanelWidth(storageKey: string, { initial, min, minRest }: { initial: number; min: number; minRest: number }) {
  const [preferred, setPreferred] = useState(() => {
    const v = Number(localStorage.getItem(storageKey));
    return Number.isFinite(v) && v > 0 ? v : initial;
  });
  const [viewport, setViewport] = useState(() => window.innerWidth);
  useEffect(() => {
    const onResize = () => setViewport(window.innerWidth);
    window.addEventListener("resize", onResize);
    return () => window.removeEventListener("resize", onResize);
  }, []);

  const max = Math.max(min, viewport - minRest);
  const clamp = useCallback((w: number) => Math.round(Math.min(max, Math.max(min, w))), [min, max]);
  const width = clamp(preferred);

  /** Set the width; `save` stores it (end of a drag, a key press, a reset). */
  const setWidth = useCallback((w: number, save: boolean) => {
    const v = clamp(w);
    setPreferred(v);
    if (save) {
      if (v === initial) localStorage.removeItem(storageKey);
      else localStorage.setItem(storageKey, String(v));
    }
  }, [clamp, initial, storageKey]);

  return { width, min, max, initial, setWidth };
}

const KEY_STEP = 32;

/**
 * Vertical drag handle on the left edge of a right-docked panel: drag to resize, double-click to reset, or focus it and
 * use ← / → (Home / End for the limits). Place it inside the panel, which must be `relative`.
 */
export function ResizeHandle({ panel, label }: { panel: ReturnType<typeof usePanelWidth>; label: string }) {
  const { width, min, max, initial, setWidth } = panel;
  const drag = useRef<{ x: number; w: number; last: number } | null>(null);
  const [dragging, setDragging] = useState(false);

  // While dragging: col-resize cursor everywhere and no text selection on the page underneath.
  useEffect(() => {
    if (!dragging) return;
    const { cursor, userSelect } = document.body.style;
    document.body.style.cursor = "col-resize";
    document.body.style.userSelect = "none";
    return () => { document.body.style.cursor = cursor; document.body.style.userSelect = userSelect; };
  }, [dragging]);

  const onPointerDown = (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.button !== 0) return;
    e.preventDefault();
    e.currentTarget.setPointerCapture(e.pointerId);
    drag.current = { x: e.clientX, w: width, last: width };
    setDragging(true);
  };
  const onPointerMove = (e: React.PointerEvent<HTMLDivElement>) => {
    const d = drag.current;
    if (!d) return;
    d.last = d.w + (d.x - e.clientX); // the panel is on the right: moving left widens it
    setWidth(d.last, false);
  };
  const end = (e: React.PointerEvent<HTMLDivElement>) => {
    const d = drag.current;
    if (!d) return;
    drag.current = null;
    setDragging(false);
    if (e.currentTarget.hasPointerCapture(e.pointerId)) e.currentTarget.releasePointerCapture(e.pointerId);
    setWidth(d.last, true);
  };
  const onKeyDown = (e: React.KeyboardEvent<HTMLDivElement>) => {
    const next = { ArrowLeft: width + KEY_STEP, ArrowRight: width - KEY_STEP, Home: max, End: min }[e.key];
    if (next === undefined) return;
    e.preventDefault();
    setWidth(next, true);
  };

  return (
    <div
      role="separator" aria-orientation="vertical" aria-label={label} tabIndex={0}
      aria-valuenow={width} aria-valuemin={min} aria-valuemax={max}
      title="Drag to resize · double-click to reset"
      onPointerDown={onPointerDown} onPointerMove={onPointerMove} onPointerUp={end} onPointerCancel={end}
      onDoubleClick={() => setWidth(initial, true)} onKeyDown={onKeyDown}
      className="group absolute inset-y-0 -left-1.5 z-10 hidden w-3 cursor-col-resize touch-none outline-none sm:block">
      <div className={cx("mx-auto h-full w-0.5 transition-colors",
        dragging ? "bg-zinc-400" : "bg-transparent group-hover:bg-zinc-300 group-focus-visible:bg-zinc-400")} />
    </div>
  );
}
