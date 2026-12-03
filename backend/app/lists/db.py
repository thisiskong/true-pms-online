"""Read-write pool for the app's own database (APP_DB_DSN, the pms_app database), and its tables.

This is the only place in the backend that writes SQL, and it can only reach pms_app: the read-only pmsonline pool
(app/db.py) is a separate pool with its own role. The tables are created on start if missing.
"""
import logging
from typing import Any

import asyncpg

from app.config import get_settings

log = logging.getLogger(__name__)

_pool: asyncpg.Pool | None = None


class ListsUnavailable(RuntimeError):
  """APP_DB_DSN is not set, or the pms_app database cannot be reached."""


SCHEMA = """
CREATE TABLE IF NOT EXISTS worklist (
  id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  owner       text NOT NULL,
  name        text NOT NULL CHECK (length(name) BETWEEN 1 AND 120),
  description text NOT NULL DEFAULT '' CHECK (length(description) <= 2000),
  type        text NOT NULL CHECK (type IN ('device', 'ponport')),
  kind        text NOT NULL CHECK (kind IN ('fixed', 'smart')),
  view        text,                         -- smart lists: the page whose filters they keep (devices, reboots, ...)
  params      jsonb NOT NULL DEFAULT '{}',  -- smart lists: that page's filters
  created_at  timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  seen_at     timestamptz,                  -- smart lists: when the members were last marked as seen
  seen_keys   jsonb,                        -- ... and which keys they were, to show what is new or gone since
  last_count  integer,                      -- members at the last open, for the overview
  UNIQUE (owner, name),
  CHECK ((kind = 'smart') = (view IS NOT NULL))
);
CREATE TABLE IF NOT EXISTS worklist_item (
  list_id     bigint NOT NULL REFERENCES worklist (id) ON DELETE CASCADE,
  key         text NOT NULL,                -- "<device id>" or "<device id>/<ponport>"
  label       text NOT NULL DEFAULT '',     -- name when added, shown if the object is gone after a sync
  member      boolean NOT NULL DEFAULT true, -- fixed lists: always true; smart lists: false = excluded by hand
  status      text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'working', 'done', 'ignored')),
  note        text NOT NULL DEFAULT '' CHECK (length(note) <= 2000),
  added_at    timestamptz NOT NULL DEFAULT now(),
  updated_at  timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (list_id, key)
);
CREATE INDEX IF NOT EXISTS worklist_owner ON worklist (owner);
"""


async def open_pool() -> asyncpg.Pool | None:
  """Open the pool and create the tables. Lists are optional: a missing DSN or a database that is down is logged and
  the rest of the app starts normally (the lists API then answers 503)."""
  global _pool
  if _pool is not None:
    return _pool
  dsn = get_settings().app_db_dsn
  if not dsn:
    return None
  try:
    p = await asyncpg.create_pool(dsn=dsn, min_size=1, max_size=4, command_timeout=15,
                                  server_settings={"application_name": "pms-proto-lists", "statement_timeout": "10000"})
    async with p.acquire() as c:
      await c.execute(SCHEMA)
  except (OSError, asyncpg.PostgresError) as e:
    log.warning("worklists are off: cannot open the app database (%s)", e.__class__.__name__)
    return None
  _pool = p
  return _pool


async def close_pool() -> None:
  global _pool
  if _pool is not None:
    await _pool.close()
    _pool = None


async def pool() -> asyncpg.Pool:
  """The pool, opening it on first use if the database was down at start."""
  p = _pool or await open_pool()
  if p is None:
    raise ListsUnavailable("Lists are not available: APP_DB_DSN is not set or the pms_app database is unreachable.")
  return p


async def fetch(sql: str, *args: Any) -> list[asyncpg.Record]:
  return await (await pool()).fetch(sql, *args)


async def fetchrow(sql: str, *args: Any) -> asyncpg.Record | None:
  return await (await pool()).fetchrow(sql, *args)


async def fetchval(sql: str, *args: Any) -> Any:
  return await (await pool()).fetchval(sql, *args)
