"""Per-user JSON store, /api/me endpoints and MCP user keys. Uses a temp data dir; no database needed."""
import asyncio
import json

import pytest
from httpx import ASGITransport, AsyncClient

from app import main
from app.config import get_settings
from app.main import api
from app.users import store


@pytest.fixture(autouse=True)
def data_dir(tmp_path, monkeypatch):
  monkeypatch.setattr(get_settings(), "user_data_dir", str(tmp_path))
  monkeypatch.setattr(get_settings(), "default_user_name", "admin")
  store.load_index()
  yield tmp_path
  store.load_index()


@pytest.fixture
async def client():
  async with AsyncClient(transport=ASGITransport(app=api), base_url="http://t") as c:
    yield c


def test_user_id_is_file_safe():
  assert store.user_id("Admin") == "admin"
  assert store.user_id("Jane Doe") == "jane-doe"
  for bad in ["", "..", "///"]:
    with pytest.raises(store.StoreError):
      store.user_id(bad)
  with pytest.raises(store.StoreError):
    store._path("../etc")  # paths are only ever built from checked ids


async def test_defaults_without_file(client, data_dir):
  r = (await client.get("/api/me")).json()
  assert r["name"] == "admin" and r["email"] is None and r["mcp_keys"] == []
  assert r["prefs"] == store.PREF_DEFAULTS and r["authenticated"] is False
  assert not any(data_dir.iterdir())  # reading never creates the file


async def test_profile_and_prefs_saved_to_json(client, data_dir):
  r = await client.patch("/api/me", json={"name": "Network Admin", "email": "noc@example.com"})
  assert r.status_code == 200 and r.json()["name"] == "Network Admin"
  r = await client.patch("/api/me/prefs", json={"startPage": "/fiber", "fiberTreeSort": "port"})
  assert r.json() == {**store.PREF_DEFAULTS, "startPage": "/fiber", "fiberTreeSort": "port"}
  saved = json.loads((data_dir / "admin.json").read_text(encoding="utf-8"))
  assert saved["email"] == "noc@example.com" and saved["prefs"] == {"startPage": "/fiber", "fiberTreeSort": "port"}
  # back to the default: dropped from the file
  await client.patch("/api/me/prefs", json={"fiberTreeSort": "worst"})
  saved = json.loads((data_dir / "admin.json").read_text(encoding="utf-8"))
  assert saved["prefs"] == {"startPage": "/fiber"}
  # clearing the email
  assert (await client.patch("/api/me", json={"email": ""})).json()["email"] is None


async def test_bad_prefs_rejected(client):
  assert (await client.patch("/api/me/prefs", json={"startPage": "/evil"})).status_code == 422
  assert (await client.patch("/api/me/prefs", json={"nope": 1})).status_code == 422
  assert (await client.patch("/api/me", json={"email": "not-an-email"})).status_code == 422


async def test_concurrent_pref_updates_all_kept(client, data_dir):
  await asyncio.gather(
    client.patch("/api/me/prefs", json={"startPage": "/metrics"}),
    client.patch("/api/me/prefs", json={"fiberTreeSort": "port"}),
    client.patch("/api/me/prefs", json={"chatModel": "m1"}),
  )
  saved = json.loads((data_dir / "admin.json").read_text(encoding="utf-8"))
  assert saved["prefs"] == {"startPage": "/metrics", "fiberTreeSort": "port", "chatModel": "m1"}


async def test_key_lifecycle(client, data_dir):
  r = await client.post("/api/me/mcp-keys", json={"name": "Laptop"})
  assert r.status_code == 201
  k = r.json()
  assert k["key"].startswith("pms_") and k["prefix"] == k["key"][:8] and k["name"] == "Laptop"
  # the secret is never stored or returned again
  raw = (data_dir / "admin.json").read_text(encoding="utf-8")
  assert k["key"] not in raw and store.hash_key(k["key"]) in raw
  listed = (await client.get("/api/me/mcp-keys")).json()
  assert [x["id"] for x in listed] == [k["id"]] and "key" not in listed[0] and "hash" not in listed[0]
  # it opens /mcp, and use is recorded
  assert store.check_key(k["key"]) == ("admin", k["id"])
  await store.flush_last_used(force=True)
  assert (await client.get("/api/me/mcp-keys")).json()[0]["last_used"]
  # survives a restart (index rebuilt from files)
  store.load_index()
  assert store.check_key(k["key"]) == ("admin", k["id"])
  # revoke
  assert (await client.delete(f"/api/me/mcp-keys/{k['id']}")).status_code == 204
  assert store.check_key(k["key"]) is None
  assert (await client.delete(f"/api/me/mcp-keys/{k['id']}")).status_code == 404


async def test_key_limit(client):
  for i in range(store.MAX_KEYS):
    assert (await client.post("/api/me/mcp-keys", json={"name": f"k{i}"})).status_code == 201
  r = await client.post("/api/me/mcp-keys", json={"name": "one too many"})
  assert r.status_code == 422 and "at most" in r.json()["detail"]


async def test_keys_created_from_any_machine(client):
  r = await client.post("/api/me/mcp-keys", json={"name": "remote"}, headers={"X-Forwarded-For": "192.168.1.50"})
  assert r.status_code == 201


async def test_mcp_token_owner(client, monkeypatch):
  k = (await client.post("/api/me/mcp-keys", json={"name": "cc"})).json()
  monkeypatch.setattr(get_settings(), "mcp_tokens", "shared-secret")
  scope = lambda v: {"headers": [(b"authorization", v.encode())]}
  assert main._token_owner(scope(f"Bearer {k['key']}")) == f"admin/{k['id']}"
  assert main._token_owner(scope("Bearer shared-secret")) == "shared"
  assert main._token_owner(scope("Bearer pms_wrong")) is None
  assert main._token_owner(scope("Bearer ")) is None
  assert main._token_owner({"headers": []}) is None
  await client.delete(f"/api/me/mcp-keys/{k['id']}")
  assert main._token_owner(scope(f"Bearer {k['key']}")) is None
