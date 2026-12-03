import { useState } from "react";
import { useNavigate, useSearchParams } from "react-router";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { conditionText, listsApi, type ListView } from "../../api/lists";
import { Modal } from "../Modal";
import { Button, ErrorBox, Field, inputCls } from "../ui";

const IGNORED = new Set(["page", "size", "sort", "order"]);

/** Saves the page's current filters (its URL query) as a smart device list, then opens the list. */
export function SaveAsList({ view, defaults = {} }: { view: ListView; defaults?: Record<string, string> }) {
  const [sp] = useSearchParams();
  const [open, setOpen] = useState(false);
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const navigate = useNavigate();
  const qc = useQueryClient();

  const params: Record<string, string> = { ...defaults };
  sp.forEach((v, k) => { if (!IGNORED.has(k) && v) params[k] = v; });

  const save = useMutation({
    mutationFn: () => listsApi.create({ name: name.trim(), description: description.trim(), type: "device", kind: "smart", view, params }),
    onSuccess: (l) => { qc.invalidateQueries({ queryKey: ["lists"] }); navigate(`/lists/${l.id}`); },
  });

  return (
    <>
      <Button onClick={() => setOpen(true)} title="Keep these filters as a list you can come back to">☆ Save as list</Button>
      {open && (
        <Modal title="Save as smart list" onClose={() => setOpen(false)}
          subtitle="A smart list keeps these filters and shows the devices that match each time you open it.">
          <form className="flex flex-col gap-3" onSubmit={(e) => { e.preventDefault(); if (name.trim()) save.mutate(); }}>
            <div className="rounded-lg bg-zinc-50 px-3 py-2 text-sm text-zinc-700">{conditionText({ view, params })}</div>
            <Field label="Name">
              <input autoFocus className={inputCls} maxLength={120} value={name} onChange={(e) => setName(e.target.value)} placeholder="e.g. BKK OLTs rebooting" />
            </Field>
            <Field label="Description (optional)">
              <textarea className={`${inputCls} h-auto py-1.5`} rows={2} maxLength={2000} value={description} onChange={(e) => setDescription(e.target.value)} />
            </Field>
            {save.error && <ErrorBox error={save.error} />}
            <div className="flex justify-end gap-2">
              <Button variant="ghost" onClick={() => setOpen(false)}>Cancel</Button>
              <Button type="submit" variant="primary" disabled={!name.trim() || save.isPending}>Save list</Button>
            </div>
          </form>
        </Modal>
      )}
    </>
  );
}
