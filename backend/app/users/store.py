"""Per-user data, one JSON file per user: profile, preferences and MCP API keys (only their hashes).

Files live in USER_DATA_DIR (default backend/data/users/<user_id>.json). A missing file means defaults; it is created
on the first change. Writes go to a temp file that is then swapped in, so a crash never leaves half a file, and a
per-user lock stops two requests from overwriting each other. Nothing here touches Postgres.

MCP keys: "pms_" + 32 random bytes, shown once at creation. Only the SHA-256 and an 8-character prefix are stored.
An in-memory index (hash -> user, key id) answers the /mcp check without reading files on every request.
"""
from __future__ import annotations

import asyncio
import hashlib
import hmac
import json
import logging
import os
import re
import secrets
import tempfile
import threading
import time
from datetime import UTC, datetime
from pathlib import Path
from typing import Any

from app.config import get_settings

log = logging.getLogger(__name__)

BACKEND_DIR = Path(__file__).resolve().parents[2]
SCHEMA_VERSION = 1
MAX_KEYS = 10
KEY_PREFIX = "pms_"
LAST_USED_FLUSH_S = 600  # write "last used" to disk at most this often per key

USER_ID_RE = re.compile(r"^[a-z0-9][a-z0-9._-]{0,63}$")

# Preferences: allowed keys and a validator each. Unknown keys and bad values are rejected, not stored.
START_PAGES = ["/devices", "/fiber", "/access", "/network/unreachable", "/metrics", "/chat"]
PREF_DEFAULTS: dict[str, Any] = {"chatModel": None, "startPage": "/devices", "fiberTreeSort": "worst"}
PREF_RULES: dict[str, Any] = {
  "chatModel": lambda v: v is None or (isinstance(v, str) and 0 < len(v) <= 200),
  "startPage": lambda v: v in START_PAGES,
  "fiberTreeSort": lambda v: v in ("worst", "port"),
}


class StoreError(ValueError):
  """A request the store refuses (bad user id, bad preference, key limit)."""


def user_id(name: str) -> str:
  """File-safe id from a user name ("Admin" -> "admin"). Raises StoreError if nothing usable is left."""
  uid = re.sub(r"[^a-z0-9._-]+", "-", name.strip().lower()).strip("-.")
  if not USER_ID_RE.match(uid):
    raise StoreError(f"unusable user name: {name!r}")
  return uid


def data_dir() -> Path:
  p = Path(get_settings().user_data_dir)
  return p if p.is_absolute() else (BACKEND_DIR / p).resolve()


def _path(uid: str) -> Path:
  if not USER_ID_RE.match(uid):  # never build a path from anything but a checked id
    raise StoreError(f"bad user id: {uid!r}")
  return data_dir() / f"{uid}.json"


def _now() -> str:
  return datetime.now(UTC).isoformat(timespec="seconds")


def _default(uid: str, name: str) -> dict[str, Any]:
  return {"version": SCHEMA_VERSION, "id": uid, "name": name, "email": None, "prefs": {}, "mcp_keys": []}


def _read(uid: str, name: str) -> dict[str, Any]:
  f = _path(uid)
  try:
    data = json.loads(f.read_text(encoding="utf-8"))
  except FileNotFoundError:
    return _default(uid, name)
  except (OSError, json.JSONDecodeError) as e:
    # Do not silently replace a damaged file with defaults on the next write: fail loudly instead.
    raise RuntimeError(f"cannot read user file {f}: {e}") from e
  base = _default(uid, name)
  base.update(data)
  return base


def _write(uid: str, data: dict[str, Any]) -> None:
  f = _path(uid)
  f.parent.mkdir(parents=True, exist_ok=True)
  fd, tmp = tempfile.mkstemp(prefix=f".{uid}.", suffix=".tmp", dir=f.parent)
  try:
    with os.fdopen(fd, "w", encoding="utf-8") as out:
      json.dump(data, out, ensure_ascii=False, indent=2)
      out.flush()
      os.fsync(out.fileno())
    os.replace(tmp, f)
  except BaseException:
    Path(tmp).unlink(missing_ok=True)
    raise


_locks: dict[str, asyncio.Lock] = {}


def _lock(uid: str) -> asyncio.Lock:
  return _locks.setdefault(uid, asyncio.Lock())


def public(data: dict[str, Any]) -> dict[str, Any]:
  """The user record as the API returns it: preferences filled with defaults, keys without hashes."""
  prefs = {**PREF_DEFAULTS, **{k: v for k, v in data.get("prefs", {}).items() if k in PREF_RULES}}
  return {
    "id": data["id"], "name": data["name"], "email": data.get("email"), "prefs": prefs,
    "mcp_keys": [public_key(k) for k in data.get("mcp_keys", [])],
  }


def public_key(k: dict[str, Any]) -> dict[str, Any]:
  last = _last_used_pending.get(k["hash"], k.get("last_used"))
  return {"id": k["id"], "name": k["name"], "prefix": k["prefix"], "created": k["created"], "last_used": last}


async def get(name: str) -> dict[str, Any]:
  uid = user_id(name)
  return await asyncio.to_thread(_read, uid, name)


