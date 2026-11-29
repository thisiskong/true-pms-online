import type { ReactNode } from "react";

/** Label/value rows used on the device page cards. Empty values show a faint dash. */
export function KV({ items }: { items: [string, ReactNode][] }) {
  return (
    <dl className="grid grid-cols-[minmax(90px,auto)_1fr] gap-x-4 gap-y-1.5 text-sm">
      {items.map(([k, v]) => (
        <div key={k} className="contents">
          <dt className="text-zinc-500">{k}</dt>
          <dd className="min-w-0 break-words text-zinc-800">{v === null || v === undefined || v === "" ? <span className="text-zinc-300">—</span> : v}</dd>
        </div>
      ))}
    </dl>
  );
}
