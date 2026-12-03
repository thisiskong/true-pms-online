import { useMemo, useState, type ReactNode } from "react";
import { Link, useNavigate, useParams } from "react-router";
import { keepPreviousData, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { api } from "../api/client";
import {
  conditionText, deviceKey, listsApi, STATUSES, TYPE_LABEL, viewHref,
  type ItemStatus, type PonPortRow, type Worklist, type WorklistItem,
} from "../api/lists";
import type { HealthRow } from "../api/types";
import { DataTable, type Column } from "../components/DataTable";
import { Modal } from "../components/Modal";
import { Badge, Breadcrumb, Button, Card, cx, ErrorBox, Field, inputCls, Pagination, Spinner, StatusBadge, PAGE_CLS } from "../components/ui";
import { ago, fmtTime, num } from "../lib/format";
import { Progress } from "./ListsPage";

type Item = WorklistItem;
type SortVal = string | number | null | undefined;

const STATUS_STYLE: Record<ItemStatus, string> = {
  open: "bg-white text-zinc-700 border-zinc-200",
  working: "bg-amber-50 text-amber-800 border-amber-200",
  done: "bg-emerald-50 text-emerald-800 border-emerald-200",
  ignored: "bg-zinc-100 text-zinc-500 border-zinc-200",
};

const dev = (i: Item) => i.data as HealthRow | null;
const port = (i: Item) => i.data as PonPortRow | null;
const pct = (used: number, cap: number) => Math.round((used / cap) * 100);

/** Where an item opens: the device page, or its PON port tab with that port's popup open. */
function itemHref(type: Worklist["type"], i: Item): string {
  if (type === "device") return `/devices/${i.key}`;
  const [d, p] = [i.key.slice(0, i.key.indexOf("/")), i.key.slice(i.key.indexOf("/") + 1)];
  return `/devices/${d}?tab=ponports&port=${encodeURIComponent(p)}`;
}

function Gone({ label }: { label: string }) {
  return (
    <span className="inline-flex items-center gap-1.5">
      <span className="text-zinc-500 line-through decoration-zinc-300">{label}</span>
      <span className="rounded bg-zinc-100 px-1 text-[10px] font-medium text-zinc-500" title="Not in the database any more (removed or renamed at the source, or not synced)">not in database</span>
    </span>
  );
}

function objectColumns(type: Worklist["type"]): Column<Item>[] {
  const nameCell = (i: Item, text: ReactNode) => (
    <span className="inline-flex items-center gap-1.5">
      {i.data ? <Link to={itemHref(type, i)} className="font-mono text-xs font-medium text-zinc-900 hover:text-brand-700 hover:underline">{text}</Link> : <Gone label={i.label} />}
      {i.new && <span className="rounded bg-brand-50 px-1 text-[10px] font-semibold text-brand-700" title="Not in the list when it was last marked as seen">new</span>}
    </span>
  );
  if (type === "device") return [
    { key: "name", header: "Device", sortable: true, render: (i) => nameCell(i, dev(i)?.name ?? i.label) },
    { key: "ip", header: "IP", sortable: true, render: (i) => <span className="font-mono text-xs">{dev(i)?.ip ?? "—"}</span> },
    { key: "model", header: "Vendor / model", sortable: true, render: (i) => [dev(i)?.vendor, dev(i)?.model].filter(Boolean).join(" ") || "—" },
    { key: "region", header: "Region", sortable: true, render: (i) => dev(i)?.region ?? "—" },
    { key: "province", header: "Province", sortable: true, className: "max-w-[180px] truncate", render: (i) => dev(i)?.province ?? "—" },
    { key: "sitename", header: "Site", sortable: true, render: (i) => dev(i)?.sitename ?? "—" },
    { key: "rebooted", header: "Last reboot", sortable: true, render: (i) => { const t = dev(i)?.uptime?.last_reboot_at; return <span title={fmtTime(t)}>{t ? ago(t) : "—"}</span>; } },
    { key: "lastping", header: "Last ping", sortable: true, render: (i) => {
      const u = dev(i)?.uptime;
      if (!u) return <span className="text-zinc-400">not polled</span>;
      return <span title={fmtTime(u.last_ping_success_at)}>{u.last_ping_success_at ? ago(u.last_ping_success_at) : <span className="text-rose-600">never</span>}</span>;
    } },
  ];
  return [
    { key: "name", header: "OLT", sortable: true, render: (i) => nameCell(i, port(i)?.device_name ?? i.label) },
    { key: "ponport", header: "PON port", sortable: true, render: (i) => <span className="font-mono text-xs text-zinc-700">{port(i)?.ponport ?? i.key.split("/")[1]}</span> },
    { key: "ifname", header: "Name", sortable: true, render: (i) => port(i)?.ifname ?? "—" },
    { key: "ifoper", header: "Oper", sortable: true, render: (i) => <StatusBadge value={port(i)?.ifoper} /> },
    { key: "usage", header: "Subscribers / available", sortable: true, render: (i) => {
      const p = port(i);
      if (!p) return "—";
      if (!p.onu_capacity) return <span className="tabular-nums">{p.onu_count}</span>;
      const v = pct(p.onu_count, p.onu_capacity);
      return <span className={cx("tabular-nums", v > 100 ? "text-rose-600" : v >= 90 ? "text-amber-600" : "text-zinc-800")}>{p.onu_count} / {p.onu_capacity} · {v}%</span>;
    } },
    { key: "speed", header: "Speed", render: (i) => port(i)?.speed_text ?? "—" },
    { key: "lastseen", header: "Last seen", sortable: true, render: (i) => <span className="text-zinc-500">{fmtTime(port(i)?.lastseen)}</span> },
  ];
}

const SORT_VALUE: Record<string, (i: Item) => SortVal> = {
  name: (i) => dev(i)?.name ?? port(i)?.device_name ?? i.label,
  ip: (i) => dev(i)?.ip, model: (i) => [dev(i)?.vendor, dev(i)?.model].filter(Boolean).join(" ") || null,
  region: (i) => dev(i)?.region, province: (i) => dev(i)?.province, sitename: (i) => dev(i)?.sitename,
  rebooted: (i) => dev(i)?.uptime?.last_reboot_at, lastping: (i) => dev(i)?.uptime?.last_ping_success_at,
  ponport: (i) => port(i)?.ponport, ifname: (i) => port(i)?.ifname, ifoper: (i) => port(i)?.ifoper,
  usage: (i) => { const p = port(i); return p?.onu_capacity ? p.onu_count / p.onu_capacity : null; },
  lastseen: (i) => port(i)?.lastseen,
  status: (i) => STATUSES.indexOf(i.status), updated: (i) => i.updated_at,
};

function compare(a: SortVal, b: SortVal): number {
  if (typeof a === "number" && typeof b === "number") return a - b;
  return String(a).localeCompare(String(b), undefined, { numeric: true, sensitivity: "base" });
}

function NoteCell({ value, onSave, busy }: { value: string; onSave: (v: string) => void; busy: boolean }) {
  const [draft, setDraft] = useState<string | null>(null);
  if (draft === null) {
    return (
      <button type="button" onClick={() => setDraft(value)} title={value || "Add a note"}
        className={cx("block max-w-[260px] truncate rounded px-1 py-0.5 text-left text-xs hover:bg-zinc-100", value ? "text-zinc-700" : "text-zinc-300")}>
        {value || "add note"}
      </button>
    );
  }
  const save = () => { if (draft !== value) onSave(draft); setDraft(null); };
  return (
    <input autoFocus className={cx(inputCls, "h-7 w-64 text-xs")} maxLength={2000} value={draft} disabled={busy}
      onChange={(e) => setDraft(e.target.value)} onBlur={save}
      onKeyDown={(e) => { if (e.key === "Enter") save(); if (e.key === "Escape") setDraft(null); }} />
  );
}

function DeviceAdder({ listId, have }: { listId: number; have: Set<string> }) {
  const [q, setQ] = useState("");
  const qc = useQueryClient();
  const found = useQuery({
    queryKey: ["devices", { q, size: 8 }], queryFn: ({ signal }) => api.devices({ q, size: 8 }, signal),
    enabled: q.trim().length >= 2, placeholderData: keepPreviousData,
  });
  const add = useMutation({
    mutationFn: (id: number) => listsApi.addItems(listId, [deviceKey(id)]),
    onSuccess: () => qc.invalidateQueries({ queryKey: ["lists"] }),
  });
  return (
    <div className="relative">
      <input className={cx(inputCls, "w-72")} placeholder="Add a device: name, site or IP" value={q} onChange={(e) => setQ(e.target.value)} />
      {q.trim().length >= 2 && found.data && (
        <div className="absolute z-20 mt-1 w-[28rem] rounded-xl border border-zinc-200 bg-white p-1 text-sm shadow-lg">
          {!found.data.items.length && <div className="px-2 py-1.5 text-zinc-400">No devices match</div>}
          {found.data.items.map((d) => {
            const inList = have.has(deviceKey(d.id));
            return (
              <button key={d.id} type="button" disabled={inList || add.isPending} onClick={() => add.mutate(d.id)}
                className="flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left hover:bg-zinc-100 disabled:opacity-50">
                <span className="font-mono text-xs font-medium text-zinc-900">{d.name ?? d.id}</span>
                <span className="font-mono text-xs text-zinc-500">{d.ip}</span>
                <span className="truncate text-xs text-zinc-400">{[d.model, d.sitename].filter(Boolean).join(" · ")}</span>
                <span className="ml-auto text-xs text-zinc-500">{inList ? "in list" : "+ add"}</span>
              </button>
            );
          })}
          <button type="button" onClick={() => setQ("")} className="w-full px-2 py-1 text-right text-xs text-zinc-400 hover:text-zinc-700">close</button>
        </div>
      )}
      {add.error && <div className="pt-1"><ErrorBox error={add.error} /></div>}
    </div>
  );
}

const PAGE = 100;

/** Keyed by id, so filters and paging start fresh when moving to another list (e.g. after Freeze). */
export function ListPage() {
  const id = useParams().id;
  return <ListBody key={id} id={Number(id)} />;
}

function ListBody({ id }: { id: number }) {
  const navigate = useNavigate();
  const qc = useQueryClient();
  const q = useQuery({ queryKey: ["lists", "items", id], queryFn: () => listsApi.items(id), enabled: Number.isFinite(id), retry: false });
  const [status, setStatus] = useState<ItemStatus | "all" | "new">("all");
  const [text, setText] = useState("");
  const [sort, setSort] = useState("name");
  const [order, setOrder] = useState<"asc" | "desc">("asc");
  const [page, setPage] = useState(1);
  const [modal, setModal] = useState<null | "edit" | "freeze" | "delete">(null);
  const refresh = () => qc.invalidateQueries({ queryKey: ["lists"] });

  const setItem = useMutation({
    mutationFn: ({ key, patch }: { key: string; patch: { status?: ItemStatus; note?: string } }) => listsApi.setItem(id, key, patch),
    onSuccess: refresh,
  });
  const removeItems = useMutation({ mutationFn: (keys: string[]) => listsApi.removeItems(id, keys), onSuccess: refresh });
  const addBack = useMutation({ mutationFn: (keys: string[]) => listsApi.addItems(id, keys), onSuccess: refresh });
  const seen = useMutation({ mutationFn: () => listsApi.seen(id), onSuccess: refresh });

  const items = useMemo(() => q.data?.items ?? [], [q.data]);
  const counts = useMemo(() => {
    const c: Record<string, number> = { all: items.length, new: 0, open: 0, working: 0, done: 0, ignored: 0 };
    for (const i of items) { c[i.status]++; if (i.new) c.new++; }
    return c;
  }, [items]);
  const rows = useMemo(() => {
    const t = text.trim().toLowerCase();
    const kept = items.filter((i) => (status === "all" || (status === "new" ? i.new : i.status === status)) &&
      (!t || [i.label, i.note, dev(i)?.name, dev(i)?.ip, dev(i)?.sitename, port(i)?.ponport, port(i)?.ifname].some((v) => v?.toLowerCase().includes(t))));
    const get = SORT_VALUE[sort] ?? SORT_VALUE.name;
    const dir = order === "desc" ? -1 : 1;
    return [...kept].sort((a, b) => {
      const va = get(a), vb = get(b);
      const ea = va == null || va === "", eb = vb == null || vb === "";
      if (ea || eb) return ea && eb ? 0 : ea ? 1 : -1;
      return dir * compare(va, vb);
    });
  }, [items, status, text, sort, order]);

  if (q.isLoading) return <div className="flex justify-center p-16"><Spinner className="size-6" /></div>;
  if (q.error || !q.data) return <div className={PAGE_CLS}><ErrorBox error={q.error ?? "not found"} /></div>;
  const { list, gone, excluded, truncated } = q.data;
  const smart = list.kind === "smart";
  const href = viewHref(list);
  const have = new Set(items.map((i) => i.key));

  const onSort = (k: string) => { setOrder(sort === k && order === "asc" ? "desc" : "asc"); setSort(k); setPage(1); };
  const columns: Column<Item>[] = [
    ...objectColumns(list.type),
    { key: "status", header: "Status", sortable: true, render: (i) => (
      <select value={i.status} aria-label="status" disabled={setItem.isPending}
        onChange={(e) => setItem.mutate({ key: i.key, patch: { status: e.target.value as ItemStatus } })}
        className={cx("h-7 rounded-md border px-1.5 text-xs font-medium", STATUS_STYLE[i.status])}>
        {STATUSES.map((s) => <option key={s} value={s}>{s}</option>)}
      </select>
    ) },
    { key: "note", header: "Note", render: (i) => <NoteCell value={i.note} busy={setItem.isPending} onSave={(note) => setItem.mutate({ key: i.key, patch: { note } })} /> },
    { key: "updated", header: "Updated", sortable: true, render: (i) => <span className="text-xs text-zinc-400" title={fmtTime(i.updated_at)}>{i.updated_at ? ago(i.updated_at) : ""}</span> },
    { key: "remove", header: "", render: (i) => (
      <button type="button" onClick={() => removeItems.mutate([i.key])} disabled={removeItems.isPending}
        title={smart ? "Exclude from this list (status and note are kept; you can bring it back)" : "Remove from this list (its note goes too)"}
        className="rounded px-1.5 text-zinc-400 hover:bg-rose-50 hover:text-rose-600">×</button>
    ) },
  ];
  const err = setItem.error ?? removeItems.error ?? addBack.error ?? seen.error;
  const pill = (active: boolean) => cx("rounded-md px-2.5 py-1 text-xs font-medium", active ? "bg-zinc-900 text-white" : "bg-zinc-100 text-zinc-600 hover:bg-zinc-200");

  return (
    <div className={PAGE_CLS}>
      <Breadcrumb items={[{ label: "My lists", to: "/lists" }, { label: list.name }]} />
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0">
          <h1 className="flex flex-wrap items-center gap-2 text-xl font-semibold text-zinc-900">
            {list.name}
            <Badge tone={smart ? "brand" : "slate"}>{smart ? "smart" : "fixed"}</Badge>
            <span className="text-sm font-normal text-zinc-500">{TYPE_LABEL[list.type]}</span>
          </h1>
          {list.description && <p className="mt-0.5 whitespace-pre-line text-sm text-zinc-600">{list.description}</p>}
          {smart && (
            <p className="mt-1 text-sm text-zinc-500">
              {conditionText(list)}{href && <> · <Link to={href} className="text-brand-700 hover:underline">open the page ↗</Link></>}
            </p>
          )}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {!smart && list.type === "device" && <DeviceAdder listId={id} have={have} />}
          <Link to={`/fiber?list=${id}`} title="Fiber health of the OLTs / PON ports in this list"
            className="inline-flex h-8 items-center rounded-md border border-zinc-200 bg-white px-3 text-sm font-medium text-zinc-900 shadow-sm hover:bg-zinc-100">Fiber health →</Link>
          <Button onClick={() => setModal("edit")}>Edit</Button>
          {smart && <Button onClick={() => setModal("freeze")} title="Keep today's members as a fixed list">Freeze</Button>}
          <Button variant="ghost" onClick={() => setModal("delete")}>Delete</Button>
        </div>
      </div>

      {smart && (counts.new > 0 || gone.length > 0 || list.seen_at) && (
        <div className="flex flex-wrap items-center gap-3 rounded-xl border border-brand-200 bg-brand-50/60 px-4 py-2.5 text-sm">
          <span className="text-zinc-700">
            Since {fmtTime(list.seen_at)}:{" "}
            <b className={counts.new ? "text-brand-800" : "text-zinc-500"}>+{counts.new} new</b>{" · "}
            <b className={gone.length ? "text-zinc-800" : "text-zinc-500"}>{gone.length} gone</b>
          </span>
          {(counts.new > 0 || gone.length > 0) && <Button onClick={() => seen.mutate()} disabled={seen.isPending}>Mark as seen</Button>}
          <span className="text-xs text-zinc-500">Members follow the local data; it changes only when the database is synced.</span>
        </div>
      )}
      {err && <ErrorBox error={err} />}

      <Card bodyClass="p-0">
        <div className="flex flex-wrap items-center gap-2 border-b border-zinc-100 px-4 py-3">
          <div className="flex flex-wrap gap-1">
            {(["all", ...(smart ? ["new"] : []), ...STATUSES] as (ItemStatus | "all" | "new")[]).map((s) => (
              <button key={s} type="button" onClick={() => { setStatus(s); setPage(1); }} className={pill(status === s)}>
                {s} <span className="opacity-60">{num(counts[s])}</span>
              </button>
            ))}
          </div>
          <input className={cx(inputCls, "max-w-xs")} placeholder="Filter by name, IP, site, port or note" value={text} onChange={(e) => { setText(e.target.value); setPage(1); }} />
          <div className="ml-auto"><Progress total={counts.all} done={counts.done} working={counts.working} ignored={counts.ignored} /></div>
        </div>
        {truncated && <p className="px-4 pt-2 text-xs text-amber-700">Only the first 5,000 matching devices are in this list. Narrow the filters to see the rest.</p>}
        <div className="px-1">
          <DataTable columns={columns} rows={rows.slice((page - 1) * PAGE, page * PAGE)} rowKey={(i) => i.key} dense
            sort={sort} order={order} onSort={onSort}
            empty={items.length ? "No items match" : smart ? "Nothing matches these filters right now" :
              list.type === "device" ? "Empty list. Add devices with the search box above or “Add to list” on a device page."
                : "Empty list. Add PON ports with “Add to list” on a device's PON port tab."} />
        </div>
        {rows.length > PAGE && <div className="px-4 pb-3"><Pagination page={page} size={PAGE} total={rows.length} onPage={setPage} /></div>}
      </Card>

      {smart && gone.length > 0 && (
        <Card title={`Gone since ${fmtTime(list.seen_at)} (${gone.length})`} actions={<span className="text-xs text-zinc-400">matched then, not now</span>}>
          <ul className="flex flex-wrap gap-x-4 gap-y-1 text-sm">
            {gone.map((i) => <li key={i.key}>{i.data ? <Link className="font-mono text-xs text-zinc-700 hover:underline" to={itemHref(list.type, i)}>{i.label}</Link> : <Gone label={i.label} />}</li>)}
          </ul>
        </Card>
      )}
      {smart && excluded.length > 0 && (
        <Card title={`Excluded by hand (${excluded.length})`}>
          <ul className="flex flex-col gap-1 text-sm">
            {excluded.map((i) => (
              <li key={i.key} className="flex items-center gap-2">
                <span className="font-mono text-xs text-zinc-700">{i.label}</span>
                {i.note && <span className="truncate text-xs text-zinc-400">{i.note}</span>}
                <button type="button" onClick={() => addBack.mutate([i.key])} className="text-xs text-brand-700 hover:underline">bring back</button>
              </li>
            ))}
          </ul>
        </Card>
      )}

      {modal === "edit" && <EditModal list={list} onClose={() => setModal(null)} />}
      {modal === "freeze" && <FreezeModal list={list} onClose={() => setModal(null)} onDone={(nid) => navigate(`/lists/${nid}`)} />}
      {modal === "delete" && <DeleteModal list={list} count={items.length} onClose={() => setModal(null)} onDone={() => navigate("/lists")} />}
    </div>
  );
}

function EditModal({ list, onClose }: { list: Worklist; onClose: () => void }) {
  const qc = useQueryClient();
  const [name, setName] = useState(list.name);
  const [description, setDescription] = useState(list.description);
  const save = useMutation({
    mutationFn: () => listsApi.update(list.id, { name: name.trim(), description }),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["lists"] }); onClose(); },
  });
  return (
    <Modal title="Edit list" onClose={onClose}>
      <form className="flex flex-col gap-3" onSubmit={(e) => { e.preventDefault(); if (name.trim()) save.mutate(); }}>
        <Field label="Name"><input autoFocus className={inputCls} maxLength={120} value={name} onChange={(e) => setName(e.target.value)} /></Field>
        <Field label="Description"><textarea className={`${inputCls} h-auto py-1.5`} rows={3} maxLength={2000} value={description} onChange={(e) => setDescription(e.target.value)} /></Field>
        {list.kind === "smart" && (
          <p className="text-xs text-zinc-500">To change the filters, <Link className="text-brand-700 hover:underline" to={viewHref(list) ?? "/"}>open the page</Link>, adjust them and save a new list.</p>
        )}
        {save.error && <ErrorBox error={save.error} />}
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" disabled={!name.trim() || save.isPending}>Save</Button>
        </div>
      </form>
    </Modal>
  );
}

