import { useState } from "react";
import { Link } from "react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import type { Params } from "../../api/client";
import { fiberApi, type FacetValue, type FiberSummary, type Level, type ScopeFacet } from "../../api/fiber";
import { listsApi, TYPE_LABEL } from "../../api/lists";
import { num } from "../../lib/format";
import { Modal } from "../Modal";
import { useDropdown } from "../useDropdown";
import { Button, cx, ErrorBox, Field, inputCls, Spinner } from "../ui";
import { LEVEL_LABEL } from "./score";

export const SCOPE_KEYS = ["list", "region", "province", "vendor"] as const;
const FACETS: ScopeFacet[] = ["region", "province", "vendor"];

/** The page-wide filter from the URL: worklist id and region / province / vendor. */
export function scopeFromUrl(sp: URLSearchParams): Params {
  const p: Params = {};
  for (const k of SCOPE_KEYS) {
    const v = sp.get(k);
    if (v) p[k] = v;
  }
  return p;
}

// A–Z in Thai collation order (province / district names), numbers in natural order
const byName = new Intl.Collator("th", { numeric: true, sensitivity: "base" });

/**
 * Dropdown with the OLT count in grey after each value (a native <select> cannot style part of an option), and a
 * search box, since Province lists hundreds of province / district values.
 */
function FacetSelect({ label, value, options, onChange }: { label: string; value: string; options: FacetValue[] | undefined; onChange: (v: string) => void }) {
  const dd = useDropdown();
  const [q, setQ] = useState("");
  const sorted = [...(options ?? [])].sort((a, b) => byName.compare(a.value, b.value));
  const list = value && !sorted.some((o) => o.value === value) ? [{ value, count: 0 }, ...sorted] : sorted;
  const shown = q ? list.filter((o) => o.value.toLowerCase().includes(q.toLowerCase())) : list;
  const cur = list.find((o) => o.value === value);
  const pick = (v: string) => { onChange(v); dd.setOpen(false); setQ(""); };
  const olts = (n: number) => num(n);   // OLTs with that value
  const first = () => dd.root.current?.querySelector<HTMLElement>("[data-navitem]")?.focus();

  return (
    <div className="flex min-w-0 flex-col gap-1">
      <span className="text-xs font-medium text-zinc-700">{label}</span>
      <div ref={dd.root} className="relative">
        <button {...dd.buttonProps} aria-label={`${label}: ${value || "All"}`}
          className={cx(inputCls, "flex items-center gap-1 text-left")}>
          <span className="min-w-0 flex-1 truncate">
            {value ? <>{value} {cur && <span className="text-zinc-400">({olts(cur.count)})</span>}</> : "All"}
          </span>
          <svg viewBox="0 0 16 16" className="size-3.5 shrink-0 text-zinc-500" fill="none" stroke="currentColor" strokeWidth="1.8" aria-hidden><path d="M4 6l4 4 4-4" /></svg>
        </button>
        {dd.open && (
          <div {...dd.panelProps} role="listbox" aria-label={label}
            className="absolute left-0 z-30 mt-1 w-max min-w-full max-w-[22rem] rounded-lg border border-zinc-200 bg-white p-1 text-sm shadow-lg">
            {list.length > 8 && (
              <input autoFocus className={cx(inputCls, "mb-1 h-7")} placeholder="Search" value={q} onChange={(e) => setQ(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "ArrowDown") { e.preventDefault(); first(); }
                  else if (e.key === "Enter") { e.preventDefault(); if (shown.length) pick(shown[0].value); }
                }} />
            )}
            <div className="max-h-72 overflow-auto">
              {!q && (
                <button type="button" data-navitem role="option" aria-selected={!value} onClick={() => pick("")}
                  className={cx("block w-full rounded-md px-2 py-1 text-left hover:bg-zinc-100 focus:bg-zinc-100 focus:outline-none", !value && "font-medium")}>All</button>
              )}
              {shown.map((o) => (
                <button key={o.value} type="button" data-navitem role="option" aria-selected={o.value === value} onClick={() => pick(o.value)}
                  className={cx("flex w-full items-baseline justify-between gap-3 rounded-md px-2 py-1 text-left hover:bg-zinc-100 focus:bg-zinc-100 focus:outline-none",
                    o.value === value && "bg-zinc-50 font-medium")}>
                  <span className="truncate text-zinc-800">{o.value}</span>
                  <span className="shrink-0 text-xs tabular-nums text-zinc-400" title={`${num(o.count)} OLTs`}>{olts(o.count)}</span>
                </button>
              ))}
              {!shown.length && <div className="px-2 py-1.5 text-zinc-400">No match</div>}
            </div>
          </div>
        )}
      </div>
    </div>
  );
}

/**
 * Filter for the whole page: a worklist (today's members) and/or region, province, vendor. KPIs, charts, the bad ONU
 * list and the suspects follow it; the whole-network figures stay visible next to the KPIs.
 */
