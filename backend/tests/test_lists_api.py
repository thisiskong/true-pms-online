"""/api/lists against the real pms_app (lists) and pmsonline (live data) databases; skipped if either is unreachable.
Runs as its own user, and deletes that user's lists before and after."""
import pytest
from httpx import ASGITransport, AsyncClient

from app import db
from app.api.me import current_user
from app.lists import db as lists_db
from app.main import api

OWNER = "pytest-lists"


@pytest.fixture
async def client():
  try:
    await db.open_pool()
  except Exception as e:  # pragma: no cover
    pytest.skip(f"database unreachable: {e}")
  if await lists_db.open_pool() is None:
    await db.close_pool()
    pytest.skip("pms_app database not configured or unreachable")
  api.dependency_overrides[current_user] = lambda: OWNER
  async with AsyncClient(transport=ASGITransport(app=api), base_url="http://t") as c:
    await _cleanup(c)
    yield c
    await _cleanup(c)
  api.dependency_overrides.pop(current_user, None)
  await lists_db.close_pool()
  await db.close_pool()


async def _cleanup(c: AsyncClient) -> None:
  for lst in (await c.get("/api/lists")).json():
    await c.delete(f"/api/lists/{lst['id']}")


async def test_fixed_device_list(client):
  ids = [r["id"] for r in await db.fetch("SELECT id FROM device WHERE name IS NOT NULL ORDER BY id LIMIT 2")]
  keys = [str(i) for i in ids]
  r = await client.post("/api/lists", json={"name": "chase", "type": "device", "keys": keys[:1]})
  assert r.status_code == 201, r.text
  lid = r.json()["id"]
  assert (await client.post(f"/api/lists/{lid}/items", json={"keys": keys})).json() == {"changed": 1}

  r = (await client.get(f"/api/lists/{lid}/items")).json()
  assert [i["key"] for i in r["items"]] == keys
  assert all(i["data"] and i["data"]["id"] == int(i["key"]) and i["label"] for i in r["items"])

  r = await client.patch(f"/api/lists/{lid}/items", json={"key": keys[0], "status": "working", "note": "field team A"})
  assert r.status_code == 200 and r.json()["status"] == "working"
  over = {x["id"]: x for x in (await client.get("/api/lists")).json()}[lid]
  assert over["count"] == 2 and over["working"] == 1

  has = {x["id"]: x["has"] for x in (await client.get("/api/lists/containing", params={"type": "device", "key": keys[1]})).json()}
  assert has[lid] is True
  assert (await client.post(f"/api/lists/{lid}/items/remove", json={"keys": [keys[1]]})).json() == {"changed": 1}
  assert [i["key"] for i in (await client.get(f"/api/lists/{lid}/items")).json()["items"]] == keys[:1]

  assert (await client.post(f"/api/lists/{lid}/items", json={"keys": ["999999999999"]})).status_code == 400
  assert (await client.post("/api/lists", json={"name": "chase", "type": "device"})).status_code == 400  # name taken
  assert (await client.patch(f"/api/lists/{lid}/items", json={"key": keys[1], "status": "done"})).status_code == 404


async def test_ponport_list(client):
  p = await db.fetchrow("""SELECT p.device_id, p.ponport FROM ponport p JOIN odn_onu o ON o.ponport = p.ponport
    AND o.device = (SELECT name FROM device WHERE id = p.device_id) WHERE p.ponport IS NOT NULL LIMIT 1""")
  key = f"{p['device_id']}/{p['ponport']}"
  lid = (await client.post("/api/lists", json={"name": "ports", "type": "ponport", "keys": [key]})).json()["id"]
  (item,) = (await client.get(f"/api/lists/{lid}/items")).json()["items"]
  assert item["data"]["ponport"] == p["ponport"] and item["data"]["device_name"] and item["data"]["onu_count"] > 0
  assert (await client.post(f"/api/lists/{lid}/items", json={"keys": [f"{p['device_id']}"]})).status_code == 400


async def test_smart_list_follows_the_page(client):
  # The page URL as the Reboots page has it: strings, plus paging/sorting that the list ignores.
  params = {"since_hours": "720", "page": "2", "sort": "name", "order": "asc", "region": ""}
  r = await client.post("/api/lists", json={"name": "reboots 30d", "type": "device", "kind": "smart", "view": "reboots", "params": params})
  assert r.status_code == 201, r.text
  lst = r.json()
  assert lst["params"] == {"since_hours": 720}
  lid = lst["id"]
  page = (await client.get("/api/network/reboots", params={"since_hours": 720, "size": 1})).json()
  r = (await client.get(f"/api/lists/{lid}/items")).json()
  assert len(r["items"]) == min(page["total"], 5000) and not any(i["new"] for i in r["items"])
  if len(r["items"]) < 2:
    pytest.skip("not enough reboots in the local data")

  first, second = r["items"][0]["key"], r["items"][1]["key"]
  await client.patch(f"/api/lists/{lid}/items", json={"key": second, "status": "done"})
  assert (await client.post(f"/api/lists/{lid}/items/remove", json={"keys": [first]})).json() == {"changed": 1}
  r = (await client.get(f"/api/lists/{lid}/items")).json()
  assert first not in {i["key"] for i in r["items"]} and [i["key"] for i in r["excluded"]] == [first]
  assert {i["key"]: i["status"] for i in r["items"]}[second] == "done"

  frozen = (await client.post(f"/api/lists/{lid}/freeze", json={"name": "reboots frozen"})).json()
  f = (await client.get(f"/api/lists/{frozen['id']}/items")).json()
  assert frozen["kind"] == "fixed" and [i["key"] for i in f["items"]] == [i["key"] for i in r["items"]]
  assert {i["key"]: i["status"] for i in f["items"]}[second] == "done"

  # Narrower filters: the members that drop out are "gone" since the list was last seen.
  assert (await client.patch(f"/api/lists/{lid}", json={"params": {"since_hours": 1}})).status_code == 200
  r = (await client.get(f"/api/lists/{lid}/items")).json()
  assert len(r["gone"]) > 0
  assert (await client.post("/api/lists", json={"name": "x", "type": "ponport", "kind": "smart", "view": "reboots"})).status_code == 400