function FreezeModal({ list, onClose, onDone }: { list: Worklist; onClose: () => void; onDone: (id: number) => void }) {
  const qc = useQueryClient();
  const [name, setName] = useState(`${list.name} (${new Date().toISOString().slice(0, 10)})`);
  const go = useMutation({
    mutationFn: () => listsApi.freeze(list.id, name.trim()),
    onSuccess: (l) => { qc.invalidateQueries({ queryKey: ["lists"] }); onDone(l.id); },
  });
  return (
    <Modal title="Freeze as a fixed list" onClose={onClose}
      subtitle="Copies today's members, with their status and note, into a new fixed list that no longer changes with the data.">
      <form className="flex flex-col gap-3" onSubmit={(e) => { e.preventDefault(); if (name.trim()) go.mutate(); }}>
        <Field label="New list name"><input autoFocus className={inputCls} maxLength={120} value={name} onChange={(e) => setName(e.target.value)} /></Field>
        {go.error && <ErrorBox error={go.error} />}
        <div className="flex justify-end gap-2">
          <Button variant="ghost" onClick={onClose}>Cancel</Button>
          <Button type="submit" variant="primary" disabled={!name.trim() || go.isPending}>Freeze</Button>
        </div>
      </form>
    </Modal>
  );
}

function DeleteModal({ list, count, onClose, onDone }: { list: Worklist; count: number; onClose: () => void; onDone: () => void }) {
  const qc = useQueryClient();
  const go = useMutation({
    mutationFn: () => listsApi.remove(list.id),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ["lists"] }); onDone(); },
  });
  return (
    <Modal title={`Delete “${list.name}”?`} onClose={onClose}>
      <p className="text-sm text-zinc-700">
        This deletes the list and the status and notes of its {count.toLocaleString()} item{count === 1 ? "" : "s"}. It cannot be undone.
        The devices and ports themselves are not affected.
      </p>
      {go.error && <div className="pt-3"><ErrorBox error={go.error} /></div>}
      <div className="flex justify-end gap-2 pt-4">
        <Button variant="ghost" onClick={onClose}>Cancel</Button>
        <button type="button" onClick={() => go.mutate()} disabled={go.isPending}
          className="inline-flex h-8 items-center rounded-md bg-rose-600 px-3 text-sm font-medium text-white hover:bg-rose-700 disabled:opacity-50">Delete list</button>
      </div>
    </Modal>
  );
}

