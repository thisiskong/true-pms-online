"""Read-only pass-through to an existing OpenTSDB (TSDB_BACKEND=opentsdb, OPENTSDB_URL).

The service keeps its own API and response rules; OpenTSDB holds and aggregates the data:

- query: each sub-query is sent to OpenTSDB on its own, concurrently, so an unknown metric or tag value
  gives an empty result for that sub-query (as with the other backends) instead of failing the request,
  and `query.index` always points at the caller's sub-query. "NaN" values become null.
- suggest: forwarded. OpenTSDB has no per-metric narrowing, so `metric=` / `tagk=` are ignored.
- health: OpenTSDB's /api/version.
- stats: metric names and tag keys from suggest. OpenTSDB exposes no storage figures, and without meta
  tracking (tsd.core.meta.enable_tsuid_tracking) no per-metric series counts or last points: those are null.
- ingest: not available. The pollers write to OpenTSDB directly.
"""
import asyncio
import math
from typing import Any
from urllib.parse import urlsplit

import httpx

from ..query.models import QueryIn, SubQueryIn
from ..query.parse import QueryError, tags_to_filters
from . import Store

UNKNOWN_NAME = "No such name for"   # OpenTSDB's 400 for a metric, tag key or tag value it has never seen
SUGGEST_MAX = 10_000


class UpstreamError(Exception):
  """OpenTSDB unreachable, timed out, or failed (5xx)."""


def _clean(v: Any) -> float | None:
  """OpenTSDB writes missing values as "NaN" (a string in 2.4); the service promises JSON null."""
  if isinstance(v, str):
    try:
      v = float(v)
    except ValueError:
      return None
  if isinstance(v, float) and (math.isnan(v) or math.isinf(v)):
    return None
  return v


def _clean_dps(dps: Any) -> tuple[Any, int]:
  if isinstance(dps, dict):
    return {k: _clean(v) for k, v in dps.items()}, len(dps)
  if isinstance(dps, list):   # arrays=true: [[ts, v], ...]
    return [[p[0], _clean(p[1])] for p in dps], len(dps)
  return dps, 0


