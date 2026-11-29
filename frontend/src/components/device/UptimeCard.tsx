import { useState, type ReactNode } from "react";
import { useQuery } from "@tanstack/react-query";
import { api } from "../../api/client";
import type { Device, RebootEvent, RebootHistory } from "../../api/types";
import { ago, fmtTime } from "../../lib/format";
import { DataTable, type Column } from "../DataTable";
import { Modal } from "../Modal";
import { Badge, Card, cx, Empty, Spinner } from "../ui";
import { KV } from "./KV";

const DAY = 86_400_000;
const STRIP_DAYS = 90;

function Tile({ label, children, tone, sub }: { label: string; children: ReactNode; tone?: "amber" | "rose"; sub?: ReactNode }) {
  return (
    <div className="min-w-0 rounded-lg bg-zinc-50 p-3">
      <div className="text-xs text-zinc-500">{label}</div>
      <div className={cx("truncate text-lg font-semibold", tone === "rose" ? "text-rose-600" : tone === "amber" ? "text-amber-600" : "text-zinc-900")}>
        {children}
      </div>
      {sub && <div className="truncate text-xs text-zinc-500">{sub}</div>}
    </div>
  );
}

function tip(e: RebootEvent): string {
  return [
    `Up again ${fmtTime(e.boot_time)}`,
    `${e.method_text}, detected ${fmtTime(e.detected_at)}`,
  ].join("\n");
}

/** One tick per reboot over the last 90 days. Days before recording started are shaded: reboots there are unknown. */
function Strip({ items, historyFrom }: { items: RebootEvent[]; historyFrom: string | null }) {
  const end = Date.now();
  const start = end - STRIP_DAYS * DAY;
  const pos = (t: number) => ((t - start) / (end - start)) * 100;
  const shown = items.filter((e) => Date.parse(e.boot_time) >= start && Date.parse(e.boot_time) <= end);
  const unknownTo = historyFrom ? Date.parse(historyFrom) : start;
  const months: { at: number; label: string }[] = [];
  const m = new Date(start);
  m.setDate(1); m.setHours(0, 0, 0, 0);
  for (m.setMonth(m.getMonth() + 1); m.getTime() < end; m.setMonth(m.getMonth() + 1)) {
    months.push({ at: pos(m.getTime()), label: m.toLocaleString("en-US", { month: "short" }) });
  }
  return (
    <div>
      <div className="relative h-7 rounded bg-zinc-50 ring-1 ring-inset ring-zinc-200">
        {unknownTo > start && (
          <div className="absolute inset-y-0 left-0 rounded-l bg-[repeating-linear-gradient(135deg,transparent,transparent_4px,rgb(228_228_231)_4px,rgb(228_228_231)_5px)]"
            style={{ width: `${Math.min(100, pos(unknownTo))}%` }} title="Before reboot history started: reboots here are unknown" />
        )}
        {months.map((mo) => <div key={mo.at} className="absolute inset-y-0 w-px bg-zinc-200" style={{ left: `${mo.at}%` }} />)}
        {!shown.length && <span className="absolute inset-0 flex items-center justify-center text-xs text-zinc-400">No reboots in the last {STRIP_DAYS} days</span>}
        {shown.map((e) => (
          <button key={e.boot_time} type="button" title={tip(e)} aria-label={`Reboot ${fmtTime(e.boot_time)}`}
            className="absolute inset-y-1 -ml-[3px] w-[6px] rounded-sm focus:outline-none focus-visible:ring-2 focus-visible:ring-brand-500"
            style={{ left: `${pos(Date.parse(e.boot_time))}%` }}>
            <span className="mx-auto block h-full w-[2px] rounded-full bg-zinc-800" />
          </button>
        ))}
      </div>
      <div className="relative mt-1 h-4 text-[11px] text-zinc-400">
        {months.map((mo) => <span key={mo.at} className="absolute -translate-x-1/2" style={{ left: `${mo.at}%` }}>{mo.label}</span>)}
        <span className="absolute right-0">today</span>
      </div>
    </div>
  );
}

const REBOOT_COLS: Column<RebootEvent>[] = [
  { key: "boot_time", header: "Up again", render: (e) => (
    <span className="whitespace-nowrap"><span className="tabular-nums">{fmtTime(e.boot_time)}</span> <span className="text-xs text-zinc-400">{ago(e.boot_time)}</span></span>
  ) },
  { key: "detected_at", header: "Detected", render: (e) => <span className="whitespace-nowrap tabular-nums text-zinc-500">{fmtTime(e.detected_at)}</span> },
  { key: "method_text", header: "Detected by", render: (e) => <span className="text-zinc-600">{e.method_text}</span> },
];

function RebootsModal({ h, deviceName, onClose }: { h: RebootHistory; deviceName: string; onClose: () => void }) {
  const since = h.history_from ? fmtTime(h.history_from).slice(0, 10) : null;
  return (
    <Modal title={`${deviceName} · reboot history`} onClose={onClose}
      subtitle={<>{h.items.length}{h.truncated ? "+" : ""} reboot{h.items.length === 1 ? "" : "s"}{since ? ` recorded since ${since}` : ""}, newest first. Earlier reboots are unknown.</>}>
      <DataTable columns={REBOOT_COLS} rows={h.items} rowKey={(e) => e.boot_time} dense empty="No reboots recorded" />
      {h.truncated && <p className="pt-2 text-xs text-zinc-400">Showing the latest {h.items.length} reboots.</p>}
    </Modal>
  );
}

