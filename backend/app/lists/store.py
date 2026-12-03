"""Worklists: saved lists of devices or PON ports, with a status and a note per item (pms_app database).

- fixed list: exactly the items added to it.
- smart list: the filters of an existing page (view + params), worked out again each time it is opened. Item rows
  exist only for items with a status, a note, or excluded by hand (member = false); the state is kept by key, so it
  comes back if the item leaves the list and returns.

Every function takes the owner and only touches that owner's lists.
"""
import json
from typing import Any

import asyncpg

from app.lists import db

MAX_LISTS = 200
MAX_ITEMS = 5000
STATUSES = ("open", "working", "done", "ignored")

LIST_COLS = """l.id, l.name, l.description, l.type, l.kind, l.view, l.params, l.created_at, l.updated_at,
  l.seen_at, l.seen_keys, l.last_count"""


class StoreError(ValueError):
  """A request the store refuses (limit reached, name taken)."""


class NotFound(LookupError):
  pass


def _list(r: asyncpg.Record) -> dict[str, Any]:
  d = dict(r)
  d["params"] = json.loads(d["params"]) if isinstance(d["params"], str) else (d["params"] or {})
  seen = d.pop("seen_keys")
  d["seen_keys"] = json.loads(seen) if isinstance(seen, str) else seen
  return d


async def list_lists(owner: str) -> list[dict[str, Any]]:
  """The owner's lists, newest change first, with item counts per status."""
  rows = await db.fetch(
    f"""SELECT {LIST_COLS},
      count(i.key) FILTER (WHERE i.member) AS items,
      count(i.key) FILTER (WHERE i.member AND i.status = 'working') AS working,
      count(i.key) FILTER (WHERE i.member AND i.status = 'done') AS done,
      count(i.key) FILTER (WHERE i.member AND i.status = 'ignored') AS ignored,
      max(i.updated_at) AS item_updated_at
    FROM worklist l LEFT JOIN worklist_item i ON i.list_id = l.id
    WHERE l.owner = $1 GROUP BY l.id ORDER BY greatest(l.updated_at, max(i.updated_at)) DESC NULLS LAST, l.id DESC""",
    owner,
  )
  out = []
  for r in rows:
    d = _list(r)
    d.pop("seen_keys")
    # Fixed lists: every item is a row. Smart lists: rows are only the items with state; the size is last_count.
    d["count"] = d["items"] if d["kind"] == "fixed" else d["last_count"]
    out.append(d)
  return out


async def get_list(owner: str, list_id: int) -> dict[str, Any]:
  r = await db.fetchrow(f"SELECT {LIST_COLS} FROM worklist l WHERE l.id = $1 AND l.owner = $2", list_id, owner)
  if r is None:
    raise NotFound(f"no list {list_id}")
  return _list(r)


async def create_list(owner: str, name: str, description: str, type: str, kind: str,
                      view: str | None, params: dict[str, Any],
                      items: list[dict[str, Any]] | None = None) -> dict[str, Any]:
  """Create a list, optionally with items (dicts with key, label and optionally status and note)."""
  items = items or []
  if len(items) > MAX_ITEMS:
    raise StoreError(f"a list holds at most {MAX_ITEMS} items")
  pool = await db.pool()
  async with pool.acquire() as c, c.transaction():
    n = await c.fetchval("SELECT count(*) FROM worklist WHERE owner = $1", owner)
    if n >= MAX_LISTS:
      raise StoreError(f"you have {n} lists, the most allowed; delete some first")
    try:
      list_id = await c.fetchval(
        """INSERT INTO worklist (owner, name, description, type, kind, view, params, last_count)
        VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb, $8) RETURNING id""",
        owner, name, description, type, kind, view, json.dumps(params), len(items) if kind == "fixed" else None,
      )
    except asyncpg.UniqueViolationError:
      raise StoreError(f"you already have a list called {name!r}") from None
    if items:
      await c.executemany(
        """INSERT INTO worklist_item (list_id, key, label, status, note) VALUES ($1, $2, $3, $4, $5)
        ON CONFLICT (list_id, key) DO NOTHING""",
        [(list_id, i["key"], i.get("label", ""), i.get("status", "open"), i.get("note", "")) for i in items],
      )
  return await get_list(owner, list_id)


async def update_list(owner: str, list_id: int, name: str | None = None, description: str | None = None,
                      params: dict[str, Any] | None = None) -> dict[str, Any]:
  await get_list(owner, list_id)
  try:
    await db.fetchval(
      """UPDATE worklist SET name = coalesce($3, name), description = coalesce($4, description),
        params = coalesce($5::jsonb, params), updated_at = now()
      WHERE id = $1 AND owner = $2""",
      list_id, owner, name, description, json.dumps(params) if params is not None else None,
    )
  except asyncpg.UniqueViolationError:
    raise StoreError(f"you already have a list called {name!r}") from None
  return await get_list(owner, list_id)


