"""Fiber health for part of the network: a worklist and/or region, province and vendor.

A scope is the set of OLT names it covers (the fiber files identify OLTs by name), plus, for a PON-port list, the
(OLT, PON port) pairs. Every scoped figure is recomputed from the run's score file with the same definitions as the
batch report (ml/fiber/run.py, attribute.py), so an unfiltered scope reproduces the report exactly (tested).
Suspect rows name PON ports by L1, so a PON-port scope maps ports to L1s through the score file itself.
"""
import time
from dataclasses import dataclass, field
from typing import Any, Literal

from app import db
from app.queries import fiber
from app.queries.fiber import Run, _device_info, _query, _sql_path

GEO = ("region", "province", "vendor")
SEP = chr(31)            # joins OLT name and PON port into one key inside DuckDB
MAX_LIST_KEYS = 5000     # same cap as a worklist
CACHE_S = 300


@dataclass(frozen=True)
class Scope:
  devices: frozenset[str]                           # OLT names in scope
  ports: frozenset[tuple[str, str]] | None = None   # PON-port list: only these (OLT, port) pairs
  info: dict[str, Any] = field(default_factory=dict, compare=False, hash=False)

  @property
  def key(self) -> tuple:
    return (tuple(sorted(self.devices)), tuple(sorted(self.ports)) if self.ports is not None else None)

  def where(self) -> tuple[str, list[Any]]:
    """SQL condition on a score-file row, and its parameters."""
    if self.ports is not None:
      return (f"device || chr(31) || ponport IN (SELECT unnest(?::VARCHAR[]))",
              [sorted(f"{d}{SEP}{p}" for d, p in self.ports)])
    return "device IN (SELECT unnest(?::VARCHAR[]))", [sorted(self.devices)]


# ---------------------------------------------------------------- the OLTs a run covers

_universe: dict[str, dict[str, dict[str, Any]]] = {}


async def universe(run: Run) -> dict[str, dict[str, Any]]:
  """OLT name -> {id, region, province, vendor} for every OLT in the run's score file (cached per file)."""
  key = f"{run.scores}|{run.scores.stat().st_mtime}"
  if key not in _universe:
    names = [r["device"] for r in await _query(
      f"SELECT DISTINCT device FROM read_parquet('{_sql_path(run.scores)}') WHERE device IS NOT NULL")]
    info = await _device_info(names)
    if len(_universe) > 8:
      _universe.clear()
    _universe[key] = {n: info.get(n, {}) for n in names}
  return _universe[key]


def _geo_match(d: dict[str, Any], geo: dict[str, str | None], skip: str | None = None) -> bool:
  return all(not v or d.get(k) == v for k, v in geo.items() if k != skip)


async def list_targets(list_type: Literal["device", "ponport"], keys: list[str]) -> tuple[set[str], set[tuple[str, str]]]:
  """(OLT names, (OLT name, port) pairs) of a worklist's member keys. Unknown ids drop out."""
  ids: list[int] = []
  ports: list[tuple[int, str]] = []
  for k in keys[:MAX_LIST_KEYS]:
    dev, _, port = k.partition("/")
    if not dev.isdigit():
      continue
    ids.append(int(dev))
    if list_type == "ponport" and port:
      ports.append((int(dev), port))
  if not ids:
    return set(), set()
  names = {r["id"]: r["name"] for r in await db.fetch(
    "SELECT id, name FROM device WHERE id = ANY($1::bigint[]) AND name IS NOT NULL", sorted(set(ids)))}
  if list_type == "device":
    return {names[i] for i in ids if i in names}, set()
  pairs = {(names[i], p) for i, p in ports if i in names}
  return {d for d, _ in pairs}, pairs


async def resolve(run: Run, geo: dict[str, str | None], lst: dict[str, Any] | None = None,
                  list_keys: list[str] | None = None) -> tuple[Scope | None, dict[str, list[dict[str, Any]]]]:
  """(scope or None when nothing is filtered, facets). Facets count OLTs per region / province / vendor within the
  list and the other two filters, so each choice shows how many OLTs it leaves."""
  uni = await universe(run)
  list_devs: set[str] | None = None
  list_ports: set[tuple[str, str]] | None = None
  if lst is not None:
    list_devs, pairs = await list_targets(lst["type"], list_keys or [])
    list_ports = pairs if lst["type"] == "ponport" else None
  pool = {n: d for n, d in uni.items() if list_devs is None or n in list_devs}

  facets: dict[str, list[dict[str, Any]]] = {}
  for f in GEO:
    counts: dict[str, int] = {}
    for d in pool.values():
      if _geo_match(d, geo, skip=f) and d.get(f):
        counts[d[f]] = counts.get(d[f], 0) + 1
    facets[f] = [{"value": k, "count": v} for k, v in sorted(counts.items(), key=lambda kv: -kv[1])]

  if lst is None and not any(geo.values()):
    return None, facets
  devices = frozenset(n for n, d in pool.items() if _geo_match(d, geo))
  ports = frozenset(p for p in list_ports if p[0] in devices) if list_ports is not None else None
  info: dict[str, Any] = {"olts": len(devices), "filters": {k: v for k, v in geo.items() if v}}
  if lst is not None:
    info["list"] = {"id": lst["id"], "name": lst["name"], "type": lst["type"], "kind": lst["kind"],
                    "members": len(list_keys or []),
                    # members with fiber data: OLTs in the run, or ports whose OLT is in the run
                    "with_fiber": (len([p for p in (list_ports or ()) if p[0] in uni]) if list_ports is not None
                                   else len([n for n in (list_devs or ()) if n in uni]))}
  return Scope(devices, ports, info), facets


