import { useState } from "react";
import { Link, useNavigate } from "react-router";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { conditionText, listsApi, TYPE_LABEL, type ListType, type WorklistSummary } from "../api/lists";
import { DataTable, type Column } from "../components/DataTable";
import { Badge, Button, Card, cx, ErrorBox, inputCls, PAGE_CLS } from "../components/ui";
import { ago, fmtTime } from "../lib/format";

/** Done / working / open as one bar; ignored items are left out of the total. */
export function Progress({ total, done, working, ignored }: { total: number | null; done: number; working: number; ignored: number }) {
  const n = (total ?? 0) - ignored;
  if (!n || n < 0) return <span className="text-zinc-400">—</span>;
  const p = (v: number) => `${Math.min(100, (v / n) * 100)}%`;
  return (
    <div className="flex min-w-[140px] items-center gap-2" title={`${done} done · ${working} working · ${Math.max(0, n - done - working)} open${ignored ? ` · ${ignored} ignored` : ""}`}>
      <div className="flex h-1.5 w-20 overflow-hidden rounded-full bg-zinc-100">
        <div className="h-full bg-emerald-500" style={{ width: p(done) }} />
        <div className="h-full bg-amber-400" style={{ width: p(working) }} />
      </div>
      <span className="text-xs tabular-nums text-zinc-500">{done} / {n}</span>
    </div>
  );
}

const COLUMNS: Column<WorklistSummary>[] = [
  { key: "name", header: "List", render: (l) => (
    <div className="min-w-0">
      <div className="font-medium text-zinc-900">{l.name}</div>
      {l.description && <div className="max-w-[420px] truncate text-xs text-zinc-500">{l.description}</div>}
    </div>
  ) },
  { key: "type", header: "Of", render: (l) => TYPE_LABEL[l.type] },
  { key: "kind", header: "Kind", render: (l) => l.kind === "smart"
    ? <span className="inline-flex items-center gap-1.5"><Badge tone="brand">smart</Badge><span className="max-w-[320px] truncate text-xs text-zinc-500">{conditionText(l)}</span></span>
    : <Badge>fixed</Badge> },
  { key: "count", header: "Items", className: "text-right", render: (l) => (
    <span className="tabular-nums" title={l.kind === "smart" ? "Members when the list was last opened" : undefined}>{l.count == null ? "—" : l.count.toLocaleString()}</span>
  ) },
  { key: "progress", header: "Done", render: (l) => <Progress total={l.count} done={l.done} working={l.working} ignored={l.ignored} /> },
  { key: "updated", header: "Changed", render: (l) => {
    const t = [l.updated_at, l.item_updated_at].filter(Boolean).sort().at(-1) ?? null;
    return <span className="text-zinc-500" title={fmtTime(t)}>{ago(t)}</span>;
  } },
];

export function ListsPage() {
  const navigate = useNavigate();
  const qc = useQueryClient();
  const lists = useQuery({ queryKey: ["lists", "all"], queryFn: () => listsApi.all(), retry: false });
  const [name, setName] = useState("");
  const [type, setType] = useState<ListType>("device");
  const create = useMutation({
    mutationFn: () => listsApi.create({ name: name.trim(), type }),
    onSuccess: (l) => { qc.invalidateQueries({ queryKey: ["lists"] }); navigate(`/lists/${l.id}`); },
  });

  return (
    <div className={PAGE_CLS}>
      <div>
        <h1 className="text-xl font-semibold text-zinc-900">My lists</h1>
        <p className="text-sm text-zinc-500">
          Devices and PON ports to come back to, each with a status and a note.
          A <b className="font-medium text-zinc-700">smart</b> list keeps a page's filters and updates itself;
          a <b className="font-medium text-zinc-700">fixed</b> list holds exactly what you add.
        </p>
      </div>

      <Card bodyClass="p-0">
        <form className="flex flex-wrap items-center gap-2 border-b border-zinc-100 px-4 py-3"
          onSubmit={(e) => { e.preventDefault(); if (name.trim()) create.mutate(); }}>
          <input className={cx(inputCls, "max-w-xs")} placeholder="New fixed list name" maxLength={120} value={name} onChange={(e) => setName(e.target.value)} />
          <select className={cx(inputCls, "w-auto")} value={type} onChange={(e) => setType(e.target.value as ListType)} aria-label="list of">
            <option value="device">of devices</option>
            <option value="ponport">of PON ports</option>
          </select>
          <Button type="submit" variant="primary" disabled={!name.trim() || create.isPending}>Create</Button>
          <span className="ml-auto text-xs text-zinc-400">
            Smart lists: use <b className="font-medium">☆ Save as list</b> on <Link className="text-brand-700 hover:underline" to="/devices">Devices</Link>,{" "}
            <Link className="text-brand-700 hover:underline" to="/network/reboots">Reboots</Link> or{" "}
            <Link className="text-brand-700 hover:underline" to="/network/unreachable">Unreachable</Link>
          </span>
        </form>
        {create.error && <div className="px-4 pt-3"><ErrorBox error={create.error} /></div>}
        <div className="px-1">
          {lists.error ? <div className="p-4"><ErrorBox error={lists.error} /></div> : (
            <DataTable columns={COLUMNS} rows={lists.data ?? []} rowKey={(l) => l.id} loading={lists.isLoading}
              onRowClick={(l) => navigate(`/lists/${l.id}`)}
              empty="No lists yet. Create one above, use “Add to list” on a device or PON port, or “Save as list” on a list page." />
          )}
        </div>
      </Card>
    </div>
  );
}