async def delete_list(owner: str, list_id: int) -> None:
  if await db.fetchval("DELETE FROM worklist WHERE id = $1 AND owner = $2 RETURNING id", list_id, owner) is None:
    raise NotFound(f"no list {list_id}")


async def item_rows(list_id: int) -> dict[str, dict[str, Any]]:
  """key -> stored item (label, member, status, note, added_at, updated_at)."""
  rows = await db.fetch(
    "SELECT key, label, member, status, note, added_at, updated_at FROM worklist_item WHERE list_id = $1", list_id,
  )
  return {r["key"]: dict(r) for r in rows}


async def add_items(owner: str, list_id: int, items: list[dict[str, Any]]) -> int:
  """Add items (key, label). Fixed lists: new rows, at most MAX_ITEMS in all. Smart lists: undo "excluded".
  Returns how many were added or brought back."""
  lst = await get_list(owner, list_id)
  pool = await db.pool()
  async with pool.acquire() as c, c.transaction():
    if lst["kind"] == "fixed":
      have = await c.fetchval("SELECT count(*) FROM worklist_item WHERE list_id = $1", list_id)
      known = {r["key"] for r in await c.fetch(
        "SELECT key FROM worklist_item WHERE list_id = $1 AND key = ANY($2::text[])", list_id, [i["key"] for i in items])}
      new = [i for i in items if i["key"] not in known]
      if have + len(new) > MAX_ITEMS:
        raise StoreError(f"a list holds at most {MAX_ITEMS} items ({have} already)")
      await c.executemany(
        "INSERT INTO worklist_item (list_id, key, label) VALUES ($1, $2, $3) ON CONFLICT (list_id, key) DO NOTHING",
        [(list_id, i["key"], i.get("label", "")) for i in new],
      )
      changed = len(new)
    else:
      res = await c.execute(
        """UPDATE worklist_item SET member = true, updated_at = now()
        WHERE list_id = $1 AND key = ANY($2::text[]) AND NOT member""",
        list_id, [i["key"] for i in items],
      )
      changed = int(res.split()[-1])
    await c.execute("UPDATE worklist SET updated_at = now() WHERE id = $1", list_id)
  return changed


async def remove_items(owner: str, list_id: int, keys: list[str], labels: dict[str, str] | None = None) -> int:
  """Fixed lists: delete the items (and their notes). Smart lists: mark them excluded, keeping status and note."""
  lst = await get_list(owner, list_id)
  labels = labels or {}
  pool = await db.pool()
  async with pool.acquire() as c, c.transaction():
    if lst["kind"] == "fixed":
      res = await c.execute("DELETE FROM worklist_item WHERE list_id = $1 AND key = ANY($2::text[])", list_id, keys)
      changed = int(res.split()[-1])
    else:
      await c.executemany(
        """INSERT INTO worklist_item (list_id, key, label, member) VALUES ($1, $2, $3, false)
        ON CONFLICT (list_id, key) DO UPDATE SET member = false, updated_at = now()""",
        [(list_id, k, labels.get(k, "")) for k in keys],
      )
      changed = len(keys)
    await c.execute("UPDATE worklist SET updated_at = now() WHERE id = $1", list_id)
  return changed


async def set_item(owner: str, list_id: int, key: str, label: str, status: str | None, note: str | None) -> dict[str, Any]:
  """Set an item's status and/or note. Fixed lists: the item must be in the list. Smart lists: the row is created
  on first use (the caller checks the key is a current member)."""
  lst = await get_list(owner, list_id)
  if lst["kind"] == "fixed":
    r = await db.fetchrow(
      """UPDATE worklist_item SET status = coalesce($3, status), note = coalesce($4, note), updated_at = now()
      WHERE list_id = $1 AND key = $2 RETURNING key, label, member, status, note, added_at, updated_at""",
      list_id, key, status, note,
    )
    if r is None:
      raise NotFound(f"{key} is not in this list")
  else:
    r = await db.fetchrow(
      """INSERT INTO worklist_item (list_id, key, label, status, note) VALUES ($1, $2, $3, coalesce($4, 'open'), coalesce($5, ''))
      ON CONFLICT (list_id, key) DO UPDATE SET status = coalesce($4, worklist_item.status),
        note = coalesce($5, worklist_item.note), label = EXCLUDED.label, updated_at = now()
      RETURNING key, label, member, status, note, added_at, updated_at""",
      list_id, key, label, status, note,
    )
  return dict(r)


async def record_open(list_id: int, count: int) -> None:
  await db.fetchval("UPDATE worklist SET last_count = $2 WHERE id = $1", list_id, count)


async def mark_seen(owner: str, list_id: int, keys: list[str]) -> dict[str, Any]:
  await get_list(owner, list_id)
  await db.fetchval("UPDATE worklist SET seen_at = now(), seen_keys = $3::jsonb WHERE id = $1 AND owner = $2",
                    list_id, owner, json.dumps(keys))
  return await get_list(owner, list_id)