async def update_profile(name: str, *, display_name: str | None = None, email: str | None = None,
                         set_email: bool = False) -> dict[str, Any]:
  uid = user_id(name)
  async with _lock(uid):
    data = await asyncio.to_thread(_read, uid, name)
    if display_name is not None:
      data["name"] = display_name
    if set_email:
      data["email"] = email
    await asyncio.to_thread(_write, uid, data)
  return data


async def update_prefs(name: str, patch: dict[str, Any]) -> dict[str, Any]:
  bad = [k for k, v in patch.items() if k not in PREF_RULES or not PREF_RULES[k](v)]
  if bad:
    raise StoreError(f"invalid preference(s): {', '.join(sorted(bad))}")
  uid = user_id(name)
  async with _lock(uid):
    data = await asyncio.to_thread(_read, uid, name)
    prefs = data.setdefault("prefs", {})
    for k, v in patch.items():
      if v == PREF_DEFAULTS[k]:
        prefs.pop(k, None)  # store only what differs from the default
      else:
        prefs[k] = v
    await asyncio.to_thread(_write, uid, data)
  return data


# ---- MCP keys ---------------------------------------------------------------------------------------------------------

def hash_key(key: str) -> str:
  return "sha256:" + hashlib.sha256(key.encode()).hexdigest()


# hash -> (user id, key id). Rebuilt from the files at startup, kept in step by create/revoke.
_index: dict[str, tuple[str, str]] = {}
_index_lock = threading.Lock()
# "last used" times not yet written to disk, and when each key was last flushed.
_last_used_pending: dict[str, str] = {}
_last_flushed: dict[str, float] = {}


def load_index() -> int:
  """Read every user file and index its key hashes. Returns the number of keys."""
  idx: dict[str, tuple[str, str]] = {}
  d = data_dir()
  if d.is_dir():
    for f in d.glob("*.json"):
      try:
        data = json.loads(f.read_text(encoding="utf-8"))
      except (OSError, json.JSONDecodeError) as e:
        log.error("skipping unreadable user file %s: %s", f, e)
        continue
      for k in data.get("mcp_keys", []):
        idx[k["hash"]] = (data["id"], k["id"])
  with _index_lock:
    _index.clear()
    _index.update(idx)
  return len(idx)


def has_keys() -> bool:
  return bool(_index)


def check_key(given: str) -> tuple[str, str] | None:
  """(user id, key id) for a valid user key, else None. Marks the key as used."""
  if not given.startswith(KEY_PREFIX):
    return None
  h = hash_key(given)
  with _index_lock:
    hit = next((v for k, v in _index.items() if hmac.compare_digest(k, h)), None)
  if hit:
    _last_used_pending[h] = _now()
  return hit


async def flush_last_used(force: bool = False) -> None:
  """Write pending "last used" times, at most once per LAST_USED_FLUSH_S per key unless forced."""
  now = time.monotonic()
  due = [h for h in list(_last_used_pending) if force or now - _last_flushed.get(h, 0) >= LAST_USED_FLUSH_S]
  by_user: dict[str, list[str]] = {}
  for h in due:
    owner = _index.get(h)
    if owner:
      by_user.setdefault(owner[0], []).append(h)
    else:
      _last_used_pending.pop(h, None)  # revoked meanwhile
  for uid, hashes in by_user.items():
    async with _lock(uid):
      data = await asyncio.to_thread(_read, uid, uid)
      for k in data.get("mcp_keys", []):
        if k["hash"] in hashes:
          k["last_used"] = _last_used_pending.get(k["hash"], k.get("last_used"))
      await asyncio.to_thread(_write, uid, data)
    for h in hashes:
      _last_used_pending.pop(h, None)
      _last_flushed[h] = now


async def create_key(name: str, label: str) -> tuple[dict[str, Any], str]:
  """New key for this user. Returns (public key record, the full key: shown once, never stored)."""
  label = label.strip()
  if not 0 < len(label) <= 60:
    raise StoreError("key name must be 1-60 characters")
  uid = user_id(name)
  key = KEY_PREFIX + secrets.token_urlsafe(32)
  rec = {"id": "k_" + secrets.token_hex(4), "name": label, "prefix": key[:8], "hash": hash_key(key),
         "created": _now(), "last_used": None}
  async with _lock(uid):
    data = await asyncio.to_thread(_read, uid, name)
    keys = data.setdefault("mcp_keys", [])
    if len(keys) >= MAX_KEYS:
      raise StoreError(f"at most {MAX_KEYS} keys per user: revoke one first")
    keys.append(rec)
    await asyncio.to_thread(_write, uid, data)
  with _index_lock:
    _index[rec["hash"]] = (uid, rec["id"])
  return public_key(rec), key


async def revoke_key(name: str, key_id: str) -> bool:
  uid = user_id(name)
  async with _lock(uid):
    data = await asyncio.to_thread(_read, uid, name)
    keys = data.get("mcp_keys", [])
    gone = [k for k in keys if k["id"] == key_id]
    if not gone:
      return False
    data["mcp_keys"] = [k for k in keys if k["id"] != key_id]
    await asyncio.to_thread(_write, uid, data)
  with _index_lock:
    for k in gone:
      _index.pop(k["hash"], None)
      _last_used_pending.pop(k["hash"], None)
  return True
