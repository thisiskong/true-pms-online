"""Fiber-score results (ml/fiber batch output). All read-only; `date` defaults to the latest run.

The report endpoints (summary, suspects, suspects.csv, suspects/keys, onus) take one scope: `list` (one of the user's
worklists, today's members) and/or `region`, `province`, `vendor`. See app/queries/fiber_scope.py.
"""
import csv
import io
from dataclasses import dataclass
from typing import Annotated, Any, Literal

from fastapi import APIRouter, Depends, HTTPException, Query
from fastapi.responses import StreamingResponse

from app.api.lists import members_of
from app.api.me import User
from app.queries import fiber, fiber_scope
from app.queries.fiber_scope import Scope

router = APIRouter(prefix="/api/fiber", tags=["fiber"])

Date = Annotated[str | None, Query(pattern=r"^\d{4}-?\d{2}-?\d{2}$")]
Level = Literal["device", "l1", "l2"]
Order = Literal["asc", "desc"]
SuspectSort = Literal[
  "impact", "n_bad", "n_onu", "bad_share", "bad_rate_shrunk", "p_value", "med_rx", "med_excess_loss", "med_peer_delta",
  "device", "l1name", "l2name", "province", "region",
]
OnuSort = Literal["score", "rx_med", "excess_loss", "peer_delta_l2", "bip_days", "conf", "ontid", "ponport", "l2name", "ranging"]
Text = Annotated[str | None, Query(max_length=100)]


def _run_or_404(fn: Any) -> Any:
  try:
    return fn()
  except fiber.RunNotFound as e:
    raise HTTPException(404, str(e)) from e


@dataclass
class ScopeIn:
  """The page-wide filter: a worklist and/or region, province, vendor."""
  list_id: int | None
  region: str | None
  province: str | None
  vendor: str | None
  user: str


def _scope_in(user: User, list: Annotated[int | None, Query(ge=1)] = None, region: Text = None,
              province: Text = None, vendor: Text = None) -> ScopeIn:
  return ScopeIn(list, region or None, province or None, vendor or None, user)


ScopeQ = Annotated[ScopeIn, Depends(_scope_in)]


async def _resolve(date: str | None, s: ScopeIn) -> tuple[fiber.Run, Scope | None, dict[str, Any]]:
  try:
    run = fiber.get_run(date)
  except fiber.RunNotFound as e:
    raise HTTPException(404, str(e)) from e
  lst, keys = await members_of(s.user, s.list_id) if s.list_id is not None else (None, None)
  scope, facets = await fiber_scope.resolve(run, {"region": s.region, "province": s.province, "vendor": s.vendor}, lst, keys)
  return run, scope, facets


@router.get("/runs")
async def runs() -> list[dict[str, Any]]:
  return fiber.runs_payload()


@router.get("/summary")
async def summary(s: ScopeQ, date: Date = None) -> dict[str, Any]:
  """Run summary. With a scope, the figures are the scope's and the whole-network ones are under `network`."""
  _, scope, facets = await _resolve(date, s)
  if scope is None:
    return {**_run_or_404(lambda: fiber.summary(date)), "network": None, "scope": None, "facets": facets}
  return await fiber_scope.summary(date, scope, facets)


async def _suspects(date: str | None, level: str, s: ScopeIn, **kw: Any) -> tuple[fiber.Run, dict[str, Any]]:
  run, scope, _ = await _resolve(date, s)
  in_scope = await fiber_scope.suspect_filter(run, scope) if scope is not None else None
  try:
    res = await fiber.suspects(date, level, region=None, province=None, vendor=None, in_scope=in_scope, **kw)
  except fiber.RunNotFound as e:
    raise HTTPException(404, str(e)) from e
  return run, res


@router.get("/suspects")
async def suspects(
  s: ScopeQ, level: Level = "l2", date: Date = None, q: Text = None,
  sort: SuspectSort = "impact", order: Order = "desc",
  page: Annotated[int, Query(ge=1, le=100000)] = 1, size: Annotated[int, Query(ge=1, le=200)] = 50,
) -> dict[str, Any]:
  """Suspect rows in scope. Each row has `list_keys`: the worklist keys it stands for (OLT, or its PON ports)."""
  run, res = await _suspects(date, level, s, q=q or None, sort=sort, order=order, page=page, size=size)
  items = [dict(r) for r in res["items"]]   # the rows are cached: never add fields to them in place
  await fiber_scope.add_list_keys(run, level, items)
  return {**res, "items": items, "list_type": "device" if level == "device" else "ponport"}


@router.get("/suspects/keys")
async def suspect_keys(s: ScopeQ, level: Level = "l2", date: Date = None, q: Text = None) -> dict[str, Any]:
  """Worklist keys of every suspect row in scope (for "Save as list"): OLTs, or the PON ports of L1 / L2 suspects."""
  run, res = await _suspects(date, level, s, q=q or None, sort="impact", order="desc", page=1, size=100_000)
  items = [dict(r) for r in res["items"]]
  await fiber_scope.add_list_keys(run, level, items)
  keys = list(dict.fromkeys(k for r in items for k in r["list_keys"]))
  return {"date": run.iso, "level": level, "type": "device" if level == "device" else "ponport",
          "rows": len(items), "rows_without_keys": sum(1 for r in items if not r["list_keys"]),
          "keys": keys[:fiber_scope.MAX_LIST_KEYS], "truncated": len(keys) > fiber_scope.MAX_LIST_KEYS}


