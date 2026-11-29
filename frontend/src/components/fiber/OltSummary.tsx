// Fiber-tab summary for one OLT: how many ONUs are bad (and the change since the previous run), how scores are
// spread and how sure they are, and where the faults most likely are. Clicking a fault location filters the ONU list below.
import { useQuery } from "@tanstack/react-query";
import { fiberApi, type Attribution, type FiberTree } from "../../api/fiber";
import { num } from "../../lib/format";
import { Card, cx, inputCls } from "../ui";
import { ATTRIBUTION, ATTRIBUTION_ORDER, BAD_SCORE, FiberHelpLink, runLabel, runShort, scoreTone } from "./score";

/** Bad ONUs per attribution, summed over the tree's L2 groups. */
function attributionCounts(t: FiberTree): Record<Attribution, number> {
  const c: Record<Attribution, number> = { drop: 0, l2: 0, l1: 0, device: 0, onu_hw: 0 };
  for (const p of t.items) for (const l of p.l2) for (const [k, v] of Object.entries(l.attributed)) c[k as Attribution] += v ?? 0;
  return c;
}

function pctLabel(bad: number, total: number): string {
  const p = total ? (bad / total) * 100 : 0;
  return `${p < 1 && bad ? p.toFixed(1) : Math.round(p)}%`;
}

function Delta({ now, prev, label }: { now: number; prev: number; label: string }) {
  const d = now - prev;
  const tone = d > 0 ? "bg-red-50 text-red-700 ring-red-600/20" : d < 0 ? "bg-emerald-50 text-emerald-700 ring-emerald-600/20" : "bg-zinc-50 text-zinc-500 ring-zinc-500/20";
  return (
    <span title={`${num(prev)} bad ONUs in run ${label}`}
      className={cx("inline-flex items-center rounded px-1.5 py-px text-xs font-medium tabular-nums ring-1 ring-inset", tone)}>
      {d > 0 ? `▲ ${d}` : d < 0 ? `▼ ${-d}` : "no change"} vs {label}
    </span>
  );
}

/** How much low confidence matters: share of the OLT, how many bad ONUs rest on partial data, and why. */
function LowConfLine({ t }: { t: FiberTree }) {
  const n = t.n_low_conf;
  if (!n) return null;
  const share = t.n_onu ? (n / t.n_onu) * 100 : 0;
  const pct = `${share < 1 ? share.toFixed(1) : Math.round(share)}%`;
  const causes = [
    t.n_no_rx ? `${num(t.n_no_rx)} no Rx` : null,
    t.n_low_conf_few_days ? `${num(t.n_low_conf_few_days)} seen < ${t.few_days_below} days` : null,
  ].filter(Boolean).join(" · ");
  const healthy = n - t.n_low_conf_bad;
  const title = [
    `${num(n)} of ${num(t.n_onu)} ONUs have confidence below ${t.low_conf_below}: their score rests on partial data. Drawn hollow in the lists.`,
    t.n_low_conf_bad
      ? `${num(t.n_low_conf_bad)} of the ${num(t.n_bad)} bad ONUs are among them: check their readings before dispatching a crew.`
      : `None of the ${num(t.n_bad)} bad ONUs are among them, so the bad count does not depend on an uncertain score.`,
    healthy ? `${num(healthy)} scored as not bad may hide problems.` : null,
    t.n_no_rx ? `No Rx: the score uses BIP errors and lost carrier only, so a 10 means "no errors seen", not "healthy fiber".` : null,
    t.n_low_conf_few_days ? `Seen < ${t.few_days_below} days: too few days in the run for a reliable median and trend.` : null,
  ].filter(Boolean).join("\n");
  return (
    <div className="mt-1 text-[11px] leading-4 text-amber-700" title={title}>
      <span className="font-semibold">{num(n)} low-confidence</span> ({pct})
      {" · "}<span className={cx(t.n_low_conf_bad ? "font-semibold text-red-600" : "text-zinc-500")}>{num(t.n_low_conf_bad)} of {num(t.n_bad)} bad</span>
      {causes && <span className="text-amber-600"> · {causes}</span>}
    </div>
  );
}

