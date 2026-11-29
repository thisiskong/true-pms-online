import { useEffect, useState, type FormEvent, type ReactNode } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import { api } from "../api/client";
import type { McpKey, Me } from "../api/types";
import { initials } from "../components/ProfileButton";
import { runLabel } from "../components/fiber/score";
import { Button, Card, cx, ErrorBox, inputCls, Spinner } from "../components/ui";
import { fmtTime } from "../lib/format";
import { ME_KEY, START_PAGES, useMe, usePref } from "../lib/prefs";
import { queryClient } from "../lib/queryClient";

const day = (iso: string | null | undefined) => (iso ? iso.slice(0, 10) : "—");

/** Where Claude reaches the MCP server: the backend itself (in dev it is on :8000, behind Vite on :5173). */
function mcpUrl(): string {
  const { protocol, hostname, port, origin } = window.location;
  return port === "5173" ? `${protocol}//${hostname}:8000/mcp` : `${origin}/mcp`;
}

const addCommand = (key: string) => `claude mcp add --transport http pms ${mcpUrl()} --header "Authorization: Bearer ${key}"`;

function CopyButton({ text, label = "Copy" }: { text: string; label?: string }) {
  const [done, setDone] = useState(false);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text);
      setDone(true);
      window.setTimeout(() => setDone(false), 1500);
    } catch {
      /* clipboard blocked (plain http from another PC): the text is selectable */
    }
  };
  return <Button onClick={copy} className="shrink-0">{done ? "Copied" : label}</Button>;
}

function Code({ children }: { children: string }) {
  return (
    <code className="block min-w-0 flex-1 select-all whitespace-pre-wrap break-all rounded-md bg-zinc-100 px-2 py-1.5 font-mono text-xs text-zinc-800">
      {children}
    </code>
  );
}

function Field({ label, hint, children }: { label: string; hint?: string; children: ReactNode }) {
  return (
    <label className="grid gap-1 text-sm sm:grid-cols-[160px_1fr] sm:items-center sm:gap-4">
      <span className="text-zinc-600">{label}</span>
      <span>
        {children}
        {hint && <span className="mt-1 block text-xs text-zinc-400">{hint}</span>}
      </span>
    </label>
  );
}

function ProfileCard({ me }: { me: Me }) {
  const [name, setName] = useState(me.name);
  const [email, setEmail] = useState(me.email ?? "");
  useEffect(() => { setName(me.name); setEmail(me.email ?? ""); }, [me.name, me.email]);
  const save = useMutation({
    mutationFn: () => api.updateMe({ name: name.trim(), email: email.trim() }),
    onSuccess: (data) => queryClient.setQueryData(ME_KEY, data),
  });
  const dirty = name.trim() !== me.name || email.trim() !== (me.email ?? "");
  const submit = (e: FormEvent) => { e.preventDefault(); if (dirty && name.trim()) save.mutate(); };
  return (
    <Card title="Profile">
      <form onSubmit={submit} className="space-y-3">
        <div className="mb-4 flex items-center gap-3">
          <span className="grid size-12 shrink-0 place-items-center rounded-full bg-zinc-900 text-base font-semibold text-white">{initials(me.name)}</span>
          <div className="min-w-0">
            <div className="truncate text-base font-semibold text-zinc-900">{me.name}</div>
            <div className="text-xs text-zinc-500">
              {me.authenticated ? me.email : <>Not signed in: sign-in is not set up yet, so everyone uses this profile. User id <span className="font-mono">{me.id}</span>.</>}
            </div>
          </div>
        </div>
        <Field label="Display name">
          <input className={inputCls} value={name} maxLength={80} onChange={(e) => setName(e.target.value)} required />
        </Field>
        <Field label="Email">
          <input className={inputCls} type="email" value={email} maxLength={200} onChange={(e) => setEmail(e.target.value)} placeholder="optional" />
        </Field>
        <div className="flex items-center justify-end gap-3">
          {save.isError && <span className="text-xs text-rose-600">{(save.error as Error).message}</span>}
          {save.isSuccess && !dirty && <span className="text-xs text-emerald-600">Saved</span>}
          <Button type="submit" variant="primary" disabled={!dirty || !name.trim() || save.isPending}>Save</Button>
        </div>
      </form>
    </Card>
  );
}

