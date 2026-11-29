// Fiber-score summary tile, shared by the PON port tab and the fiber tab of a device.
import { Link } from "react-router";
import { num } from "../../lib/format";
import { cx, Spinner } from "../ui";
import { BAD_SCORE, runLabel, runShort, ScoreChip } from "./score";

export type FiberPorts = { date: string; items: Record<string, { n_onu: number; n_bad: number; min_score: number | null }> };

/** Fiber-score summary for an OLT's PON ports (one daily run): bad ONUs, affected ports, worst score. */
export function FiberCard({ data, loading, details = true }: { data: FiberPorts | undefined; loading: boolean; details?: boolean }) {
  const ports = Object.values(data?.items ?? {});
  const scored = ports.reduce((a, p) => a + p.n_onu, 0);
  const bad = ports.reduce((a, p) => a + p.n_bad, 0);
  const affected = ports.filter((p) => p.n_bad > 0).length;
  const scores = ports.map((p) => p.min_score).filter((s): s is number => s != null);
  const worst = scores.length ? Math.min(...scores) : null;
  const share = scored ? (bad / scored) * 100 : 0;
  return (
    <div className="rounded-xl border border-zinc-200 bg-white px-4 py-3 shadow-sm"
      title={`ONUs scored ${BAD_SCORE} or below count as bad. Scores come from the daily fiber-score batch, not live data.`}>
      <div className="flex items-center justify-between gap-2 text-xs text-zinc-500">
        <span>Fiber score{data ? <span className="text-zinc-400" title={runLabel(data.date)}> · {runShort(data.date)}</span> : null}</span>
        {details && scored > 0 && <Link to="?tab=fiber" className="font-medium text-zinc-500 hover:text-zinc-900">Details →</Link>}
      </div>
      {loading ? (
        <div className="mt-2"><Spinner /></div>
      ) : !scored ? (
        <div className="mt-1 text-sm text-zinc-400">No fiber scores for this OLT</div>
      ) : (
        <>
          <div className="mt-0.5 flex items-baseline gap-2">
            <span className={cx("text-xl font-semibold tabular-nums", bad ? "text-red-600" : "text-zinc-900")}>{num(bad)}</span>
            <span className="text-sm text-zinc-500">bad ONU{bad === 1 ? "" : "s"}</span>
            <span className="text-sm font-medium tabular-nums text-zinc-500">{share < 1 && bad ? share.toFixed(1) : Math.round(share)}%</span>
          </div>
          <div className="mt-1.5 h-1.5 overflow-hidden rounded-full bg-zinc-100">
            <div className={cx("h-full rounded-full", share >= 20 ? "bg-red-600" : share >= 5 ? "bg-orange-500" : "bg-amber-400")}
              style={{ width: `${bad ? Math.max(share, 2) : 0}%` }} />
          </div>
          <div className="mt-1 flex items-center gap-1.5 text-[11px] text-zinc-400">
            <span>of {num(scored)} scored · {affected} of {ports.length} port{ports.length === 1 ? "" : "s"} affected · worst</span>
            <ScoreChip score={worst} />
          </div>
        </>
      )}
    </div>
  );
}
