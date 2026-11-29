import type {
  AccessLookup, ChatModels, Device, DeviceRow, Facets, FleetOverview, HealthRow, Kpis, Interface, InterfaceSummary, IntfChange, McpKey, Me, Meta, UserPrefs, Neighbor, Onu, Page, PonPort, RebootHistory, UnstableRow, FleetInterface, IntfFacets, BoardRow, BoardFacets,
} from "./types";

export class ApiError extends Error {
  constructor(public status: number, message: string) {
    super(message);
  }
}

export type Params = Record<string, string | number | boolean | null | undefined>;

export function qs(params: Params): string {
  const sp = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v !== undefined && v !== null && v !== "") sp.set(k, String(v));
  }
  const s = sp.toString();
  return s ? `?${s}` : "";
}

export async function get<T>(path: string, params: Params = {}, signal?: AbortSignal): Promise<T> {
  return request<T>(`/api${path}${qs(params)}`, { signal });
}

/** POST/PATCH/DELETE with a JSON body; same error handling as get(). */
export function send<T>(method: "POST" | "PATCH" | "DELETE", path: string, body?: unknown): Promise<T> {
  return request<T>(`/api${path}`, {
    method,
    headers: body === undefined ? undefined : { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
}

async function request<T>(url: string, init: RequestInit): Promise<T> {
  // no-cache: always check with the server, never answer from a copy the browser kept (API data is live).
  const res = await fetch(url, { cache: "no-cache", ...init });
  if (!res.ok) {
    let msg = res.statusText;
    try {
      const body = await res.json();
      msg = typeof body.detail === "string" ? body.detail : JSON.stringify(body.detail ?? body);
    } catch {
      /* not JSON */
    }
    throw new ApiError(res.status, msg);
  }
  if (res.status === 204) return undefined as T;
  return readJson<T>(res);
}

/** Parse a successful response. A cut-off or non-JSON body (the backend restarting mid-reply, or a proxy page) gets a
 * readable error instead of the browser's own parse message (Safari: "The string did not match the expected pattern"). */
export async function readJson<T>(res: Response): Promise<T> {
  const text = await res.text();
  try {
    return JSON.parse(text) as T;
  } catch {
    throw new ApiError(502, text.trim()
      ? "The server sent an unreadable response. Try again in a moment."
      : "The server sent an empty response (it may have been restarting). Try again in a moment.");
  }
}

export const api = {
  devices: (p: Params, signal?: AbortSignal) => get<Page<DeviceRow>>("/devices", p, signal),
  facets: (p: Params = {}, signal?: AbortSignal) => get<Facets>("/devices/facets", p, signal),
  device: (id: number) => get<Device>(`/devices/${id}`),
  interfaceSummary: (id: number) => get<InterfaceSummary>(`/devices/${id}/interfaces/summary`),
  interfaces: (id: number, p: Params, signal?: AbortSignal) => get<Page<Interface>>(`/devices/${id}/interfaces`, p, signal),
  ponports: (id: number) => get<{ items: PonPort[]; truncated: boolean }>(`/devices/${id}/ponports`),
  onus: (id: number, ponport: string) => get<{ items: Onu[]; truncated: boolean }>(`/devices/${id}/ponports/onus`, { ponport }),
  ponportRevs: (id: number, ponportId: string) =>
    get<{ items: IntfChange[]; truncated: boolean }>(`/devices/${id}/ponports/revisions`, { ponport_id: ponportId }),
  deviceReboots: (id: number) => get<RebootHistory>(`/devices/${id}/reboots`),
  changes: (id: number, p: Params = {}) => get<{ items: IntfChange[]; truncated: boolean }>(`/devices/${id}/changes`, p),
  neighbors: (id: number) => get<{ items: Neighbor[]; truncated: boolean }>(`/devices/${id}/neighbors`),
  overview: () => get<FleetOverview>("/stats/overview"),
  kpis: (p: Params = {}, signal?: AbortSignal) => get<Kpis>("/stats/kpis", p, signal),
  meta: () => get<Meta>("/meta"),
  me: () => get<Me>("/me"),
  updateMe: (patch: { name?: string; email?: string }) => send<Me>("PATCH", "/me", patch),
  updatePrefs: (patch: Partial<UserPrefs>) => send<UserPrefs>("PATCH", "/me/prefs", patch),
  createMcpKey: (name: string) => send<McpKey & { key: string }>("POST", "/me/mcp-keys", { name }),
  revokeMcpKey: (id: string) => send<void>("DELETE", `/me/mcp-keys/${encodeURIComponent(id)}`),
  access: (accessid: string) => get<AccessLookup>(`/access/${encodeURIComponent(accessid)}`),
  reboots: (p: Params, signal?: AbortSignal) => get<Page<HealthRow>>("/network/reboots", p, signal),
  unreachable: (p: Params, signal?: AbortSignal) => get<Page<HealthRow>>("/network/unreachable", p, signal),
  fleetInterfaces: (p: Params, signal?: AbortSignal) => get<Page<FleetInterface>>("/interfaces", p, signal),
  boards: (p: Params, signal?: AbortSignal) => get<Page<BoardRow>>("/boards", p, signal),
  boardFacets: () => get<BoardFacets>("/boards/facets"),
  intfFacets: () => get<IntfFacets>("/interfaces/facets"),
  unstable: (p: Params, signal?: AbortSignal) => get<Page<UnstableRow>>("/network/unstable", p, signal),
  chatModels: () => get<ChatModels>("/chat/models"),
  exportUrl: (p: Params) => `/api/devices/export.csv${qs(p)}`,
};