function PreferencesCard() {
  const [model, setModel] = usePref("chatModel");
  const [start, setStart] = usePref("startPage");
  const [treeSort, setTreeSort] = usePref("fiberTreeSort");
  const models = useQuery({ queryKey: ["chat-models"], queryFn: api.chatModels, staleTime: 10 * 60_000 });
  const list = models.data?.models ?? [];
  const def = list.find((m) => m.id === models.data?.default);
  return (
    <Card title="Preferences" actions={<span className="text-xs text-zinc-400">Saved to your profile as you change them</span>}>
      <div className="space-y-3">
        <Field label="AI model" hint="Also changes the model picker in the assistant.">
          <select className={inputCls} value={model && list.some((m) => m.id === model) ? model : ""}
            onChange={(e) => setModel(e.target.value || null)} disabled={list.length < 2}>
            <option value="">Default{def ? ` (${def.name})` : ""}</option>
            {list.filter((m) => m.id !== models.data?.default).map((m) => <option key={m.id} value={m.id}>{m.name}</option>)}
          </select>
        </Field>
        <Field label="Start page" hint="Where the app opens.">
          <select className={inputCls} value={start} onChange={(e) => setStart(e.target.value)}>
            {START_PAGES.map((p) => <option key={p.to} value={p.to}>{p.label}</option>)}
          </select>
        </Field>
        <Field label="ODN tree order" hint="Default order on a device's Fiber tab. A link can still choose its own.">
          <select className={inputCls} value={treeSort} onChange={(e) => setTreeSort(e.target.value as "worst" | "port")}>
            <option value="worst">Worst first</option>
            <option value="port">By PON port</option>
          </select>
        </Field>
      </div>
    </Card>
  );
}

function NewKeyResult({ k, onDone }: { k: McpKey & { key: string }; onDone: () => void }) {
  return (
    <div className="space-y-2 rounded-lg border border-emerald-200 bg-emerald-50/60 p-3">
      <div className="text-sm font-semibold text-emerald-900">Key "{k.name}" created</div>
      <p className="text-xs font-medium text-amber-800">Copy it now. You won't be able to see this key again.</p>
      <div className="flex items-start gap-2"><Code>{k.key}</Code><CopyButton text={k.key} /></div>
      <p className="pt-1 text-xs text-zinc-600">Add it to Claude Code:</p>
      <div className="flex items-start gap-2"><Code>{addCommand(k.key)}</Code><CopyButton text={addCommand(k.key)} /></div>
      <div className="flex justify-end pt-1"><Button onClick={onDone}>Done</Button></div>
    </div>
  );
}

function KeyRow({ k }: { k: McpKey }) {
  const [confirm, setConfirm] = useState(false);
  const revoke = useMutation({
    mutationFn: () => api.revokeMcpKey(k.id),
    onSuccess: () => queryClient.setQueryData<Me>(ME_KEY, (me) => me && { ...me, mcp_keys: me.mcp_keys.filter((x) => x.id !== k.id) }),
  });
  return (
    <tr className="border-t border-zinc-100">
      <td className="py-2 pr-3 font-medium text-zinc-900">{k.name}</td>
      <td className="py-2 pr-3 font-mono text-xs text-zinc-500">{k.prefix}…</td>
      <td className="whitespace-nowrap py-2 pr-3 tabular-nums text-zinc-600">{fmtTime(k.created)}</td>
      <td className="whitespace-nowrap py-2 pr-3 tabular-nums text-zinc-600">{k.last_used ? fmtTime(k.last_used) : <span className="text-zinc-400">never</span>}</td>
      <td className="py-2 text-right">
        {revoke.isError && <span className="mr-2 text-xs text-rose-600">{(revoke.error as Error).message}</span>}
        {confirm ? (
          <span className="inline-flex items-center gap-1.5">
            <span className="text-xs text-zinc-600">Revoke? Claude stops working with it.</span>
            <button type="button" onClick={() => revoke.mutate()} disabled={revoke.isPending}
              className="rounded-md bg-rose-600 px-2 py-1 text-xs font-medium text-white hover:bg-rose-700 disabled:opacity-50">Revoke</button>
            <button type="button" onClick={() => setConfirm(false)} className="rounded-md px-2 py-1 text-xs text-zinc-600 hover:bg-zinc-100">Cancel</button>
          </span>
        ) : (
          <button type="button" onClick={() => setConfirm(true)} className="rounded-md px-2 py-1 text-xs font-medium text-rose-700 hover:bg-rose-50">Revoke</button>
        )}
      </td>
    </tr>
  );
}