function RebootHistoryLink({ h, deviceName }: { h: RebootHistory; deviceName: string }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)} className="text-xs font-medium text-brand-700 hover:underline">
        View reboot history ({h.items.length}{h.truncated ? "+" : ""}) →
      </button>
      {open && <RebootsModal h={h} deviceName={deviceName} onClose={() => setOpen(false)} />}
    </>
  );
}

function RebootSection({ h, deviceName }: { h: RebootHistory; deviceName: string }) {
  if (!h.available) return <p className="text-sm text-zinc-500">Reboot history is not available in this database.</p>;
  const since = h.history_from ? fmtTime(h.history_from).slice(0, 10) : null;
  if (!h.items.length) return <p className="text-sm text-zinc-500">No reboots recorded{since ? ` since ${since}` : ""}.</p>;
  return (
    <div className="space-y-3">
      <Strip items={h.items} historyFrom={h.history_from} />
      <RebootHistoryLink h={h} deviceName={deviceName} />
    </div>
  );
}

export function UptimeCard({ d }: { d: Device }) {
  const u = d.uptime;
  const q = useQuery({ queryKey: ["reboots", d.id], queryFn: () => api.deviceReboots(d.id) });
  const h = q.data;
  const hasEvents = !!h?.items.length;

  if (!u && !q.isPending && !hasEvents) {
    return <Card title="Uptime & reboots"><Empty>No uptime polling data for this device's IP.</Empty></Card>;
  }

  // The poller's own "last reboot" is sometimes empty while the history has one: fall back to the newest event.
  const lastReboot = u?.last_reboot_at ?? h?.items[0]?.boot_time ?? null;
  const fromHistory = !u?.last_reboot_at && !!lastReboot;
  const rebootRecent = lastReboot ? Date.now() - Date.parse(lastReboot) < DAY : false;
  const pingAgeH = u?.last_ping_success_at ? (Date.now() - Date.parse(u.last_ping_success_at)) / 3_600_000 : Infinity;
  const flagTone = h?.flag === "boot_loop" ? "rose" : h?.flag === "frequent" ? "amber" : undefined;

  return (
    <Card title="Uptime & reboots" actions={u && <span className="text-xs text-zinc-400" title={fmtTime(u.polled_at)}>polled {ago(u.polled_at)}</span>}>
      <div className="mb-4 grid grid-cols-3 gap-2">
        <Tile label="Uptime" tone={rebootRecent ? "amber" : undefined}>{u?.uptime_text ?? "—"}</Tile>
        {/* The count matches the 90-day strip below; the badge is about recent trouble, so it looks at 30 days. */}
        <Tile label={`Reboots · ${STRIP_DAYS} d`} tone={flagTone}
          sub={h?.available && `${h.counts["30d"]} in last 30 d`}>
          {h ? (
            <span className="flex items-baseline gap-1.5" title={h.flag === "boot_loop"
              ? `${h.max_in_24h_30d} reboots within 24 hours in the last 30 days`
              : h.flag === "frequent" ? "3 or more reboots in the last 30 days" : undefined}>
              {h.available ? h.counts["90d"] : "—"}
              {h.flag && <Badge tone={flagTone}>{h.flag === "boot_loop" ? "boot loop" : "frequent"}</Badge>}
            </span>
          ) : q.isPending ? <Spinner className="size-4" /> : "—"}
        </Tile>
        <Tile label="Last ping RTT">{u?.last_ping_rtt_ms != null ? `${u.last_ping_rtt_ms.toFixed(1)} ms` : "—"}</Tile>
      </div>

      <div className="mb-4">
        <div className="mb-1.5 flex items-baseline justify-between text-xs">
          <span className="font-medium text-zinc-600">Reboots · last {STRIP_DAYS} days</span>
          {h?.history_from && <span className="text-zinc-400">history since {fmtTime(h.history_from).slice(0, 10)}</span>}
        </div>
        {q.isPending ? <div className="flex justify-center py-4"><Spinner /></div>
          : q.error ? <p className="text-sm text-rose-600">Could not load reboot history.</p>
          : h && <RebootSection h={h} deviceName={d.name ?? `Device ${d.id}`} />}
      </div>

      <KV items={[
        ["Last reboot", lastReboot && (
          <span title={fromHistory ? "The poller has no last reboot for this IP; this is the newest reboot in the history" : undefined}>
            {fmtTime(lastReboot)} <span className="text-zinc-400">({ago(lastReboot)}{fromHistory ? ", from history" : ""})</span>
          </span>
        )],
        ["Last ping OK", u?.last_ping_success_at && (
          <span className={cx(pingAgeH > 24 && "font-medium text-rose-600")}>{fmtTime(u.last_ping_success_at)} <span className="text-zinc-400">({ago(u.last_ping_success_at)})</span></span>
        )],
        ["Poll method", u?.poll_method],
      ]} />
    </Card>
  );
}
