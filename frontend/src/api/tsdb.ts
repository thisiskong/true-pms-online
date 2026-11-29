// Client for the tsdb service (service/tsdb), reached through the backend's read-only /tsdb proxy.
import { ApiError, qs, readJson, type Params } from "./client";

const BASE = "/tsdb/api";

// With backend "opentsdb" (the service reading an existing OpenTSDB) only the metric names, tag keys and
// database are known: every count, size and time below is null.
export interface TsdbMetricStats {
  metric: string;
  series: number | null;
  tag_keys: string[];
  rows_24h: number | null;
  last_ts: number | null;      // ms
  last_ingest: number | null;  // ms
}

export type TsdbBackend = "clickhouse" | "postgres" | "opentsdb";

export interface TsdbStats {
  backend?: TsdbBackend;       // missing from services older than the Postgres backend
  database: string;            // ClickHouse database, Postgres schema, or OpenTSDB host:port
  version?: string | null;     // OpenTSDB version (opentsdb backend only)
  rows: number | null;
  disk_bytes: number | null;
  uncompressed_bytes: number | null;
  parts: number | null;
  days: number | null;
  first_day: string | null;    // YYYYMMDD
  last_day: string | null;
  series: number | null;
  last_ingest: number | null;
  metrics: TsdbMetricStats[];
}

export interface TsdbFilter { type: string; tagk: string; filter: string; groupBy?: boolean }

export interface TsdbSubQuery {
  metric: string;
  aggregator: string;
  downsample?: string;
  tags?: Record<string, string>;
  filters?: TsdbFilter[];
  explicitTags?: boolean;
}

export interface TsdbQuery {
  start: number | string;
  end?: number | string;
  queries: TsdbSubQuery[];
  msResolution?: boolean;
  /** Echo each sub-query in its results; `query.index` is its position in `queries`. */
  showQuery?: boolean;
}

export interface TsdbResult {
  metric: string;
  tags: Record<string, string>;
  aggregateTags: string[];
  dps: Record<string, number | null>;
  query?: TsdbSubQuery & { index: number };
}

async function call<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await fetch(`${BASE}${path}`, { cache: "no-cache", ...init });
  if (!res.ok) {
    let msg = res.status === 502 || res.status === 504 ? "tsdb service is not reachable (is it running? check TSDB_URL in backend/.env)" : res.statusText;
    try {
      const body = await res.json();
      msg = body?.error?.message ?? (typeof body.detail === "string" ? body.detail : msg);
    } catch {
      /* not JSON */
    }
    throw new ApiError(res.status, msg);
  }
  return readJson<T>(res);
}

export const tsdbApi = {
  health: () => call<{ status: string; backend?: TsdbBackend; storage?: boolean; clickhouse?: boolean; database?: string; version?: string | null }>("/health"),
  stats: () => call<TsdbStats>("/stats"),
  suggest: (p: { type: "metrics" | "tagk" | "tagv"; q?: string; metric?: string; tagk?: string; max?: number }, signal?: AbortSignal) =>
    call<string[]>(`/suggest${qs(p as Params)}`, { signal }),
  query: (body: TsdbQuery, signal?: AbortSignal) =>
    call<TsdbResult[]>("/query", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body), signal }),
};