/** ONUs per score 0..10 as small columns; the bad range (≤ BAD_SCORE) is marked, low-confidence ONUs are the pale part. */
function ScoreSpread({ t }: { t: FiberTree }) {
  const hist = t.score_hist ?? [];
  if (!hist.length) return null;
  // Square-root heights: one bad ONU must stay visible next to 70 healthy ones. Counts are printed, so no axis is needed.
  const max = Math.sqrt(Math.max(...hist, 1));
  return (
    <div>
      <div className="mb-1 flex items-center justify-between text-xs text-zinc-500">
        <span title={`Dashed line: ${BAD_SCORE} or below is bad. Pale part of a bar: low-confidence ONUs.`}>
          Score spread{t.n_unscored ? <span className="text-zinc-400"> · {num(t.n_unscored)} not scored</span> : null}
        </span>
      </div>
      <div className="flex h-14 items-end gap-[3px]" role="img"
        aria-label={`Score spread: ${hist.map((n, s) => `${n} ONUs at ${s}`).join(", ")}`}>
        {hist.map((n, s) => {
          const low = t.score_hist_low_conf?.[s] ?? 0;
          const h = n ? Math.max((Math.sqrt(n) / max) * 100, 8) : 0;
          const tone = scoreTone(s);
          return (
            <div key={s} className="flex h-full flex-1 flex-col items-center justify-end"
              title={`Score ${s}: ${num(n)} ONU${n === 1 ? "" : "s"}${low ? ` (${low} low-confidence)` : ""}`}>
              {n > 0 && <span className={cx("mb-0.5 text-[10px] leading-none tabular-nums", s <= BAD_SCORE ? "font-semibold text-zinc-900" : "text-zinc-500")}>{num(n)}</span>}
              <div className={cx("flex w-full flex-col overflow-hidden rounded-sm", !n && "h-px bg-zinc-200")} style={n ? { height: `${h}%` } : undefined}>
                {low > 0 && <div className="w-full opacity-35" style={{ flex: low, background: tone.hex }} />}
                {n - low > 0 && <div className="w-full" style={{ flex: n - low, background: tone.hex }} />}
              </div>
            </div>
          );
        })}
      </div>
      <div className="mt-1 flex gap-[3px] text-[10px] tabular-nums text-zinc-400">
        {hist.map((_, s) => (
          <span key={s} className={cx("flex-1 text-center", s === BAD_SCORE && "border-r border-dashed border-zinc-300")}>{s}</span>
        ))}
      </div>
      <LowConfLine t={t} />
    </div>
  );
}

