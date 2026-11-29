import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";

/**
 * App-wide styled tooltips for plain `title` attributes, so every component keeps writing `title="..."` and gets the
 * same look as the chart tooltips instead of the browser's native box. Mounted once (in Layout).
 *
 * On hover or keyboard focus the element's `title` moves to `data-tip` (which stops the native tooltip) and is shown
 * here after a short delay. Line breaks ("\n") in a title are kept. While shown, the element points at the tooltip
 * with aria-describedby, so screen readers still get the text the title used to give them.
 */
const SHOW_DELAY_MS = 300;
const GAP = 8;
const MARGIN = 8;
const TIP_ID = "app-tooltip";

function tipTarget(node: EventTarget | null): HTMLElement | SVGElement | null {
  const el = node instanceof Element ? node.closest<HTMLElement | SVGElement>("[title], [data-tip]") : null;
  if (!el) return null;
  const t = el.getAttribute("title");
  if (t != null) {
    // A title set or changed by React since the last hover wins over the stored copy.
    el.removeAttribute("title");
    if (t.trim()) el.setAttribute("data-tip", t);
    else el.removeAttribute("data-tip");
  }
  return el.hasAttribute("data-tip") ? el : null;
}

export function TooltipLayer() {
  const [tip, setTip] = useState<{ text: string; el: Element } | null>(null);
  const [pos, setPos] = useState<{ left: number; top: number; above: boolean } | null>(null);
  const box = useRef<HTMLDivElement>(null);

  useEffect(() => {
    let timer = 0;
    let current: Element | null = null;
    let shownAt = 0;  // when the last tooltip was visible: moving straight on to the next element skips the delay
    const hide = () => {
      if (current?.hasAttribute("aria-describedby")) shownAt = Date.now();
      window.clearTimeout(timer);
      current?.removeAttribute("aria-describedby");
      current = null;
      setTip(null);
      setPos(null);
    };
    const show = (e: Event, delay: number) => {
      const el = tipTarget(e.target);
      if (el === current) return;
      hide();
      if (!el) return;
      current = el;
      const wait = Date.now() - shownAt < 400 ? 0 : delay;
      timer = window.setTimeout(() => {
        if (current !== el || !el.isConnected) return;
        el.setAttribute("aria-describedby", TIP_ID);
        setTip({ text: el.getAttribute("data-tip") ?? "", el });
      }, wait);
    };
    const onOver = (e: PointerEvent) => { if (e.pointerType !== "touch") show(e, SHOW_DELAY_MS); };
    const onOut = (e: PointerEvent) => {
      if (current && !(e.relatedTarget instanceof Node && current.contains(e.relatedTarget))) hide();
    };
    const onFocus = (e: FocusEvent) => { if ((e.target as Element).matches?.(":focus-visible")) show(e, 0); };
    const onKey = (e: KeyboardEvent) => { if (e.key === "Escape") hide(); };
    document.addEventListener("pointerover", onOver, true);
    document.addEventListener("pointerout", onOut, true);
    document.addEventListener("focusin", onFocus, true);
    document.addEventListener("focusout", hide, true);
    document.addEventListener("pointerdown", hide, true);
    document.addEventListener("keydown", onKey, true);
    window.addEventListener("scroll", hide, true);
    window.addEventListener("resize", hide);
    return () => {
      hide();
      document.removeEventListener("pointerover", onOver, true);
      document.removeEventListener("pointerout", onOut, true);
      document.removeEventListener("focusin", onFocus, true);
      document.removeEventListener("focusout", hide, true);
      document.removeEventListener("pointerdown", hide, true);
      document.removeEventListener("keydown", onKey, true);
      window.removeEventListener("scroll", hide, true);
      window.removeEventListener("resize", hide);
    };
  }, []);

  // Below the element, centred; above it when there is no room below; kept inside the viewport.
  useLayoutEffect(() => {
    if (!tip || !box.current) return;
    const r = tip.el.getBoundingClientRect();
    const b = box.current.getBoundingClientRect();
    const vw = window.innerWidth, vh = window.innerHeight;
    const above = r.bottom + GAP + b.height > vh - MARGIN && r.top - GAP - b.height >= MARGIN;
    const left = Math.min(Math.max(r.left + r.width / 2 - b.width / 2, MARGIN), vw - b.width - MARGIN);
    setPos({ left, top: above ? r.top - GAP - b.height : r.bottom + GAP, above });
  }, [tip]);

  if (!tip) return null;
  return createPortal(
    <div ref={box} id={TIP_ID} role="tooltip"
      style={pos ? { left: pos.left, top: pos.top } : { left: 0, top: 0, visibility: "hidden" }}
      className="pointer-events-none fixed z-[100] max-w-xs whitespace-pre-line rounded-lg border border-zinc-200 bg-white px-2.5 py-1.5 text-xs leading-5 text-zinc-700 shadow-lg">
      {tip.text}
    </div>,
    document.body,
  );
}
