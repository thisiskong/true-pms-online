"""Read-only side of worklists: live data for list members, and the members of smart lists (tables: device,
device_uptime, ponport, odn_onu). The lists themselves live in the separate pms_app database (app/lists/).

Keys: a device is its device.id ("4091458"); a PON port is device id + port ("4091458/0-0-2-13"). Device names are
not unique (thousands of duplicates), ids are, and both ids and ports come from the source system, so they survive
a sync.
"""
from datetime import timedelta
from typing import Any, Literal

from pydantic import BaseModel, Field

from app import db
from app.queries import optics, uptime
from app.queries.devices import ROW_COLS, UPTIME_COLS, DeviceFilters, build_where
from app.queries.models import now_bkk_naive, rec
from app.queries.ponports import PON_COLS, to_ponport

ObjType = Literal["device", "ponport"]
MAX_MEMBERS = 5000   # per list, fixed or smart


def device_key(device_id: int) -> str:
  return str(device_id)


def ponport_key(device_id: int, ponport: str) -> str:
  return f"{device_id}/{ponport}"


def split_key(type: ObjType, key: str) -> tuple[int, str | None]:
  """(device_id, ponport) from a key. Raises ValueError for a malformed one."""
  if type == "device":
    return int(key), None
  dev, sep, port = key.partition("/")
  if not sep or not port:
    raise ValueError(f"not a PON port key: {key!r}")
  return int(dev), port


# ---- smart-list conditions: the filters of an existing page, so a list shows what that page shows ----

class DevicesView(DeviceFilters):
  """The Devices page (/devices)."""


class RebootsView(DeviceFilters):
  """Network > Reboots (/network/reboots)."""
  since_hours: int = Field(24, ge=1, le=720)


class UnreachableView(DeviceFilters):
  """Network > Unreachable devices (/network/unreachable)."""
  not_seen_for_hours: int = Field(24, ge=1, le=720)
  include_never: bool = True


VIEWS: dict[str, tuple[ObjType, type[BaseModel]]] = {
  "devices": ("device", DevicesView),
  "reboots": ("device", RebootsView),
  "unreachable": ("device", UnreachableView),
}


def parse_view(view: str, params: dict[str, Any]) -> BaseModel:
  """Validated conditions for a view. Unknown keys (page, size, sort, order from the page URL) are dropped and
  empty strings count as not set, the way the page's own URL does."""
  if view not in VIEWS:
    raise ValueError(f"unknown view {view!r}; one of {', '.join(VIEWS)}")
  model = VIEWS[view][1]
  clean = {k: v for k, v in params.items() if k in model.model_fields and v not in ("", None)}
  return model.model_validate(clean)


def view_params(cond: BaseModel) -> dict[str, Any]:
  return cond.model_dump(mode="json", exclude_none=True)


async def smart_members(view: str, cond: BaseModel) -> tuple[list[str], bool]:
  """(member keys, truncated) for a smart list, at most MAX_MEMBERS, in the page's default order."""
  f = DeviceFilters.model_validate(cond.model_dump(include=set(DeviceFilters.model_fields)))
  if view == "devices":
    w = build_where(f)
    rows = await db.fetch(f"SELECT d.id FROM device d {w.sql} ORDER BY d.name NULLS LAST, d.id LIMIT {MAX_MEMBERS + 1}", *w.args)
    ids = [r["id"] for r in rows]
  elif view == "reboots":
    since = now_bkk_naive() - timedelta(hours=cond.since_hours)  # type: ignore[attr-defined]
    r = await uptime.list_recent_reboots(since, f, MAX_MEMBERS + 1, 0)
    ids = [i["id"] for i in r["items"]]
  elif view == "unreachable":
    r = await uptime.list_unreachable(cond.not_seen_for_hours, f, MAX_MEMBERS + 1, 0, cond.include_never)  # type: ignore[attr-defined]
    ids = [i["id"] for i in r["items"]]
  else:  # pragma: no cover - parse_view rejects it first
    raise ValueError(view)
  return [device_key(i) for i in ids[:MAX_MEMBERS]], len(ids) > MAX_MEMBERS


# ---- live data for members ----

async def devices_by_id(ids: list[int]) -> dict[str, dict[str, Any]]:
  """key -> device row (DeviceRow fields plus uptime), for the ids that still exist."""
  if not ids:
    return {}
  rows = await db.fetch(
    f"""SELECT {ROW_COLS}, {UPTIME_COLS}
    FROM device d LEFT JOIN device_uptime u ON u.ip = d.ip
    WHERE d.id = ANY($1::bigint[])""",
    ids,
  )
  out = {}
  for r in rows:
    d = rec(r)
    up = uptime.uptime_from(d)
    row = uptime.to_row_dict(d)
    row["uptime"] = up.model_dump(mode="json") if up else None
    out[device_key(row["id"])] = row
  return out


async def ponports_by_key(pairs: list[tuple[int, str]]) -> dict[str, dict[str, Any]]:
  """key -> PON port row (PonPort fields plus device_name and device_ip), for the ports that still exist."""
  if not pairs:
    return {}
  rows = await db.fetch(
    f"""WITH want(device_id, ponport) AS (SELECT * FROM unnest($1::bigint[], $2::text[]))
    SELECT {PON_COLS}, d.name AS device_name, d.ip AS device_ip,
      coalesce(o.n, 0) AS onu_count, o.cap AS onu_capacity
    FROM want w
    JOIN ponport p ON p.device_id = w.device_id AND p.ponport = w.ponport
    JOIN device d ON d.id = p.device_id
    LEFT JOIN LATERAL (SELECT count(*) AS n, max(o.splitratio) AS cap FROM odn_onu o
                       WHERE o.device = d.name AND o.ponport = p.ponport) o ON true""",
    [p[0] for p in pairs], [p[1] for p in pairs],
  )
  table = await optics.pn_table()
  out = {}
  for r in rows:
    d = rec(r)
    name, ip = d.pop("device_name"), d.pop("device_ip")
    row = to_ponport(d, table).model_dump(mode="json")
    row.update(device_name=name, device_ip=ip)
    out[ponport_key(row["device_id"], row["ponport"])] = row
  return out


async def lookup(type: ObjType, keys: list[str]) -> dict[str, dict[str, Any]]:
  """key -> live row for the keys that exist. Malformed keys are skipped."""
  if type == "device":
    ids = []
    for k in keys:
      try:
        ids.append(split_key("device", k)[0])
      except ValueError:
        pass
    return await devices_by_id(ids)
  pairs = []
  for k in keys:
    try:
      dev, port = split_key("ponport", k)
    except ValueError:
      continue
    pairs.append((dev, port or ""))
  return await ponports_by_key(pairs)


def label(type: ObjType, row: dict[str, Any]) -> str:
  """Short name kept with an item, shown if the object is gone after a later sync."""
  if type == "device":
    return " · ".join(x for x in (row.get("name"), row.get("ip")) if x) or f"device {row['id']}"
  return " ".join(x for x in (row.get("device_name"), row.get("ponport")) if x) or row["id"]
