"""Reboot history per device (device_reboot_event, written by service/uptime, joined to device on ip).

The poller sometimes records one reboot many times: a Nokia device re-reported the same boot time on every poll for
weeks, the SNMP path can write the same reboot twice in one run with boot times a fraction of a second apart, and
Altiplano can refine a boot time by a minute or two on the next poll. So boot times within MERGE_WITHIN of the first
one in a group count as one reboot. boot_time is when the device came up;
detected_at can be much later (days for Altiplano, months when the poller caught up after a gap), so windows and
ordering use boot_time.
"""
from datetime import datetime, timedelta

import asyncpg

from app import db
from app.cache import ttl_cache
from app.queries.models import RebootEvent, RebootHistory, bkk, human_duration, now_bkk_naive, rec

MAX_EVENTS = 500
WINDOWS = {"24h": timedelta(hours=24), "7d": timedelta(days=7), "30d": timedelta(days=30), "90d": timedelta(days=90)}
FREQUENT_30D = 3   # reboots in 30 days that make a device "frequent"
LOOP_24H = 3       # reboots inside any 24 hours (within the last 30 days) that make it a "boot loop"
MERGE_WITHIN = timedelta(minutes=5)   # a device cannot come up, fail and come up again faster than this

METHOD_TEXT = {
  "engine_boots": "SNMP boot counter",
  "boot_datetime": "Altiplano boot time",
  "sys_uptime": "sysUpTime reset",
  "gap_inferred": "Inferred from a polling gap",
}

# Exact repeats are dropped in SQL (one device has thousands); near repeats are merged in merge_repeats().
_EVENTS_SQL = """
SELECT DISTINCT ON (boot_time) boot_time, detected_at, detection_method, is_suspected
FROM device_reboot_event WHERE ip = $1 AND boot_time IS NOT NULL
ORDER BY boot_time, detected_at"""


@ttl_cache(3600)
async def history_from() -> datetime | None:
  """Oldest detection in the table: reboots before it are unknown, not absent."""
  return bkk(await db.fetchval("SELECT min(detected_at) FROM device_reboot_event"))


def _max_in_window(times: list[datetime], width: timedelta) -> int:
  """Most boots inside any window of this width (times sorted ascending)."""
  best, lo = 0, 0
  for hi, t in enumerate(times):
    while t - times[lo] > width:
      lo += 1
    best = max(best, hi - lo + 1)
  return best


def merge_repeats(rows: list[dict]) -> list[dict]:
  """rows sorted by boot_time ascending -> one row per reboot, with "ran" filled in.

  A group is every boot time within MERGE_WITHIN of the group's first. It is shown with its latest boot time (Altiplano
  refines the time on later polls, and the poller's own last_reboot_at keeps the latest) and its earliest detection.
  """
  groups: list[tuple[datetime, dict]] = []   # (group start, representative row)
  for r in rows:
    if groups and r["boot_time"] - groups[-1][0] <= MERGE_WITHIN:
      rep = groups[-1][1]
      rep.update(boot_time=r["boot_time"], detection_method=r["detection_method"],
                 detected_at=min(rep["detected_at"], r["detected_at"]))
      continue
    groups.append((r["boot_time"], dict(r)))
  out: list[dict] = []
  for _, rep in groups:
    rep["ran"] = rep["boot_time"] - out[-1]["boot_time"] if out else None
    out.append(rep)
  return out


def summarize(device_id: int, ip: str | None, events: list[RebootEvent], since: datetime | None,
              now: datetime, truncated: bool = False) -> RebootHistory:
  now = bkk(now)
  counts = {k: sum(1 for e in events if now - w <= e.boot_time <= now) for k, w in WINDOWS.items()}
  recent = sorted(e.boot_time for e in events if now - WINDOWS["30d"] <= e.boot_time <= now)
  in_24h = _max_in_window(recent, WINDOWS["24h"])
  flag = "boot_loop" if in_24h >= LOOP_24H else "frequent" if counts["30d"] >= FREQUENT_30D else None
  return RebootHistory(device_id=device_id, ip=ip, available=True, history_from=since, total=len(events),
                       counts=counts, max_in_24h_30d=in_24h, flag=flag, items=events, truncated=truncated)


_COUNT_SQL = """
SELECT DISTINCT ON (ip, boot_time) ip, boot_time, detected_at, detection_method
FROM device_reboot_event WHERE ip = ANY($1::text[]) AND boot_time >= $2 AND boot_time <= $3
ORDER BY ip, boot_time, detected_at"""


async def counts_for_ips(ips: list[str], since: datetime, now: datetime) -> dict[str, int] | None:
  """Reboots per IP with boot time in [since, now], repeats merged as on the device page. None when the database
  has no device_reboot_event table. IPs without reboots are left out."""
  if not ips:
    return {}
  try:
    # Read MERGE_WITHIN earlier too, so a group that starts just before since merges as it does on the device page.
    rows = await db.fetch(_COUNT_SQL, ips, since - MERGE_WITHIN, now)
  except asyncpg.UndefinedTableError:
    return None
  by_ip: dict[str, list[dict]] = {}
  for r in rows:
    by_ip.setdefault(r["ip"], []).append(dict(r))
  out = {}
  for ip, evs in by_ip.items():
    n = sum(1 for e in merge_repeats(evs) if since <= e["boot_time"] <= now)
    if n:
      out[ip] = n
  return out


async def device_reboots(device_id: int) -> RebootHistory | None:
  """None when the device does not exist. available=False when the database has no device_reboot_event table."""
  row = await db.fetchrow("SELECT ip FROM device WHERE id = $1", device_id)
  if row is None:
    return None
  ip = row["ip"]
  empty = RebootHistory(device_id=device_id, ip=ip, available=True, history_from=None, total=0,
                        counts={k: 0 for k in WINDOWS}, max_in_24h_30d=0, flag=None, items=[], truncated=False)
  try:
    since = await history_from()
    if not ip:
      return empty.model_copy(update={"history_from": since})
    rows = await db.fetch(_EVENTS_SQL, ip)
  except asyncpg.UndefinedTableError:
    return empty.model_copy(update={"available": False})
  merged = merge_repeats([rec(r) for r in rows])[::-1]   # newest first
  events = []
  for d in merged[:MAX_EVENTS]:
    ran: timedelta | None = d["ran"]
    events.append(RebootEvent(
      boot_time=d["boot_time"], detected_at=d["detected_at"], method=d["detection_method"],
      method_text=METHOD_TEXT.get(d["detection_method"], d["detection_method"]), suspected=d["is_suspected"],
      ran_seconds=int(ran.total_seconds()) if ran is not None else None, ran_text=human_duration(ran),
    ))
  return summarize(device_id, ip, events, since, now_bkk_naive(), truncated=len(merged) > MAX_EVENTS)
