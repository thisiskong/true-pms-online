"""/api/meta: the About facts on the profile page. No database needed (meta degrades without it)."""
import pytest
from httpx import ASGITransport, AsyncClient

from app.main import api


@pytest.fixture
async def client():
  async with AsyncClient(transport=ASGITransport(app=api), base_url="http://t") as c:
    yield c


async def test_meta_has_about_fields(client):
  r = (await client.get("/api/meta")).json()
  assert {"chat_model", "chat_configured", "version", "mcp_enabled", "fiber_latest_run", "fiber_runs",
          "tickets_from", "tickets_to"} <= r.keys()
  assert isinstance(r["fiber_runs"], int) and isinstance(r["mcp_enabled"], bool)
  assert r["version"]  # from pyproject.toml when the package is not installed


async def test_api_replies_are_not_cached_and_unknown_api_paths_404(client):
  r = await client.get("/api/meta")
  assert r.headers["cache-control"] == "no-store"
  r = await client.get("/api/does-not-exist")
  assert r.status_code == 404 and r.headers["content-type"].startswith("application/json")
