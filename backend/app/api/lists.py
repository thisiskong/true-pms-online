"""Worklists API: saved lists of devices or PON ports to come back to and work through (/api/lists).

The lists are stored in the pms_app database (app/lists/); the objects' live data is read from pmsonline.
"""
from contextlib import contextmanager
from typing import Annotated, Any, Iterator, Literal

from fastapi import APIRouter, HTTPException, Query
from pydantic import BaseModel, Field

from app.api.me import User
from app.lists import store
from app.lists.db import ListsUnavailable
from app.queries import worklist as wl

router = APIRouter(prefix="/api/lists", tags=["lists"])

MAX_GONE = 500
Status = Literal["open", "working", "done", "ignored"]


@contextmanager
def _errors() -> Iterator[None]:
  try:
    yield
  except ListsUnavailable as e:
    raise HTTPException(503, str(e)) from None
  except store.NotFound as e:
    raise HTTPException(404, str(e)) from None
  except (store.StoreError, ValueError) as e:
    raise HTTPException(400, str(e)) from None


class NewList(BaseModel):
  name: str = Field(min_length=1, max_length=120)
  description: str = Field("", max_length=2000)
  type: wl.ObjType
  kind: Literal["fixed", "smart"] = "fixed"
  view: str | None = Field(None, description="smart lists: devices, reboots or unreachable")
  params: dict[str, Any] = Field(default_factory=dict, description="smart lists: that page's filters (its URL query)")
  keys: list[str] = Field(default_factory=list, max_length=wl.MAX_MEMBERS, description="fixed lists: first items")


class ListPatch(BaseModel):
  name: str | None = Field(None, min_length=1, max_length=120)
  description: str | None = Field(None, max_length=2000)
  params: dict[str, Any] | None = None


class Keys(BaseModel):
  keys: list[str] = Field(min_length=1, max_length=wl.MAX_MEMBERS)


class ItemPatch(BaseModel):
  key: str = Field(min_length=1, max_length=200)
  status: Status | None = None
  note: str | None = Field(None, max_length=2000)


class Freeze(BaseModel):
  name: str = Field(min_length=1, max_length=120)


async def _known(type: wl.ObjType, keys: list[str]) -> dict[str, dict[str, Any]]:
  """Live rows for the keys; 400 if any key is not a device / PON port in the database."""
  keys = list(dict.fromkeys(k.strip() for k in keys))
  live = await wl.lookup(type, keys)
  missing = [k for k in keys if k not in live]
  if missing:
    raise HTTPException(400, f"{len(missing)} unknown {type} key(s), e.g. {', '.join(missing[:3])}")
  return live


async def _members(lst: dict[str, Any], rows: dict[str, dict[str, Any]]) -> tuple[list[str], bool]:
  """(member keys in list order, truncated)."""
  if lst["kind"] == "fixed":
    return sorted((k for k, r in rows.items() if r["member"]), key=lambda k: rows[k]["added_at"]), False
  cond = wl.parse_view(lst["view"], lst["params"])
  keys, truncated = await wl.smart_members(lst["view"], cond)
  excluded = {k for k, r in rows.items() if not r["member"]}
  return [k for k in keys if k not in excluded], truncated


async def members_of(user: str, list_id: int) -> tuple[dict[str, Any], list[str]]:
  """(list, today's member keys) of one of the user's lists, for other pages that filter by a list (fiber health).
  Raises HTTPException 404 / 503 like the list endpoints."""
  with _errors():
    lst = await store.get_list(user, list_id)
    keys, _ = await _members(lst, await store.item_rows(list_id))
  return _public(lst), keys


def _public(lst: dict[str, Any]) -> dict[str, Any]:
  return {k: v for k, v in lst.items() if k != "seen_keys"}


@router.get("")
async def lists(user: User, type: wl.ObjType | None = None) -> list[dict[str, Any]]:
  """My lists, most recently changed first, with item counts by status."""
  with _errors():
    out = await store.list_lists(user)
  return [x for x in out if type is None or x["type"] == type]


@router.post("", status_code=201)
async def create(body: NewList, user: User) -> dict[str, Any]:
  """A fixed list (optionally with first items), or a smart list from a page's filters."""
  with _errors():
    if body.kind == "smart":
      if not body.view:
        raise ValueError("a smart list needs a view")
      vtype = wl.VIEWS.get(body.view, (None,))[0]
      if vtype is None:
        raise ValueError(f"unknown view {body.view!r}; one of {', '.join(wl.VIEWS)}")
      if vtype != body.type:
        raise ValueError(f"view {body.view} lists {vtype}s, not {body.type}s")
      cond = wl.parse_view(body.view, body.params)
      lst = await store.create_list(user, body.name.strip(), body.description, body.type, "smart", body.view, wl.view_params(cond))
      keys, _ = await wl.smart_members(body.view, cond)
      await store.record_open(lst["id"], len(keys))
      lst = await store.mark_seen(user, lst["id"], keys)   # "new since" counts from now
    else:
      if body.view or body.params:
        raise ValueError("view and params are for smart lists")
      live = await _known(body.type, body.keys) if body.keys else {}
      items = [{"key": k, "label": wl.label(body.type, r)} for k, r in live.items()]
      lst = await store.create_list(user, body.name.strip(), body.description, body.type, "fixed", None, {}, items)
  return _public(lst)


@router.get("/containing")
async def containing(user: User, type: wl.ObjType, key: Annotated[str, Query(min_length=1, max_length=200)]) -> list[dict[str, Any]]:
  """My fixed lists of this type, each with whether it holds the key (for "Add to list" menus)."""
  with _errors():
    out = []
    for lst in await store.list_lists(user):
      if lst["type"] != type or lst["kind"] != "fixed":
        continue
      rows = await store.item_rows(lst["id"])
      out.append({"id": lst["id"], "name": lst["name"], "count": lst["count"], "has": key in rows})
  return out