# ---------------------------------------------------------------- suspects in scope

async def l1_of_ports(run: Run, scope: Scope) -> set[tuple[str, str]]:
  """(OLT, L1 name) of the scope's PON ports, from the score file."""
  where, params = scope.where()
  rows = await _query(
    f"""SELECT DISTINCT device, l1name FROM read_parquet('{_sql_path(run.scores)}')
    WHERE {where} AND l1name IS NOT NULL""", params)
  return {(r["device"], r["l1name"]) for r in rows}


async def suspect_filter(run: Run, scope: Scope):
  """Predicate for a suspect row of any level. OLT-level rows of a PON-port scope match if any port is in it."""
  l1s = await l1_of_ports(run, scope) if scope.ports is not None else None

  def ok(r: dict[str, Any]) -> bool:
    if r.get("device") not in scope.devices:
      return False
    if l1s is None or "l1name" not in r:
      return True
    return (r["device"], r["l1name"]) in l1s
  return ok


async def _suspect_counts(run: Run, scope: Scope) -> dict[str, int]:
  ok = await suspect_filter(run, scope)
  return {level: sum(1 for r in await fiber.suspects_all(run, level) if ok(r)) for level in fiber.LEVELS}


# ---------------------------------------------------------------- summary in scope

async def _counts(run: Run, scope: Scope) -> dict[str, Any]:
  where, params = scope.where()
  src = f"read_parquet('{_sql_path(run.scores)}')"
  tot = (await _query(
    f"""SELECT count(*) AS onus, count(*) FILTER (WHERE score IS NULL) AS unscored,
      count(*) FILTER (WHERE bad) AS bad, count(*) FILTER (WHERE score IS NOT NULL) AS scored,
      avg(conf) FILTER (WHERE NOT isnan(conf)) AS mean_conf
    FROM {src} WHERE {where}""", params))[0]
  hist = await _query(f"SELECT CAST(score AS INT) AS s, count(*) AS n FROM {src} WHERE {where} AND score IS NOT NULL GROUP BY 1", params)
  att = await _query(f"SELECT attributed_to AS a, count(*) AS n FROM {src} WHERE {where} AND bad AND attributed_to IS NOT NULL GROUP BY 1", params)
  return {
    "onus": tot["onus"], "unscored_onus": tot["unscored"], "bad_onus": tot["bad"],
    "global_bad_rate": round(tot["bad"] / tot["scored"], 5) if tot["scored"] else 0.0,
    "mean_conf": round(tot["mean_conf"], 3) if tot["mean_conf"] is not None else 0.0,
    "histogram": {r["s"]: r["n"] for r in hist},
    "attributed": {r["a"]: r["n"] for r in att},
    "suspects": await _suspect_counts(run, scope),
  }


_summaries: dict[tuple, tuple[float, dict[str, Any]]] = {}


async def summary(date: str | None, scope: Scope, facets: dict[str, Any]) -> dict[str, Any]:
  """The run summary with scope figures in place of the network ones; the network ones move to `network`."""
  base = fiber.summary(date)
  run = fiber.get_run(date)
  ck = (run.date, str(run.scores.stat().st_mtime), scope.key)
  hit = _summaries.get(ck)
  if hit is None or time.monotonic() - hit[0] > CACHE_S:
    mine = await _counts(run, scope)
    prev = None
    runs = fiber.list_runs()
    i = [r.date for r in runs].index(run.date)
    if i + 1 < len(runs) and base["prev"]:
      p = await _counts(runs[i + 1], scope)
      prev = {**base["prev"], "bad_onus": p["bad_onus"], "onus": p["onus"], "suspects": p["suspects"]}
    if len(_summaries) > 200:
      _summaries.clear()
    hit = _summaries[ck] = (time.monotonic(), {**mine, "prev": prev})
  mine = hit[1]
  network = {k: base[k] for k in ("onus", "bad_onus", "global_bad_rate", "mean_conf", "unscored_onus", "suspects", "attributed")}
  return {**base, **mine, "network": network, "scope": scope.info, "facets": facets}


# ---------------------------------------------------------------- worklist keys for suspect rows

async def ports_of_l1(run: Run, pairs: set[tuple[str, str]]) -> dict[tuple[str, str], list[str]]:
  """(OLT, L1 name) -> its PON ports, from the score file (an L1 is normally one PON port)."""
  if not pairs:
    return {}
  rows = await _query(
    f"""SELECT DISTINCT device, l1name, ponport FROM read_parquet('{_sql_path(run.scores)}')
    WHERE device || chr(31) || l1name IN (SELECT unnest(?::VARCHAR[])) AND ponport IS NOT NULL""",
    [sorted(f"{d}{SEP}{n}" for d, n in pairs)])
  out: dict[tuple[str, str], list[str]] = {}
  for r in rows:
    out.setdefault((r["device"], r["l1name"]), []).append(r["ponport"])
  return {k: sorted(v) for k, v in out.items()}


async def add_list_keys(run: Run, level: str, rows: list[dict[str, Any]]) -> None:
  """Give each suspect row the worklist keys it stands for: the OLT (device level) or its PON port(s) (L1, L2)."""
  if level == "device":
    for r in rows:
      r["list_keys"] = [str(r["device_id"])] if r.get("device_id") else []
    return
  ports = await ports_of_l1(run, {(r["device"], r["l1name"]) for r in rows if r.get("l1name")})
  for r in rows:
    ps = ports.get((r["device"], r.get("l1name")), []) if r.get("device_id") else []
    r["list_keys"] = [f"{r['device_id']}/{p}" for p in ps]
