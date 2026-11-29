import { useEffect, useId, useRef, useState, type KeyboardEvent } from "react";
import { useLocation } from "react-router";

/** Elements marked with this attribute (`data-navitem` in JSX) are the menu's items for arrow-key navigation. */
const MENU_ITEM = "data-navitem";

/**
 * Header dropdown behaviour shared by the Network menu and the profile menu: opens on click (not hover), closes on
 * navigation, outside click and Escape (focus back on the button), ArrowDown on the button opens it on the first item,
 * and ArrowUp/ArrowDown/Home/End move between items. Keys typed into a form control in the panel are left alone.
 */
export function useDropdown() {
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const button = useRef<HTMLButtonElement>(null);
  const panelId = useId();
  const { pathname } = useLocation();

  useEffect(() => setOpen(false), [pathname]);

  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => { if (!root.current?.contains(e.target as Node)) setOpen(false); };
    const onKey = (e: globalThis.KeyboardEvent) => { if (e.key === "Escape") { setOpen(false); button.current?.focus(); } };
    document.addEventListener("mousedown", onDown);
    document.addEventListener("keydown", onKey);
    return () => { document.removeEventListener("mousedown", onDown); document.removeEventListener("keydown", onKey); };
  }, [open]);

  const items = () => Array.from(root.current?.querySelectorAll<HTMLElement>(`[${MENU_ITEM}]`) ?? []);
  const focusAt = (i: number) => { const l = items(); l[(i + l.length) % l.length]?.focus(); };

  const onButtonKey = (e: KeyboardEvent) => {
    if (e.key === "ArrowDown") { e.preventDefault(); setOpen(true); requestAnimationFrame(() => focusAt(0)); }
  };
  const onPanelKey = (e: KeyboardEvent) => {
    if ((e.target as HTMLElement).closest("select, input, textarea")) return;
    const l = items(), i = l.indexOf(document.activeElement as HTMLElement);
    if (e.key === "ArrowDown") { e.preventDefault(); focusAt(i + 1); }
    else if (e.key === "ArrowUp") { e.preventDefault(); focusAt(i - 1); }
    else if (e.key === "Home") { e.preventDefault(); focusAt(0); }
    else if (e.key === "End") { e.preventDefault(); focusAt(-1); }
  };

  return {
    open, setOpen, root, panelId,
    buttonProps: {
      ref: button, type: "button" as const, "aria-haspopup": "true" as const, "aria-expanded": open, "aria-controls": panelId,
      onClick: () => setOpen((o) => !o), onKeyDown: onButtonKey,
    },
    panelProps: { id: panelId, onKeyDown: onPanelKey },
  };
}
