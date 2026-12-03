"""Fiber health filtered by a worklist / region / province / vendor, against the real ml/out run files and pmsonline.
Skipped when there is no fiber run or no database."""
import pytest
from httpx import ASGITransport, AsyncClient

from app import db
from app.api.me import current_user
from app.lists import db as lists_db
from app.main import api
from app.queries import fiber, fiber_scope
from app.queries.fiber import _query, _sql_path
from app.queries.fiber_scope import Scope

OWNER = "pytest-fiber-scope"


@pytest.fixture
async def run():
  try:
    r = fiber.get_run(None)
  except fiber.RunNotFound:
    pytest.skip("no fiber-score run in ml/out")
  try:
    await db.open_pool()
  except Exception as e:  # pragma: no cover
    pytest.skip(f"database unreachable: {e}")
  yield r
  await db.close_pool()


async def test_whole_network_scope_reproduces_the_report(run):
  """Same definitions as the batch report: an all-OLT scope must give the report's figures exactly."""
  uni = await fiber_scope.universe(run)
  mine = await fiber_scope._counts(run, Scope(frozenset(uni)))
  rep = fiber.summary(None)
  rows_without_device = (await _query(f"SELECT count(*) AS n FROM read_parquet('{_sql_path(run.scores)}') WHERE device IS NULL"))[0]["n"]
  assert mine["onus"] + rows_without_device == rep["onus"]
  if rows_without_device == 0:
    assert mine["bad_onus"] == rep["bad_onus"]
    assert mine["attributed"] == rep["attributed"]
    assert mine["histogram"] == rep["histogram"]
    assert mine["unscored_onus"] == rep["unscored_onus"]
    assert mine["mean_conf"] == pytest.approx(rep["mean_conf"], abs=0.001)
    assert mine["global_bad_rate"] == pytest.approx(rep["global_bad_rate"], abs=1e-5)
  assert mine["suspects"] == {k: rep["suspects"].get(k, 0) for k in fiber.LEVELS}


async def _two_olts_with_suspects(run) -> list[str]:
  rows = await fiber.suspects_all(run, "l1")
  names = list(dict.fromkeys(r["device"] for r in rows if r.get("device_id")))[:2]
  if not names:
    pytest.skip("no L1 suspects with a known OLT")
  return names


async def test_device_scope_counts_and_suspects(run):
  names = await _two_olts_with_suspects(run)
  scope = Scope(frozenset(names))
  mine = await fiber_scope._counts(run, scope)
  direct = (await _query(
    f"SELECT count(*) AS n, count(*) FILTER (WHERE bad) AS b FROM read_parquet('{_sql_path(run.scores)}') WHERE device IN (SELECT unnest(?::VARCHAR[]))",
    [names]))[0]
  assert (mine["onus"], mine["bad_onus"]) == (direct["n"], direct["b"])
  assert sum(mine["histogram"].values()) == mine["onus"] - mine["unscored_onus"]
  ok = await fiber_scope.suspect_filter(run, scope)
  l1 = [r for r in await fiber.suspects_all(run, "l1") if ok(r)]
  assert l1 and {r["device"] for r in l1} <= set(names) and mine["suspects"]["l1"] == len(l1)


async def test_port_scope_keeps_only_its_l1(run):
  sus = next(r for r in await fiber.suspects_all(run, "l1") if r.get("device_id"))
  ports = (await fiber_scope.ports_of_l1(run, {(sus["device"], sus["l1name"])}))[(sus["device"], sus["l1name"])]
  scope = Scope(frozenset([sus["device"]]), frozenset((sus["device"], p) for p in ports))
  ok = await fiber_scope.suspect_filter(run, scope)
  l1 = [r for r in await fiber.suspects_all(run, "l1") if ok(r)]
  assert [(r["device"], r["l1name"]) for r in l1] == [(sus["device"], sus["l1name"])]
  l2 = [r for r in await fiber.suspects_all(run, "l2") if ok(r)]
  assert all(r["l1name"] == sus["l1name"] for r in l2)
  mine = await fiber_scope._counts(run, scope)
  assert mine["onus"] == sus["n_onu"] or len(ports) > 1   # one port: exactly the L1's ONUs