class OpenTsdbStore(Store):
  name = "opentsdb"

  def __init__(self, s):
    super().__init__(s)
    self.url = s.opentsdb_url.rstrip("/")
    self.client: httpx.AsyncClient | None = None
    self._sem = asyncio.Semaphore(max(1, s.tsdb_query_concurrency))

  @property
  def label(self) -> str:
    """Shown as the 'database' in health and stats: the OpenTSDB host and port."""
    return urlsplit(self.url).netloc or self.url

  async def open(self) -> None:
    if not self.url:
      raise RuntimeError("TSDB_BACKEND=opentsdb needs OPENTSDB_URL")
    # trust_env=False: internal traffic never goes through an HTTP(S)_PROXY from the environment.
    self.client = httpx.AsyncClient(base_url=self.url, timeout=self.s.tsdb_query_timeout_s, trust_env=False)

  async def close(self) -> None:
    if self.client is not None:
      await self.client.aclose()
      self.client = None

  async def _get(self, path: str, params: dict | None = None) -> httpx.Response:
    assert self.client is not None, "store is not open"
    try:
      return await self.client.get(path, params=params)
    except httpx.TimeoutException as e:
      raise UpstreamError(f"OpenTSDB timed out: {path}") from e
    except httpx.HTTPError as e:
      raise UpstreamError(f"OpenTSDB unreachable: {e.__class__.__name__}") from e

  async def version(self) -> dict | None:
    try:
      r = await self._get("/api/version")
    except UpstreamError:
      return None
    return r.json() if r.status_code == 200 else None

  async def ping(self) -> bool:
    return await self.version() is not None

  async def migrate(self, database: str) -> None:
    raise RuntimeError("nothing to migrate: TSDB_BACKEND=opentsdb stores no data in this service")

  async def write(self, new_series, cols) -> None:
    raise NotImplementedError("ingest is not available with TSDB_BACKEND=opentsdb")

  async def resolve(self, metric, filters, explicit, limit):
    raise NotImplementedError("TSDB_BACKEND=opentsdb answers queries through query()")

  async def points(self, metric, ids, groups, start_ms, end_ms, ds, aggregator, dedup, limit):
    raise NotImplementedError("TSDB_BACKEND=opentsdb answers queries through query()")

  async def suggest(self, type: str, q: str, max: int, metric: str | None, tagk: str | None) -> list[str]:
    r = await self._get("/api/suggest", {"type": type, "q": q, "max": max})
    if r.status_code >= 500:
      raise UpstreamError(f"OpenTSDB suggest failed: HTTP {r.status_code}")
    return r.json() if r.status_code == 200 else []

  async def stats(self) -> dict:
    metrics, tagks = await asyncio.gather(self.suggest("metrics", "", SUGGEST_MAX, None, None),
                                          self.suggest("tagk", "", SUGGEST_MAX, None, None))
    v = await self.version()
    keys = sorted(tagks)
    return {
      "backend": self.name, "database": self.label, "version": (v or {}).get("version"),
      "rows": None, "disk_bytes": None, "uncompressed_bytes": None, "parts": None, "days": None,
      "first_day": None, "last_day": None, "series": None, "last_ingest": None,
      # Tag keys are the whole server's: OpenTSDB cannot list them per metric without meta tracking.
      "metrics": [{"metric": m, "series": None, "tag_keys": keys, "rows_24h": None, "last_ts": None,
                   "last_ingest": None} for m in sorted(metrics)],
    }

  # ---- query ----

  async def _sub(self, req: QueryIn, i: int, sq: SubQueryIn) -> list[dict]:
    body: dict[str, Any] = {
      "start": req.start, "queries": [_upstream_sub(sq)], "msResolution": req.msResolution,
      "arrays": req.arrays, "showQuery": req.showQuery,
    }
    if req.end is not None:
      body["end"] = req.end
    assert self.client is not None, "store is not open"
    async with self._sem:
      try:
        r = await self.client.post("/api/query", json=body)
      except httpx.TimeoutException as e:
        raise UpstreamError(f"OpenTSDB timed out on {sq.metric!r}") from e
      except httpx.HTTPError as e:
        raise UpstreamError(f"OpenTSDB unreachable: {e.__class__.__name__}") from e
    if r.status_code >= 500:
      raise UpstreamError(f"OpenTSDB failed on {sq.metric!r}: HTTP {r.status_code}: {_message(r)}")
    if r.status_code >= 400:
      msg = _message(r)
      if UNKNOWN_NAME in msg:
        return []   # unknown metric or tag: nothing matches, as with the other backends
      raise QueryError(f"OpenTSDB rejected the query for {sq.metric!r}: {msg}")
    out = r.json()
    for res in out:
      if isinstance(res.get("query"), dict):
        res["query"]["index"] = i
    return out

  async def query(self, req: QueryIn) -> list[dict]:
    parts = await asyncio.gather(*(self._sub(req, i, sq) for i, sq in enumerate(req.queries)))
    results, total = [], 0
    for part in parts:
      for res in part:
        res["dps"], n = _clean_dps(res.get("dps"))
        total += n
        results.append(res)
    if total > self.s.tsdb_max_points:
      raise QueryError(f"the query returns {total} points (limit {self.s.tsdb_max_points}); "
                       "use a coarser downsample, a shorter range or narrower tags")
    return results


def _upstream_sub(sq: SubQueryIn) -> dict:
  """The sub-query as OpenTSDB should get it. OpenTSDB ignores `tags` when the sub-query has a `filters` list (even
  an empty one), so the tags map becomes group-by filters, the same rule as tags_to_filters(), and is not sent."""
  d = sq.model_dump(exclude_none=True)
  tags = d.pop("tags", {}) or {}
  d["filters"] = [{"type": f.type, "tagk": f.tagk, "filter": f.filter, "groupBy": f.group_by}
                  for f in tags_to_filters(tags)] + d.get("filters", [])
  return d


def _message(r: httpx.Response) -> str:
  try:
    return str(r.json()["error"]["message"])[:300]
  except Exception:
    return r.text[:300]