CSV_COLS = {
  "device": ["device", "vendor", "model", "region", "province", "sitename", "n_onu", "n_bad", "n_l1", "n_suspect_l1",
             "bad_share", "bad_rate_shrunk", "p_value", "med_rx", "med_excess_loss", "med_peer_delta", "impact"],
  "l1": ["device", "l1name", "region", "province", "sitename", "n_onu", "n_bad", "n_l2", "n_bad_l2", "n_sibling_l1",
         "bad_share", "bad_rate_shrunk", "p_value", "med_rx", "med_excess_loss", "med_peer_delta", "impact"],
  "l2": ["device", "l1name", "l2name", "region", "province", "sitename", "n_onu", "n_bad", "n_sibling_l2",
         "bad_share", "bad_rate_shrunk", "p_value", "med_rx", "med_excess_loss", "med_peer_delta", "impact"],
}


@router.get("/suspects.csv")
async def suspects_csv(
  s: ScopeQ, level: Level = "l2", date: Date = None, q: Text = None,
  sort: SuspectSort = "impact", order: Order = "desc",
) -> StreamingResponse:
  _, res = await _suspects(date, level, s, q=q or None, sort=sort, order=order, page=1, size=100_000)
  buf = io.StringIO()
  buf.write("﻿")  # BOM so Excel reads Thai province names
  w = csv.writer(buf)
  cols = CSV_COLS[level]
  w.writerow(cols)
  for r in res["items"]:
    w.writerow(["" if r.get(c) is None else r.get(c) for c in cols])
  name = f"fiber-suspect-{level}-{res['date']}.csv"
  return StreamingResponse(iter([buf.getvalue()]), media_type="text/csv; charset=utf-8",
                           headers={"Content-Disposition": f'attachment; filename="{name}"'})


async def _or_404(coro: Any, what: str) -> Any:
  try:
    res = await coro
  except fiber.RunNotFound as e:
    raise HTTPException(404, str(e)) from e
  if res is None:
    raise HTTPException(404, f"{what} not found")
  return res


@router.get("/devices/{device_id}/tree")
async def device_tree(device_id: int, date: Date = None) -> dict[str, Any]:
  """PON (L1) -> L2 aggregates of one OLT's fiber scores."""
  return await _or_404(fiber.device_tree(date, device_id), "device")


@router.get("/devices/{device_id}/onus")
async def device_onus(
  device_id: int, date: Date = None, ponport: Text = None, l1name: Text = None, l2name: Text = None,
  max_score: Annotated[int | None, Query(ge=1, le=10)] = None,
  attributed_to: Literal["drop", "l2", "l1", "device", "onu_hw"] | None = None,
  sort: OnuSort = "score", order: Order = "asc",
  page: Annotated[int, Query(ge=1, le=100000)] = 1, size: Annotated[int, Query(ge=1, le=fiber.MAX_PAGE)] = 50,
) -> dict[str, Any]:
  return await _or_404(fiber.device_onus(date, device_id, ponport or None, l1name or None, l2name or None, max_score,
                                         sort, order, page, size, attributed_to), "device")


@router.get("/onus")
async def bad_onus(
  s: ScopeQ, attributed_to: Literal["drop", "l2", "l1", "device", "onu_hw"],
  date: Date = None, q: Text = None,
  sort: Literal[OnuSort, "device"] = "score", order: Order = "asc",
  page: Annotated[int, Query(ge=1, le=100000)] = 1, size: Annotated[int, Query(ge=1, le=fiber.MAX_PAGE)] = 50,
) -> dict[str, Any]:
  """Bad ONUs with one likely location (attribution), across the network or within the scope."""
  _, scope, _ = await _resolve(date, s)
  try:
    return await fiber.bad_onus(date, attributed_to, q or None, sort, order, page, size,
                                scope.where() if scope is not None else None)
  except fiber.RunNotFound as e:
    raise HTTPException(404, str(e)) from e


@router.get("/devices/{device_id}/ponports")
async def ponport_scores(device_id: int, date: Date = None) -> dict[str, Any]:
  """{ponport: {n_onu, n_bad, min_score}} for score badges on the PON-port table."""
  return await _or_404(fiber.ponport_scores(date, device_id), "device")


@router.get("/devices/{device_id}/onu")
async def onu(
  device_id: int,
  ponport: Annotated[str, Query(min_length=1, max_length=100)],
  ontid: Annotated[str, Query(min_length=1, max_length=50)],
  date: Date = None,
) -> dict[str, Any]:
  """One ONU's full score row plus its daily history from the lake (Rx, BIP, lost carrier, ONU hardware readings)."""
  try:
    d = await fiber.onu_detail(date, device_id, ponport, ontid)
  except fiber.RunNotFound as e:
    raise HTTPException(404, str(e)) from e
  if d is None:
    name = await fiber.device_name(device_id)
    raise HTTPException(404, await fiber.unscored_reason(date, name, ponport, ontid) if name else "device not found")
  return d
