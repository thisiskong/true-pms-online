// Fiber-score results (ml/fiber batch pipeline), served by backend/app/api/fiber.py.
import { get, qs, type Params } from "./client";

export type Level = "device" | "l1" | "l2";
export type Attribution = "drop" | "l2" | "l1" | "device" | "onu_hw";

export interface FiberRun {
  date: string;
  window: number;
  days: number;
  mean_conf: number;
  bad_onus: number;
}

export interface FiberSummary {
  date: string;
  window: number;
  days: string[];
  odn_date: string | null;
  onus: number;
  unscored_onus: number;
  mean_conf: number;
  histogram: Record<string, number>;
  bad_threshold: number;
  bad_onus: number;
  global_bad_rate: number;
  attributed: Partial<Record<Attribution, number>>;
  suspects: Partial<Record<Level, number>>;
  model: {
    model_date: string | null;
    holdout_mae_db: number | null;
    trained_mae_db: number | null;
    baseline_mae_db: number | null;
    mae_drift_db: number | null;
    feature_importance_gain: Record<string, number> | null;
    train_onus: number | null;
    holdout_onus: number | null;
  };
  inventory: { no_odn?: number; topology_mismatch?: number; l2_multi_device?: number; range_mismatch?: number };
  prev: { date: string; window: number; days: number; bad_onus: number; onus: number; suspects: Partial<Record<Level, number>> } | null;
  /** With a scope (worklist / region / province / vendor): the whole-network figures; the fields above are the scope's. */
  network: Pick<FiberSummary, "onus" | "bad_onus" | "global_bad_rate" | "mean_conf" | "unscored_onus" | "suspects" | "attributed"> | null;
  scope: FiberScope | null;
  /** OLTs per value, within the worklist and the other two filters. */
  facets: Record<ScopeFacet, FacetValue[]>;
}

export type ScopeFacet = "region" | "province" | "vendor";

export interface FiberScope {
  /** OLTs in scope. */
  olts: number;
  filters: Partial<Record<ScopeFacet, string>>;
  list?: { id: number; name: string; type: "device" | "ponport"; kind: "fixed" | "smart"; members: number; with_fiber: number };
}

export interface Suspect {
  device: string;
  device_id: number | null;
  l1name?: string;
  l2name?: string;
  vendor: string | null;
  model: string | null;
  region: string | null;
  province: string | null;
  sitename: string | null;
  n_onu: number;
  n_bad: number;
  n_l1?: number;
  n_l2?: number;
  n_bad_l2?: number;
  n_suspect_l1?: number;
  n_sibling_l1?: number;
  n_sibling_l2?: number;
  med_rx: number | null;
  med_excess_loss: number | null;
  med_peer_delta: number | null;
  bad_share: number;
  bad_rate_shrunk: number;
  p_value: number;
  impact: number;
  /** Worklist keys this row stands for: the OLT (device level) or its PON port(s) (L1, L2). */
  list_keys?: string[];
}

export interface FacetValue {
  value: string;
  count: number;
}

export interface SuspectPage {
  date: string;
  level: Level;
  items: Suspect[];
  page: number;
  size: number;
  total: number;
  facets: Record<"region" | "province" | "vendor", FacetValue[]>;
  list_type: "device" | "ponport";
}

export interface TreeL2 {
  l2name: string | null;
  n_onu: number;
  n_bad: number;
  min_score: number | null;
  med_rx: number | null;
  med_excess_loss: number | null;
  med_peer_delta: number | null;
  suspect: boolean;
  attributed: Partial<Record<Attribution, number>>;
}

export interface TreePort {
  ponport: string;
  l1name: string | null;
  n_onu: number;
  n_bad: number;
  min_score: number | null;
  med_rx: number | null;
  med_excess_loss: number | null;
  suspect: boolean;
  l2: TreeL2[];
}

export interface FiberTree {
  date: string;
  device: string;
  device_id: number;
  device_suspect: boolean;
  n_onu: number;
  n_bad: number;
  n_ports: number;
  n_suspect_l1: number;
  n_suspect_l2: number;
  /** ONUs per score 0..10 over the whole OLT, and how many of those are low-confidence (conf < low_conf_below). */
  score_hist: number[];
  score_hist_low_conf: number[];
  n_low_conf: number;
  n_unscored: number;
  /** Scored ONUs with no Rx reading in the window: their score rests on BIP errors (and lost carrier) only. */
  n_no_rx: number;
  /** Low-confidence ONUs that are also bad: bad ONUs whose score rests on partial data. */
  n_low_conf_bad: number;
  /** Low-confidence ONUs seen on fewer than few_days_below days of the run. */
  n_low_conf_few_days: number;
  few_days_below: number;
  low_conf_below: number;
  items: TreePort[];
  truncated: boolean;
}