export function OltSummary({ deviceId, tree: t, attr, onAttr, onRun }: {
  deviceId: number; tree: FiberTree; attr: Attribution | null;
  onAttr: (a: Attribution | null) => void; onRun: (date: string) => void;
}) {
  const runs = useQuery({ queryKey: ["fiberRuns"], queryFn: fiberApi.runs, staleTime: 300_000 });
  const list = runs.data ?? [];
  const idx = list.findIndex((r) => r.date === t.date);
  const prevRun = idx >= 0 ? list[idx + 1] : undefined;
  const prev = useQuery({
    queryKey: ["fiberTree", deviceId, prevRun?.date],
    queryFn: () => fiberApi.tree(deviceId, prevRun!.date),
    enabled: !!prevRun, staleTime: 300_000, retry: false,
  });

  const counts = attributionCounts(t);
  const share = t.n_onu ? (t.n_bad / t.n_onu) * 100 : 0;
  // Segment-level suspect lists, shown next to the matching fault location.
  const suspects: Partial<Record<Attribution, string>> = {
    l2: t.n_suspect_l2 ? `${t.n_suspect_l2} suspect segment${t.n_suspect_l2 === 1 ? "" : "s"}` : undefined,
    l1: t.n_suspect_l1 ? `${t.n_suspect_l1} suspect PON${t.n_suspect_l1 === 1 ? "" : "s"}` : undefined,
    device: t.device_suspect ? "OLT on suspect list" : undefined,
  };

  return (
    <Card bodyClass="px-5 py-3">
      <div className="grid gap-x-8 gap-y-4 md:grid-cols-2 xl:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_minmax(0,1.2fr)]">
        <div>
          <div className="mb-1 flex items-center gap-2">
            <select aria-label="Fiber-score run" className={cx(inputCls, "h-7 !w-auto max-w-full py-0 text-xs")} value={t.date} onChange={(e) => onRun(e.target.value)}>
              {(list.length ? list : [{ date: t.date, window: 7 }]).map((r, i) => (
                <option key={r.date} value={r.date}>{runLabel(r.date, r.window)}{i === 0 && list.length ? " (latest)" : ""}</option>
              ))}
            </select>
            <FiberHelpLink compact />
          </div>
          <div className="flex flex-wrap items-baseline gap-x-2 gap-y-1"
            title={`ONUs scored ${BAD_SCORE} or below count as bad. Scores come from the weekly fiber-score batch, not live data.`}>
            <span className={cx("text-2xl font-semibold tabular-nums", t.n_bad ? "text-red-600" : "text-zinc-900")}>{num(t.n_bad)}</span>
            <span className="text-sm text-zinc-500">bad ONU{t.n_bad === 1 ? "" : "s"} (score ≤ {BAD_SCORE})</span>
            <span className="text-sm font-medium tabular-nums text-zinc-500">{pctLabel(t.n_bad, t.n_onu)}</span>
            {prevRun && prev.data && <Delta now={t.n_bad} prev={prev.data.n_bad} label={runShort(prevRun.date, prevRun.window)} />}
          </div>
          <div className="mt-1.5 h-1.5 overflow-hidden rounded-full bg-zinc-100">
            <div className={cx("h-full rounded-full", share >= 20 ? "bg-red-600" : share >= 5 ? "bg-orange-500" : "bg-amber-400")}
              style={{ width: `${t.n_bad ? Math.max(share, 2) : 0}%` }} />
          </div>
          <div className="mt-1 text-xs text-zinc-400">
            of {num(t.n_onu)} ONUs scored on {num(t.n_ports)} PON port{t.n_ports === 1 ? "" : "s"}
          </div>
        </div>

        <ScoreSpread t={t} />

        <div className="md:col-span-2 xl:col-span-1">
          <div className="mb-1 flex items-center justify-between text-xs text-zinc-500">
            <span>Where the faults are</span>
            {attr && <button type="button" onClick={() => onAttr(null)} className="font-medium hover:text-zinc-900">Clear filter ✕</button>}
          </div>
          <ul className="flex flex-col">
            {ATTRIBUTION_ORDER.filter((a) => counts[a] || suspects[a] || attr === a).map((a) => {
              const n = counts[a], x = ATTRIBUTION[a], s = suspects[a], on = attr === a;
              return (
                <li key={a}>
                  <button type="button" disabled={!n} onClick={() => onAttr(on ? null : a)} aria-pressed={on} title={x.hint}
                    className={cx("flex w-full items-center gap-2 rounded-md px-2 py-1 text-left text-sm",
                      on ? "bg-zinc-100" : n ? "hover:bg-zinc-50" : "cursor-default")}>
                    <span className="size-2 shrink-0 rounded-full" style={{ background: n ? x.hex : "#e4e4e7" }} />
                    <span className={cx("min-w-0 flex-1 truncate", n ? "text-zinc-800" : "text-zinc-400")}>{x.label}</span>
                    {s && <span className={cx("rounded px-1.5 py-px text-[11px] font-semibold ring-1 ring-inset",
                      a === "device" ? "bg-violet-50 text-violet-700 ring-violet-600/20" : "bg-red-50 text-red-700 ring-red-600/20")}>{s}</span>}
                    <span className={cx("w-8 text-right tabular-nums", n ? "font-semibold text-zinc-900" : "text-zinc-300")}>{n}</span>
                    <span aria-hidden className={cx("w-3 text-xs", n ? "text-zinc-400" : "invisible")}>›</span>
                  </button>
                </li>
              );
            })}
          </ul>
          {(() => {
            const none = ATTRIBUTION_ORDER.filter((a) => !counts[a] && !suspects[a] && attr !== a);
            if (!none.length) return null;
            return (
              <p className="px-2 pt-0.5 text-xs text-zinc-400">
                {none.length === ATTRIBUTION_ORDER.length ? "No bad ONUs on this OLT" : <>None at {none.map((a) => ATTRIBUTION[a].label).join(" · ")}</>}
              </p>
            );
          })()}
        </div>
      </div>
      {t.device_suspect && (
        <p className="mt-3 rounded-lg border border-violet-200 bg-violet-50 px-3 py-2 text-sm text-violet-800">
          This OLT is on the suspect list as a whole: most of its PONs are bad. Check optics batch, configuration, or site power and temperature before dispatching fiber crews.
        </p>
      )}
    </Card>
  );
}
