import { useState } from "react";
import { Link } from "react-router";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { conditionText, listsApi, TYPE_LABEL } from "../../api/lists";
import type { ListDraftPart } from "../../hooks/useChat";
import { Button, ErrorBox, inputCls } from "../ui";

// Outcome per draft (the tool call id), kept outside the component: the chat panel remounts when it moves between the
// side panel and the full page, and a draft must not be created twice.
const outcome = new Map<string, { id: number; name: string } | "dismissed">();

/**
 * A worklist the assistant drafted (propose_worklist). Nothing exists until the user clicks Create list, which posts
 * to /api/lists from the browser, as the signed-in user, exactly like "Save as list" on the pages.
 */
export function ListDraftCard({ p }: { p: ListDraftPart }) {
  const d = p.draft;
  const [name, setName] = useState(d.name);
  const [done, setDone] = useState(() => outcome.get(p.id));
  const qc = useQueryClient();

  const create = useMutation({
    mutationFn: () => listsApi.create(d.kind === "smart"
      ? { name: name.trim(), description: d.description, type: d.type, kind: "smart", view: d.view, params: (d.params ?? {}) as Record<string, string> }
      : { name: name.trim(), description: d.description, type: d.type, kind: "fixed", keys: d.keys }),
    onSuccess: (l) => {
      const v = { id: l.id, name: l.name };
      outcome.set(p.id, v);
      setDone(v);
      qc.invalidateQueries({ queryKey: ["lists"] });
    },
  });
  const dismiss = () => { outcome.set(p.id, "dismissed"); setDone("dismissed"); };

  const what = TYPE_LABEL[d.type].toLowerCase();
  const source = d.kind === "smart" && d.view ? conditionText({ view: d.view, params: d.params ?? {} }) : null;

  if (done === "dismissed") {
    return <div className="text-xs italic text-zinc-400">Draft list “{d.name}” dismissed.</div>;
  }
  return (
    <div className="rounded-lg border border-zinc-200 bg-white text-sm shadow-sm">
      <div className="flex items-start justify-between gap-3 border-b border-zinc-100 px-3 py-2">
        <div className="min-w-0">
          <div className="text-[11px] font-medium uppercase tracking-wide text-zinc-400">
            {done ? "Worklist created" : d.kind === "smart" ? "Draft smart list" : "Draft list"}
          </div>
          <div className="text-zinc-700">
            <span className="font-semibold text-zinc-900">{d.count.toLocaleString()}</span> {what}
            {d.truncated && " (first 5,000)"}
            {source && <span className="text-zinc-500"> · {source}</span>}
          </div>
        </div>
      </div>

      {d.preview.length > 0 && (
        <ul className="px-3 py-2 text-xs text-zinc-600">
          {d.preview.map((x) => <li key={x.key} className="truncate font-mono">{x.label}</li>)}
          {d.count > d.preview.length && <li className="text-zinc-400">… and {(d.count - d.preview.length).toLocaleString()} more</li>}
        </ul>
      )}
      {(d.unmatched_total > 0 || d.notes.length > 0) && (
        <div className="border-t border-zinc-100 px-3 py-2 text-xs text-amber-700">
          {d.unmatched_total > 0 && (
            <details>
              <summary className="cursor-pointer">{d.unmatched_total} item{d.unmatched_total === 1 ? "" : "s"} not found, left out</summary>
              <ul className="mt-1 list-disc pl-4">{d.unmatched.map((u) => <li key={u}>{u}</li>)}</ul>
            </details>
          )}
          {d.notes.map((n) => <div key={n}>{n}</div>)}
        </div>
      )}

      <div className="border-t border-zinc-100 px-3 py-2">
        {done ? (
          <div className="flex items-center justify-between gap-2">
            <span className="truncate text-zinc-700">Saved as “{done.name}”</span>
            <Link to={`/lists/${done.id}`} className="shrink-0 text-sm font-medium text-brand-700 hover:underline">Open list →</Link>
          </div>
        ) : (
          <form className="flex flex-col gap-2" onSubmit={(e) => { e.preventDefault(); if (name.trim()) create.mutate(); }}>
            <input className={inputCls} maxLength={120} value={name} onChange={(e) => setName(e.target.value)} aria-label="List name" />
            {create.error && <ErrorBox error={create.error} />}
            <div className="flex justify-end gap-2">
              <Button variant="ghost" onClick={dismiss} disabled={create.isPending}>Dismiss</Button>
              <Button type="submit" variant="primary" disabled={!name.trim() || create.isPending}>
                {create.isPending ? "Creating…" : "Create list"}
              </Button>
            </div>
          </form>
        )}
      </div>
    </div>
  );
}
