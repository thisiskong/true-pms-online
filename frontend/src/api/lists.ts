import { get, send } from "./client";
import type { HealthRow, PonPort } from "./types";

/** Worklists: saved lists of devices or PON ports (backend /api/lists, stored in the pms_app database). */
export type ListType = "device" | "ponport";
export type ListKind = "fixed" | "smart";
export type ListView = "devices" | "reboots" | "unreachable";
export type ItemStatus = "open" | "working" | "done" | "ignored";

export const STATUSES: ItemStatus[] = ["open", "working", "done", "ignored"];

export interface Worklist {
  id: number;
  name: string;
  description: string;
  type: ListType;
  kind: ListKind;
  view: ListView | null;
  params: Record<string, string | number | boolean>;
  created_at: string;
  updated_at: string;
  seen_at: string | null;
  last_count: number | null;
}

export interface WorklistSummary extends Worklist {
  count: number | null;   // smart lists: members at the last open (null until opened)
  items: number;
  working: number;
  done: number;
  ignored: number;
  item_updated_at: string | null;
}

export type PonPortRow = PonPort & { device_name: string | null; device_ip: string | null };

export interface WorklistItem<D = HealthRow | PonPortRow> {
  key: string;
  data: D | null;          // null: the device or port is no longer in the database
  label: string;
  status: ItemStatus;
  note: string;
  updated_at: string | null;
  added_at: string | null;
  new: boolean;            // smart lists: not a member when the list was last marked as seen
}

export interface WorklistItems {
  list: Worklist;
  items: WorklistItem[];
  truncated: boolean;
  gone: WorklistItem[];
  excluded: WorklistItem[];
}

export const deviceKey = (id: number) => String(id);
export const ponportKey = (deviceId: number, ponport: string) => `${deviceId}/${ponport}`;

export const listsApi = {
  all: (type?: ListType) => get<WorklistSummary[]>("/lists", { type }),
  one: (id: number) => get<Worklist>(`/lists/${id}`),
  items: (id: number) => get<WorklistItems>(`/lists/${id}/items`),
  containing: (type: ListType, key: string) =>
    get<{ id: number; name: string; count: number; has: boolean }[]>("/lists/containing", { type, key }),
  create: (body: { name: string; description?: string; type: ListType; kind?: ListKind; view?: ListView; params?: Record<string, string>; keys?: string[] }) =>
    send<Worklist>("POST", "/lists", body),
  update: (id: number, body: { name?: string; description?: string; params?: Record<string, string> }) =>
    send<Worklist>("PATCH", `/lists/${id}`, body),
  remove: (id: number) => send<void>("DELETE", `/lists/${id}`),
  addItems: (id: number, keys: string[]) => send<{ changed: number }>("POST", `/lists/${id}/items`, { keys }),
  removeItems: (id: number, keys: string[]) => send<{ changed: number }>("POST", `/lists/${id}/items/remove`, { keys }),
  setItem: (id: number, key: string, patch: { status?: ItemStatus; note?: string }) =>
    send<unknown>("PATCH", `/lists/${id}/items`, { key, ...patch }),
  seen: (id: number) => send<Worklist>("POST", `/lists/${id}/seen`),
  freeze: (id: number, name: string) => send<Worklist>("POST", `/lists/${id}/freeze`, { name }),
};

const VIEW_LABEL: Record<ListView, string> = { devices: "Devices", reboots: "Reboots", unreachable: "Unreachable devices" };
const VIEW_PATH: Record<ListView, string> = { devices: "/devices", reboots: "/network/reboots", unreachable: "/network/unreachable" };

/** The page a smart list came from, with its filters, e.g. /network/reboots?since_hours=24&region=BKK. */
export function viewHref(l: Pick<Worklist, "view" | "params">): string | null {
  if (!l.view) return null;
  const sp = new URLSearchParams();
  for (const [k, v] of Object.entries(l.params)) sp.set(k, String(v));
  const s = sp.toString();
  return `${VIEW_PATH[l.view]}${s ? `?${s}` : ""}`;
}

/** "Reboots · since_hours 24 · region BKK" */
export function conditionText(l: Pick<Worklist, "view" | "params">): string {
  if (!l.view) return "";
  const parts = Object.entries(l.params).map(([k, v]) =>
    k === "since_hours" ? `last ${v} h` : k === "not_seen_for_hours" ? `no ping for ${v} h`
      : k === "include_never" ? (v ? "incl. never answered" : "excl. never answered") : `${k} ${v}`);
  return [VIEW_LABEL[l.view], ...parts].join(" · ");
}

export const TYPE_LABEL: Record<ListType, string> = { device: "Devices", ponport: "PON ports" };