# ---------------------------------------------------------------- HTTP

@pytest.fixture
async def client(run):
  api.dependency_overrides[current_user] = lambda: OWNER
  lists_on = await lists_db.open_pool() is not None
  async with AsyncClient(transport=ASGITransport(app=api), base_url="http://t") as c:
    if lists_on:
      await _cleanup(c)
    yield c, lists_on
    if lists_on:
      await _cleanup(c)
  api.dependency_overrides.pop(current_user, None)
  if lists_on:
    await lists_db.close_pool()


async def _cleanup(c: AsyncClient) -> None:
  for lst in (await c.get("/api/lists")).json():
    await c.delete(f"/api/lists/{lst['id']}")


async def test_summary_unfiltered_has_facets_and_no_scope(client):
  c, _ = client
  s = (await c.get("/api/fiber/summary")).json()
  assert s["scope"] is None and s["network"] is None and s["facets"]["province"]


async def test_province_filter_scopes_every_endpoint(client, run):
  c, _ = client
  prov = (await c.get("/api/fiber/summary")).json()["facets"]["province"][0]
  s = (await c.get("/api/fiber/summary", params={"province": prov["value"]})).json()
  assert s["scope"]["olts"] == prov["count"] and s["network"]["onus"] > s["onus"] > 0
  assert s["facets"]["province"][0]["value"] == prov["value"] or any(f["value"] == prov["value"] for f in s["facets"]["province"])
  sus = (await c.get("/api/fiber/suspects", params={"level": "l2", "province": prov["value"], "size": 200})).json()
  assert sus["total"] == s["suspects"]["l2"] and all(r["province"] == prov["value"] for r in sus["items"])
  assert sus["list_type"] == "ponport" and all("list_keys" in r for r in sus["items"])
  onus = (await c.get("/api/fiber/onus", params={"attributed_to": "drop", "province": prov["value"], "size": 50})).json()
  assert onus["total"] == s["attributed"].get("drop", 0) and all(r["province"] == prov["value"] for r in onus["items"])
  keys = (await c.get("/api/fiber/suspects/keys", params={"level": "device", "province": prov["value"]})).json()
  assert keys["type"] == "device" and keys["rows"] == s["suspects"]["device"]


async def test_worklist_scope_and_save_suspects_as_list(client, run):
  c, lists_on = client
  if not lists_on:
    pytest.skip("pms_app database not configured")
  names = await _two_olts_with_suspects(run)
  ids = [r["id"] for r in await db.fetch("SELECT DISTINCT ON (name) id FROM device WHERE name = ANY($1::text[]) ORDER BY name, lastseen DESC NULLS LAST", names)]
  lst = (await c.post("/api/lists", json={"name": "fiber scope", "type": "device", "keys": [str(i) for i in ids]})).json()
  s = (await c.get("/api/fiber/summary", params={"list": lst["id"]})).json()
  assert s["scope"]["list"]["name"] == "fiber scope" and s["scope"]["list"]["with_fiber"] == len(ids)
  assert s["scope"]["olts"] == len(names)

  # phase 3: L1 suspects in the list -> a PON-port list
  k = (await c.get("/api/fiber/suspects/keys", params={"level": "l1", "list": lst["id"]})).json()
  assert k["type"] == "ponport" and k["keys"] and all(x.split("/")[0] in {str(i) for i in ids} for x in k["keys"])
  ports = (await c.post("/api/lists", json={"name": "fiber ports", "type": "ponport", "keys": k["keys"]})).json()
  s2 = (await c.get("/api/fiber/summary", params={"list": ports["id"]})).json()
  assert s2["suspects"]["l1"] == k["rows"] and s2["scope"]["list"]["type"] == "ponport"

  assert (await c.get("/api/fiber/summary", params={"list": 999999999})).status_code == 404
