import { useState } from "react";
import { Link } from "react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { listsApi, type ListType } from "../../api/lists";
import { useDropdown } from "../useDropdown";
import { cx, ErrorBox, inputCls, Spinner } from "../ui";

/**
 * "Add to list" menu for one object (checkbox per fixed list: in it or not) or for several at once
 * (click a list to add them all). The last row creates a new fixed list with the object(s) in it.
 */
export function AddToList({ type, keys, label, className, compact }: {
  type: ListType; keys: string[]; label?: string; className?: string;
  /** Small icon-only button for table rows (label becomes its tooltip). */
  compact?: boolean;
}) {
  const dd = useDropdown();
  const qc = useQueryClient();
  const single = keys.length === 1 ? keys[0] : null;
  const [name, setName] = useState("");
  const [msg, setMsg] = useState<string | null>(null);

  const lists = useQuery({
    queryKey: ["lists", "containing", type, single ?? `${keys.length} items`],
    queryFn: () => single ? listsApi.containing(type, single) : listsApi.all(type).then((ls) =>
      ls.filter((l) => l.kind === "fixed").map((l) => ({ id: l.id, name: l.name, count: l.count ?? 0, has: false }))),
    enabled: dd.open,
    retry: false,
  });
  const refresh = () => qc.invalidateQueries({ queryKey: ["lists"] });

  const toggle = useMutation({
    mutationFn: async ({ id, has }: { id: number; has: boolean }) => has ? listsApi.removeItems(id, keys) : listsApi.addItems(id, keys),
    onSuccess: (r, v) => {
      if (!single) setMsg(`Added ${r.changed} to “${lists.data?.find((l) => l.id === v.id)?.name}”${r.changed < keys.length ? ` (${keys.length - r.changed} already in it)` : ""}`);
      refresh();
    },
  });
  const create = useMutation({
    mutationFn: () => listsApi.create({ name: name.trim(), type, keys }),
    onSuccess: (l) => { setName(""); setMsg(`Created “${l.name}” with ${keys.length} item${keys.length === 1 ? "" : "s"}`); refresh(); },
  });
  const err = toggle.error ?? create.error;

  return (
    <div ref={dd.root} className={cx("relative inline-block", className)}>
      <button {...dd.buttonProps} disabled={!keys.length} title={compact ? label ?? "Add to list" : undefined} aria-label={compact ? label ?? "Add to list" : undefined}
        className={compact
          ? "inline-flex size-6 items-center justify-center rounded-md text-zinc-400 hover:bg-zinc-100 hover:text-zinc-800 disabled:opacity-50 aria-expanded:bg-zinc-100 aria-expanded:text-zinc-800"
          : "inline-flex items-center gap-1.5 rounded-lg border border-zinc-200 bg-white px-3 py-1.5 text-sm font-medium text-zinc-700 hover:bg-zinc-50 disabled:opacity-50"}>
        {compact
          ? <svg viewBox="0 0 24 24" className="size-3.5" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden><path d="M3 6h11M3 12h11M3 18h7M18 14v8M14 18h8" /></svg>
          : <svg viewBox="0 0 24 24" className="size-4" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" aria-hidden><path d="M8 6h13M8 12h13M8 18h13M3 6h.01M3 12h.01M3 18h.01" /></svg>}
        {!compact && (label ?? "Add to list")}
      </button>
      {dd.open && (
        <div {...dd.panelProps} className="absolute right-0 z-30 mt-1 w-72 rounded-xl border border-zinc-200 bg-white p-2 text-sm shadow-lg">
          <div className="px-2 pb-1 text-xs text-zinc-500">
            {single ? "In my lists" : `Add ${keys.length.toLocaleString()} ${type === "device" ? "devices" : "PON ports"} to`}
          </div>
          {lists.isLoading && <div className="flex justify-center p-3"><Spinner /></div>}
          {lists.error && <div className="p-1"><ErrorBox error={lists.error} /></div>}
          {lists.data && !lists.data.length && <div className="px-2 py-1.5 text-zinc-400">No {type === "device" ? "device" : "PON port"} lists yet</div>}
          <div className="max-h-64 overflow-auto">
            {lists.data?.map((l) => (
              <button key={l.id} type="button" data-navitem disabled={toggle.isPending}
                onClick={() => toggle.mutate({ id: l.id, has: l.has })}
                className="flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left hover:bg-zinc-100 focus:bg-zinc-100 focus:outline-none">
                {single && (
                  <span className={cx("flex size-4 shrink-0 items-center justify-center rounded border", l.has ? "border-zinc-900 bg-zinc-900 text-white" : "border-zinc-300")}>
                    {l.has && <svg viewBox="0 0 16 16" className="size-3" fill="none" stroke="currentColor" strokeWidth="2.5"><path d="M3 8l3.5 3.5L13 5" /></svg>}
                  </span>
                )}
                <span className="min-w-0 flex-1 truncate text-zinc-800">{l.name}</span>
                <span className="text-xs tabular-nums text-zinc-400">{l.count}</span>
              </button>
            ))}
          </div>
          <form className="mt-1 flex gap-1 border-t border-zinc-100 pt-2" onSubmit={(e) => { e.preventDefault(); if (name.trim()) create.mutate(); }}>
            <input className={cx(inputCls, "h-8 flex-1")} placeholder="New list name" maxLength={120} value={name} onChange={(e) => setName(e.target.value)} />
            <button type="submit" disabled={!name.trim() || create.isPending}
              className="rounded-lg bg-zinc-900 px-2.5 text-xs font-medium text-white hover:bg-zinc-700 disabled:opacity-40">Create</button>
          </form>
          {msg && <div className="px-2 pt-2 text-xs text-emerald-700">{msg}</div>}
          {err && <div className="pt-2"><ErrorBox error={err} /></div>}
          <Link to="/lists" className="mt-1 block rounded-md px-2 py-1 text-xs text-brand-700 hover:underline">All my lists →</Link>
        </div>
      )}
    </div>
  );
}
