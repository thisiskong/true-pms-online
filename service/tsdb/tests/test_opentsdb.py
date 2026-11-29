"""TSDB_BACKEND=opentsdb against a fake OpenTSDB (httpx.MockTransport): no network needed."""
import json
import os

import httpx
import pytest

from tsdb import config


def fake_opentsdb(request: httpx.Request) -> httpx.Response:
  path = request.url.path
  if path == "/api/version":
    return httpx.Response(200, json={"version": "2.4.1-TEST"})
  if path == "/api/suggest":
    t = request.url.params["type"]
    return httpx.Response(200, json={"metrics": ["out_bw", "in_bw"], "tagk": ["ip", "intf"], "tagv": ["10.0.0.1"]}[t])
  if path == "/api/query":
    body = json.loads(request.content)
    (sq,) = body["queries"]   # the service sends one sub-query per request
    assert "tags" not in sq, "tags must be sent as filters: OpenTSDB ignores tags when filters is present"
    if sq["metric"] == "nosuch":
      return httpx.Response(400, json={"error": {"code": 400, "message": "No such name for 'metrics': 'nosuch'"}})
    if sq["aggregator"] == "bogus":
      return httpx.Response(400, json={"error": {"code": 400, "message": "No such aggregation function: bogus"}})
    tags = {f["tagk"]: f["filter"] for f in sq["filters"]}
    res = {"metric": sq["metric"], "tags": tags, "aggregateTags": [], "dps": {"1000": 1.5, "2000": "NaN"}}
    if body.get("showQuery"):
      res["query"] = {**sq, "index": 0}   # OpenTSDB numbers within the request it got
    return httpx.Response(200, json=[res])
  return httpx.Response(404, json={"error": {"code": 404, "message": "Endpoint not found"}})


@pytest.fixture
def api():
  os.environ["TSDB_BACKEND"] = "opentsdb"
  os.environ["OPENTSDB_URL"] = "http://opentsdb.test:4242"
  config.get_settings.cache_clear()
  from fastapi.testclient import TestClient

  from tsdb.main import app
  from tsdb.store import get_store
  with TestClient(app) as client:
    store = get_store()
    store.client = httpx.AsyncClient(base_url=store.url, transport=httpx.MockTransport(fake_opentsdb))
    yield client
  for k in ("TSDB_BACKEND", "OPENTSDB_URL"):
    os.environ.pop(k, None)
  config.get_settings.cache_clear()


def test_health_reports_opentsdb(api):
  r = api.get("/api/health").json()
  assert r["status"] == "ok" and r["backend"] == "opentsdb" and r["version"] == "2.4.1-TEST"
  assert r["database"] == "opentsdb.test:4242"


def test_query_index_nan_and_unknown_metric(api):
  r = api.post("/api/query", json={"start": "1h-ago", "showQuery": True, "queries": [
    {"metric": "nosuch", "aggregator": "sum"},
    {"metric": "in_bw", "aggregator": "sum", "tags": {"ip": "10.0.0.1"}},
  ]})
  assert r.status_code == 200
  (res,) = r.json()
  assert res["query"]["index"] == 1                 # the caller's position, not OpenTSDB's
  assert res["dps"] == {"1000": 1.5, "2000": None}  # "NaN" -> null
  assert res["tags"] == {"ip": "10.0.0.1"}          # tags went upstream as a filter


def test_get_form_and_rejection(api):
  r = api.get("/api/query", params={"start": "1h-ago", "m": "sum:in_bw{ip=10.0.0.1}"})
  assert r.status_code == 200 and r.json()[0]["tags"] == {"ip": "10.0.0.1"}
  r = api.post("/api/query", json={"start": "1h-ago", "queries": [{"metric": "in_bw", "aggregator": "bogus"}]})
  assert r.status_code == 400 and "bogus" in r.json()["error"]["message"]


def test_point_limit(api):
  from tsdb.config import get_settings
  get_settings().tsdb_max_points = 1
  r = api.post("/api/query", json={"start": "1h-ago", "queries": [{"metric": "in_bw", "aggregator": "sum"}]})
  assert r.status_code == 400 and "limit 1" in r.json()["error"]["message"]


def test_stats_and_suggest(api):
  s = api.get("/api/stats").json()
  assert s["backend"] == "opentsdb" and s["rows"] is None and s["disk_bytes"] is None
  assert [m["metric"] for m in s["metrics"]] == ["in_bw", "out_bw"]
  assert s["metrics"][0]["tag_keys"] == ["intf", "ip"] and s["metrics"][0]["series"] is None
  assert api.get("/api/suggest", params={"type": "tagv", "tagk": "ip"}).json() == ["10.0.0.1"]


def test_ingest_is_not_available(api):
  r = api.post("/api/ingest", content=b"in_bw 1 1 ip=10.0.0.1")
  assert r.status_code == 501


def test_upstream_down_is_502(api):
  from tsdb.store import get_store

  def down(request):
    raise httpx.ConnectError("refused")
  store = get_store()
  store.client = httpx.AsyncClient(base_url=store.url, transport=httpx.MockTransport(down))
  assert api.get("/api/health").status_code == 503
  r = api.post("/api/query", json={"start": "1h-ago", "queries": [{"metric": "in_bw", "aggregator": "sum"}]})
  assert r.status_code == 502