@router.get("/{list_id}")
async def get_one(list_id: int, user: User) -> dict[str, Any]:
  with _errors():
    return _public(await store.get_list(user, list_id))


@router.patch("/{list_id}")
async def update(list_id: int, body: ListPatch, user: User) -> dict[str, Any]:
  with _errors():
    lst = await store.get_list(user, list_id)
    params = None
    if body.params is not None:
      if lst["kind"] != "smart":
        raise ValueError("only smart lists have filters")
      params = wl.view_params(wl.parse_view(lst["view"], body.params))
    return _public(await store.update_list(user, list_id, body.name.strip() if body.name else None, body.description, params))


@router.delete("/{list_id}", status_code=204)
async def delete(list_id: int, user: User) -> None:
  with _errors():
    await store.delete_list(user, list_id)


@router.get("/{list_id}/items")
async def items(list_id: int, user: User) -> dict[str, Any]:
  """The members with live data and their status and note. Smart lists also say which members are new and which are
  gone since the list was last marked as seen, and which were excluded by hand. A member whose device or port is no
  longer in the database has data = null."""
  with _errors():
    lst = await store.get_list(user, list_id)
    rows = await store.item_rows(list_id)
    keys, truncated = await _members(lst, rows)
    type: wl.ObjType = lst["type"]
    seen = set(lst["seen_keys"]) if lst["kind"] == "smart" and lst["seen_keys"] is not None else None
    now_keys = set(keys)
    gone_keys = sorted(seen - now_keys - {k for k, r in rows.items() if not r["member"]})[:MAX_GONE] if seen is not None else []
    excluded_keys = [k for k, r in rows.items() if not r["member"]]
    live = await wl.lookup(type, keys + gone_keys + excluded_keys)

    def item(k: str) -> dict[str, Any]:
      r = rows.get(k)
      d = live.get(k)
      return {
        "key": k, "data": d,
        "label": (r["label"] if r and r["label"] else None) or (wl.label(type, d) if d else k),
        "status": r["status"] if r else "open", "note": r["note"] if r else "",
        "updated_at": r["updated_at"] if r else None, "added_at": r["added_at"] if r else None,
        "new": seen is not None and k not in seen,
      }

    await store.record_open(list_id, len(keys))
  return {
    "list": _public(lst), "items": [item(k) for k in keys], "truncated": truncated,
    "gone": [item(k) for k in gone_keys], "excluded": [item(k) for k in excluded_keys],
  }


@router.post("/{list_id}/items")
async def add(list_id: int, body: Keys, user: User) -> dict[str, int]:
  """Fixed lists: add items. Smart lists: bring back items that were excluded."""
  with _errors():
    lst = await store.get_list(user, list_id)
    live = await _known(lst["type"], body.keys)
    n = await store.add_items(user, list_id, [{"key": k, "label": wl.label(lst["type"], r)} for k, r in live.items()])
  return {"changed": n}


@router.post("/{list_id}/items/remove")
async def remove(list_id: int, body: Keys, user: User) -> dict[str, int]:
  """Fixed lists: remove items (their notes go too). Smart lists: exclude them; status and note are kept."""
  with _errors():
    lst = await store.get_list(user, list_id)
    labels = {}
    if lst["kind"] == "smart":
      labels = {k: wl.label(lst["type"], r) for k, r in (await wl.lookup(lst["type"], body.keys)).items()}
    n = await store.remove_items(user, list_id, body.keys, labels)
  return {"changed": n}


@router.patch("/{list_id}/items")
async def set_item(list_id: int, body: ItemPatch, user: User) -> dict[str, Any]:
  """Set one item's status and/or note."""
  if body.status is None and body.note is None:
    raise HTTPException(400, "give a status or a note")
  with _errors():
    lst = await store.get_list(user, list_id)
    label = ""
    if lst["kind"] == "smart":
      label = wl.label(lst["type"], (await _known(lst["type"], [body.key]))[body.key])
    return await store.set_item(user, list_id, body.key, label, body.status, body.note)


@router.post("/{list_id}/seen")
async def seen(list_id: int, user: User) -> dict[str, Any]:
  """Smart lists: take the current members as seen, so later opens show what is new or gone since now."""
  with _errors():
    lst = await store.get_list(user, list_id)
    if lst["kind"] != "smart":
      raise ValueError("only smart lists track new and gone members")
    keys, _ = await _members(lst, await store.item_rows(list_id))
    return _public(await store.mark_seen(user, list_id, keys))


@router.post("/{list_id}/freeze", status_code=201)
async def freeze(list_id: int, body: Freeze, user: User) -> dict[str, Any]:
  """A new fixed list with the current members of this one, keeping each item's status and note."""
  with _errors():
    lst = await store.get_list(user, list_id)
    rows = await store.item_rows(list_id)
    keys, _ = await _members(lst, rows)
    live = await wl.lookup(lst["type"], keys)
    items = [{"key": k, "label": (rows[k]["label"] if k in rows and rows[k]["label"] else wl.label(lst["type"], live[k]) if k in live else k),
              "status": rows[k]["status"] if k in rows else "open", "note": rows[k]["note"] if k in rows else ""} for k in keys]
    desc = f"Frozen from “{lst['name']}”." + (f" {lst['description']}" if lst["description"] else "")
    return _public(await store.create_list(user, body.name.strip(), desc[:2000], lst["type"], "fixed", None, {}, items))