export function ScopeBar({ scope, summary, onChange }: {
  scope: Params; summary: FiberSummary | undefined; onChange: (patch: Record<string, string | null>) => void;
}) {
  const lists = useQuery({ queryKey: ["lists"], queryFn: () => listsApi.all(), retry: false, staleTime: 60_000 });
  const active = SCOPE_KEYS.some((k) => scope[k]);
  const sc = summary?.scope;
  const listId = (scope.list as string | undefined) ?? "";
  const known = lists.data?.some((l) => String(l.id) === listId);

  return (
    <div className={cx("rounded-xl border bg-white px-4 py-3 shadow-sm", active ? "border-brand-200 ring-1 ring-brand-100" : "border-zinc-200")}>
      <div className="grid grid-cols-2 items-end gap-3 sm:grid-cols-4 lg:grid-cols-6">
        <div className="col-span-2">
          <Field label="Worklist">
            <select className={inputCls} value={listId} onChange={(e) => onChange({ list: e.target.value || null })}
              disabled={!!lists.error}>
              <option value="">{lists.error ? "Lists unavailable" : "All OLTs (no list)"}</option>
              {listId && !known && <option value={listId}>{sc?.list?.name ?? `List #${listId}`}</option>}
              {(lists.data ?? []).map((l) => (
                <option key={l.id} value={l.id}>
                  {l.name} · {TYPE_LABEL[l.type].toLowerCase()}{l.kind === "smart" ? " · smart" : ""}{l.count != null ? ` · ${num(l.count)}` : ""}
                </option>
              ))}
            </select>
          </Field>
        </div>
        {FACETS.map((f) => (
          <FacetSelect key={f} label={f[0].toUpperCase() + f.slice(1)} value={(scope[f] as string | undefined) ?? ""}
            options={summary?.facets[f]} onChange={(v) => onChange({ [f]: v || null })} />
        ))}
        <div className="flex items-end justify-end">
          {active && <Button variant="ghost" onClick={() => onChange({ list: null, region: null, province: null, vendor: null })}>✕ Clear filter</Button>}
        </div>
      </div>
      {active && (
        <p className="mt-2 text-xs text-zinc-500">
          {!summary ? <Spinner className="size-3" /> : sc ? (
            <>
              Showing <span className="font-medium text-zinc-800">{num(sc.olts)} OLT{sc.olts === 1 ? "" : "s"}</span>
              {sc.list && <>
                {" "}from list <Link to={`/lists/${sc.list.id}`} className="font-medium text-brand-700 hover:underline">{sc.list.name}</Link>
                {" "}({num(sc.list.with_fiber)} of {num(sc.list.members)} {TYPE_LABEL[sc.list.type].toLowerCase()} have fiber data
                {sc.list.kind === "smart" ? ", today's members" : ""})
              </>}
              {" "}· {num(summary.onus)} ONUs scored. Whole-network figures are shown in grey under each number.
            </>
          ) : null}
        </p>
      )}
    </div>
  );
}

/** "Save as list": every suspect row in the current scope and search, as a fixed worklist (OLTs, or PON ports for L1 / L2). */
export function SaveSuspectsAsList({ level, params, total }: { level: Level; params: Params; total: number }) {
  const [open, setOpen] = useState(false);
  const [name, setName] = useState("");
  const qc = useQueryClient();
  const keys = useQuery({
    queryKey: ["fiberSuspectKeys", level, params],
    queryFn: () => fiberApi.suspectKeys({ ...params, level }),
    enabled: open,
  });
  const create = useMutation({
    mutationFn: () => listsApi.create({ name: name.trim(), type: keys.data!.type, keys: keys.data!.keys,
      description: `Suspect ${LEVEL_LABEL[level]} from fiber health run ${keys.data!.date}` }),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["lists"] }),
  });
  const k = keys.data;
  const what = level === "device" ? "OLTs" : "PON ports";

  return (
    <>
      <Button onClick={() => setOpen(true)} disabled={!total} title={`Keep these suspects as a worklist of ${what}`}>☆ Save as list</Button>
      {open && (
        <Modal title="Save suspects as a list" onClose={() => { setOpen(false); create.reset(); }}
          subtitle={`A fixed list of the ${what} behind the ${num(total)} suspect ${LEVEL_LABEL[level]} shown, to work through in the field.`}>
          {keys.isLoading && <div className="flex justify-center p-4"><Spinner /></div>}
          {keys.error && <ErrorBox error={keys.error} />}
          {k && (create.data ? (
            <div className="flex flex-col gap-3 text-sm">
              <p className="text-zinc-700">Saved “{create.data.name}” with {num(k.keys.length)} {what}.</p>
              <div className="flex justify-end"><Link to={`/lists/${create.data.id}`} className="font-medium text-brand-700 hover:underline">Open list →</Link></div>
            </div>
          ) : (
            <form className="flex flex-col gap-3" onSubmit={(e) => { e.preventDefault(); if (name.trim() && k.keys.length) create.mutate(); }}>
              <div className="rounded-lg bg-zinc-50 px-3 py-2 text-sm text-zinc-700">
                {num(k.keys.length)} {what} from {num(k.rows)} suspect {LEVEL_LABEL[level]}
                {k.rows_without_keys > 0 && <span className="text-amber-700"> · {num(k.rows_without_keys)} not in the inventory, left out</span>}
                {k.truncated && <span className="text-amber-700"> · capped at 5,000</span>}
              </div>
              <Field label="Name">
                <input autoFocus className={inputCls} maxLength={120} value={name} onChange={(e) => setName(e.target.value)}
                  placeholder={`e.g. Suspect ${LEVEL_LABEL[level]} ${k.date}`} />
              </Field>
              {create.error && <ErrorBox error={create.error} />}
              <div className="flex justify-end gap-2">
                <Button variant="ghost" onClick={() => setOpen(false)}>Cancel</Button>
                <Button type="submit" variant="primary" disabled={!name.trim() || !k.keys.length || create.isPending}>Save list</Button>
              </div>
            </form>
          ))}
        </Modal>
      )}
    </>
  );
}
