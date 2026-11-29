"""Reboot history: window counts and flags (no DB), then the query and API against the real DB (skipped if unreachable)."""
from datetime import datetime, timedelta

import pytest
from httpx import ASGITransport, AsyncClient

from app import db
from app.main import api
from app.queries import reboots
from app.queries.models import BKK, RebootEvent

NOW = datetime(2026, 11, 29, 12, 0, tzinfo=BKK)


def ev(hours_ago: float) -> RebootEvent:
  return RebootEvent(boot_time=NOW - timedelta(hours=hours_ago), detected_at=NOW, method="engine_boots",
                     method_text="SNMP boot counter", suspected=False, ran_seconds=None, ran_text=None)


def summary(*hours_ago: float):
  return reboots.summarize(1, "10.0.0.1", [ev(h) for h in sorted(hours_ago)], None, NOW.replace(tzinfo=None))


def test_counts_by_window():
  s = summary(1, 30, 24 * 10, 24 * 60, 24 * 200)
  assert s.counts == {"24h": 1, "7d": 2, "30d": 3, "90d": 4} and s.total == 5


def test_flags():
  assert summary().flag is None
  assert summary(1, 24 * 20).flag is None
  assert summary(1, 24 * 10, 24 * 20).flag == "frequent"
  loop = summary(24 * 5, 24 * 5 + 2, 24 * 5 + 20)   # three inside one day, five days ago
  assert loop.flag == "boot_loop" and loop.max_in_24h_30d == 3
  assert summary(24 * 40, 24 * 40 + 1, 24 * 40 + 2).flag is None   # a loop older than 30 days no longer flags


def test_near_repeats_merge_into_one():
  t = datetime(2026, 11, 8, 10, 0, tzinfo=BKK)
  row = lambda m, det: {"boot_time": t + timedelta(minutes=m), "detected_at": t + timedelta(minutes=det),
                        "detection_method": "boot_datetime"}
  out = reboots.merge_repeats([row(0, 15), row(1.5, 30), row(4, 10), row(6, 45), row(20, 60)])
  # 0, 1.5 and 4 min are one reboot (latest boot time, earliest detection); 6 min starts a new one
  assert [o["boot_time"] for o in out] == [t + timedelta(minutes=m) for m in (4, 6, 20)]
  assert out[0]["detected_at"] == t + timedelta(minutes=10) and out[0]["ran"] is None
  assert out[1]["ran"] == timedelta(minutes=2) and out[2]["ran"] == timedelta(minutes=14)


def test_future_boot_times_are_not_counted():
  assert summary(-5).counts["24h"] == 0


# ---- against the database ------------------------------------------------------------------------------------------

@pytest.fixture
async def client():
  try:
    await db.open_pool()
    has = await db.fetchval("SELECT to_regclass('public.device_reboot_event') IS NOT NULL")
  except Exception as e:  # pragma: no cover
    pytest.skip(f"database unreachable: {e}")
  if not has:
    await db.close_pool()
    pytest.skip("no device_reboot_event table")
  async with AsyncClient(transport=ASGITransport(app=api), base_url="http://t") as c:
    yield c
  await db.close_pool()


async def test_repeated_records_count_once(client):
  row = await db.fetchrow(
    """SELECT d.id, count(*) AS n, count(DISTINCT e.boot_time) AS distinct_boots
       FROM device_reboot_event e JOIN device d ON d.ip = e.ip
       GROUP BY d.id HAVING count(*) > count(DISTINCT e.boot_time) ORDER BY count(*) DESC LIMIT 1""")
  if row is None:
    pytest.skip("no repeated reboot records in this database")
  h = (await client.get(f"/api/devices/{row['id']}/reboots")).json()
  assert 0 < h["total"] <= row["distinct_boots"] < row["n"]
  boots = [datetime.fromisoformat(i["boot_time"]) for i in h["items"]]
  assert boots == sorted(boots, reverse=True)
  assert all(a > b for a, b in zip(boots, boots[1:]))


async def test_ran_is_time_since_previous_reboot(client):
  dev = await db.fetchval(
    """SELECT d.id FROM device_reboot_event e JOIN device d ON d.ip = e.ip
       GROUP BY d.id HAVING count(DISTINCT e.boot_time) BETWEEN 3 AND 50 LIMIT 1""")
  if dev is None:
    pytest.skip("no device with several reboots")
  h = (await client.get(f"/api/devices/{dev}/reboots")).json()
  items = h["items"]
  assert h["history_from"] and items[-1]["ran_seconds"] is None
  for newer, older in zip(items, items[1:]):
    gap = datetime.fromisoformat(newer["boot_time"]) - datetime.fromisoformat(older["boot_time"])
    assert newer["ran_seconds"] == int(gap.total_seconds())


async def test_device_without_reboots_and_unknown_device(client):
  dev = await db.fetchval(
    "SELECT d.id FROM device d WHERE NOT EXISTS (SELECT 1 FROM device_reboot_event e WHERE e.ip = d.ip) LIMIT 1")
  h = (await client.get(f"/api/devices/{dev}/reboots")).json()
  assert h["available"] and h["total"] == 0 and h["items"] == [] and h["flag"] is None
  assert (await client.get("/api/devices/-1/reboots")).status_code == 404


async def test_missing_table_gives_empty_history(monkeypatch):
  import asyncpg

  async def fetchrow(sql, *a):
    return {"ip": "10.0.0.1"}

  async def missing(*a, **k):
    raise asyncpg.UndefinedTableError("relation \"device_reboot_event\" does not exist")

  monkeypatch.setattr(reboots.db, "fetchrow", fetchrow)
  monkeypatch.setattr(reboots.db, "fetchval", missing)
  monkeypatch.setattr(reboots.db, "fetch", missing)
  reboots.history_from.cache_clear()
  h = await reboots.device_reboots(1)
  reboots.history_from.cache_clear()
  assert h is not None and not h.available and h.total == 0 and h.items == []