function McpKeysCard({ me }: { me: Me }) {
  const [name, setName] = useState("");
  const [created, setCreated] = useState<(McpKey & { key: string }) | null>(null);
  const create = useMutation({
    mutationFn: () => api.createMcpKey(name.trim()),
    onSuccess: (k) => {
      setCreated(k);
      setName("");
      const { key: _secret, ...listed } = k;  // never keep the secret in the cached profile
      queryClient.setQueryData<Me>(ME_KEY, (m) => m && { ...m, mcp_keys: [...m.mcp_keys, listed] });
      queryClient.invalidateQueries({ queryKey: ["meta"] });  // the MCP endpoint may have just been switched on
    },
  });
  const full = me.mcp_keys.length >= me.max_keys;
  const submit = (e: FormEvent) => { e.preventDefault(); if (name.trim()) create.mutate(); };
  return (
    <Card title="MCP API keys" actions={<span className="text-xs text-zinc-400">{me.mcp_keys.length} / {me.max_keys}</span>}>
      <p className="mb-3 text-sm text-zinc-600">
        Keys let Claude Code, Claude Desktop or another MCP client use this app's read-only tools as you. Give each client its own key so you can revoke one without the others.
      </p>
      {created ? <NewKeyResult k={created} onDone={() => setCreated(null)} /> : (
        <form onSubmit={submit} className="flex flex-wrap items-center gap-2">
          <input className={cx(inputCls, "w-auto min-w-0 flex-1")} value={name} maxLength={60} onChange={(e) => setName(e.target.value)}
            placeholder='Key name, e.g. "Laptop Claude Code"' disabled={full} aria-label="New key name" />
          <Button type="submit" variant="primary" disabled={!name.trim() || full || create.isPending}>Generate key</Button>
          {full && <span className="w-full text-xs text-zinc-500">You have the maximum of {me.max_keys} keys. Revoke one to create another.</span>}
          {create.isError && <span className="w-full text-xs text-rose-600">{(create.error as Error).message}</span>}
        </form>
      )}
      {me.mcp_keys.length > 0 ? (
        <div className="mt-4 overflow-x-auto">
          <table className="w-full text-sm">
            <thead>
              <tr className="text-left text-xs font-medium text-zinc-500">
                <th className="pb-1.5 pr-3 font-medium">Name</th><th className="pb-1.5 pr-3 font-medium">Key</th>
                <th className="pb-1.5 pr-3 font-medium">Created</th><th className="pb-1.5 pr-3 font-medium">Last used</th><th />
              </tr>
            </thead>
            <tbody>{me.mcp_keys.map((k) => <KeyRow key={k.id} k={k} />)}</tbody>
          </table>
        </div>
      ) : !created && <p className="mt-4 text-sm text-zinc-400">No keys yet.</p>}
    </Card>
  );
}

function ConnectCard() {
  const url = mcpUrl();
  return (
    <Card title="Connect Claude">
      <div className="space-y-2 text-sm text-zinc-600">
        <p>MCP server address:</p>
        <div className="flex items-start gap-2"><Code>{url}</Code><CopyButton text={url} /></div>
        <p className="pt-1">Claude Code:</p>
        <Code>{addCommand("<your key>")}</Code>
        <p className="pt-1">Claude Desktop or another client: add a remote (HTTP) MCP server with this address and the header <span className="font-mono text-xs">Authorization: Bearer &lt;your key&gt;</span>.</p>
        <p className="text-xs text-zinc-400">In development the backend only accepts connections from this PC, so the address works here only.</p>
      </div>
    </Card>
  );
}

function AboutCard() {
  const meta = useQuery({ queryKey: ["meta"], queryFn: api.meta, staleTime: Infinity });
  const m = meta.data;
  const rows: [string, ReactNode][] = [
    ["Version", m?.version ?? "—"],
    ["Fiber scores", m?.fiber_latest_run ? `${runLabel(m.fiber_latest_run)} (${m.fiber_runs} runs)` : "no runs"],
    ["Trouble tickets", `${day(m?.tickets_from)} – ${day(m?.tickets_to)}`],
    ["Assistant", m ? (m.chat_configured ? <span className="font-mono text-xs">{m.chat_model}</span> : <span className="text-amber-700">not configured</span>) : "—"],
    ["MCP endpoint", m ? (m.mcp_enabled ? "on" : <span className="text-amber-700">off: no keys or MCP_TOKENS</span>) : "—"],
  ];
  return (
    <Card title="About">
      <dl className="grid grid-cols-[130px_1fr] gap-x-4 gap-y-2 text-sm">
        {rows.map(([k, v]) => (
          <div key={k} className="contents">
            <dt className="text-zinc-500">{k}</dt>
            <dd className="min-w-0 break-words text-zinc-900">{v}</dd>
          </div>
        ))}
      </dl>
    </Card>
  );
}

export function ProfilePage() {
  const me = useMe();
  return (
    <div className="mx-auto max-w-5xl space-y-4 p-4 sm:p-6">
      <div>
        <h1 className="text-lg font-semibold tracking-tight text-zinc-900">Profile & settings</h1>
        <p className="text-sm text-zinc-500">Your details, preferences and MCP API keys.</p>
      </div>
      {me.isPending && <div className="flex justify-center py-12"><Spinner /></div>}
      {me.error && <ErrorBox error={me.error} />}
      {me.data && (
        <div className="grid gap-4 lg:grid-cols-2">
          <div className="space-y-4">
            <ProfileCard me={me.data} />
            <PreferencesCard />
          </div>
          <div className="space-y-4">
            <McpKeysCard me={me.data} />
            <ConnectCard />
            <AboutCard />
          </div>
        </div>
      )}
    </div>
  );
}