export interface OnuScoreRow {
  ponport: string;
  ontid: string;
  l1name: string | null;
  l2name: string | null;
  vendor: string | null;
  score: number | null;
  conf: number | null;
  rx_med: number | null;
  expected_rx: number | null;
  excess_loss: number | null;
  peer_delta_l2: number | null;
  peer_delta_l1: number | null;
  bip_days: number | null;
  days_obs: number | null;
  hw_flag: boolean | null;
  bad: boolean | null;
  attributed_to: Attribution | null;
  /** OLT-measured distance to the ONU, metres (null: no reading; the 0 some vendors report is returned as null). */
  ranging: number | null;
  /** L1+L2 length estimated from earlier ranging readings (km), and whether ranging disagrees with it by > 2 km. */
  len_km: number | null;
  range_mismatch: boolean | null;
  // ONU hardware readings (window median, days outside the hw_ok range); absent in runs before 2026-11-25.
  hw_days?: number | null;
  tx_med?: number | null; voltage_med?: number | null; temp_med?: number | null; current_med?: number | null;
  hw_tx_days?: number | null; hw_voltage_days?: number | null; hw_temp_days?: number | null; hw_current_days?: number | null;
}

export interface BadOnuRow extends OnuScoreRow {
  device: string;
  device_id: number | null;
  province: string | null;
  region: string | null;
}

export interface OnuScore extends OnuScoreRow {
  device: string;
  model: string | null;
  moduleclass: string | null;
  s_power: number | null;
  s_excess: number | null;
  s_error: number | null;
  s_stability: number | null;
  rx_p10: number | null;
  rx_sd: number | null;
  rx_slope: number | null;
  rx_margin: number | null;
  overload: boolean | null;
  peer_n_l2: number | null;
  bip_obs: number | null;
  bip_log_mean: number | null;
  lc_days: number | null;
  lc_mean: number | null;
  split_db: number | null;
  splitratio: number | null;
  l1ratio: number | null;
  l2ratio: number | null;
  dq_no_odn: boolean | null;
  dq_topo_mismatch: boolean | null;
  dq_l2_multi_device: boolean | null;
}

export interface OnuHistoryDay {
  date: string;
  rx: number | null;
  bip_in: number | null;
  lostcarrier: number | null;
  hw_flag: boolean | null;
  // ONU hardware readings (clean_onu); null when the ONU did not report them that day.
  tx?: number | null;
  voltage?: number | null;
  temp?: number | null;
  current?: number | null;
  // RADIUS session-termination causes besides lostcarrier. null = no RADIUS record that day (not 0).
  sesstimeout?: number | null;
  userrequest?: number | null;
  idletimeout?: number | null;
  nasrequest?: number | null;
  adminreset?: number | null;
  porterror?: number | null;
}

export interface OnuDetail {
  date: string;
  device_id: number;
  onu: OnuScore;
  history: OnuHistoryDay[];
  model_mae_db: number | null;
  window: number;
}

export const fiberApi = {
  runs: () => get<FiberRun[]>("/fiber/runs"),
  summary: (p: Params) => get<FiberSummary>("/fiber/summary", p),
  suspectKeys: (p: Params) =>
    get<{ date: string; level: Level; type: "device" | "ponport"; rows: number; rows_without_keys: number; keys: string[]; truncated: boolean }>("/fiber/suspects/keys", p),
  suspects: (p: Params, signal?: AbortSignal) => get<SuspectPage>("/fiber/suspects", p, signal),
  suspectsCsvUrl: (p: Params) => `/api/fiber/suspects.csv${qs(p)}`,
  tree: (deviceId: number, date?: string) => get<FiberTree>(`/fiber/devices/${deviceId}/tree`, { date }),
  onus: (deviceId: number, p: Params, signal?: AbortSignal) =>
    get<{ date: string; items: OnuScoreRow[]; page: number; size: number; total: number }>(`/fiber/devices/${deviceId}/onus`, p, signal),
  badOnus: (p: Params, signal?: AbortSignal) =>
    get<{ date: string; attributed_to: Attribution; items: BadOnuRow[]; page: number; size: number; total: number }>("/fiber/onus", p, signal),
  ponports: (deviceId: number) =>
    get<{ date: string; items: Record<string, { n_onu: number; n_bad: number; min_score: number | null }> }>(`/fiber/devices/${deviceId}/ponports`),
  onu: (deviceId: number, ponport: string, ontid: string, date?: string) =>
    get<OnuDetail>(`/fiber/devices/${deviceId}/onu`, { ponport, ontid, date }),
};
