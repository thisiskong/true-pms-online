import logging
import tomllib
from importlib.metadata import PackageNotFoundError, version
from pathlib import Path
from typing import Annotated, Any

from fastapi import APIRouter, Depends

from app import db
from app.config import get_settings
from app.api.devices import device_filters
from app.queries import access, fiber, stats
from app.users import store as users
from app.queries.devices import DeviceFilters

router = APIRouter(prefix="/api", tags=["stats"])
log = logging.getLogger(__name__)

def _app_version() -> str | None:
  try:
    return version("pms-proto-backend")
  except PackageNotFoundError:  # run from the checkout (uv run), not installed: read pyproject.toml
    try:
      with open(Path(__file__).resolve().parents[2] / "pyproject.toml", "rb") as f:
        return tomllib.load(f).get("project", {}).get("version")
    except OSError:
      return None


APP_VERSION = _app_version()


@router.get("/stats/overview")
async def overview() -> dict[str, Any]:
  return await stats.fleet_overview()


@router.get("/stats/kpis")
async def kpis(f: Annotated[DeviceFilters, Depends(device_filters)]) -> dict[str, Any]:
  """KPI cards for the device list, over the devices matching the given filters."""
  return await stats.kpis(f)


@router.get("/health")
async def health() -> dict[str, Any]:
  try:
    ok = await db.fetchval("SELECT 1") == 1
  except Exception:
    ok = False
  return {"status": "ok" if ok else "degraded", "db": ok}


@router.get("/meta")
async def meta() -> dict[str, Any]:
  """App facts for the header and the profile menu's About section."""
  s = get_settings()
  runs = fiber.list_runs()
  try:
    tickets = await access.ticket_range()
  except Exception as e:  # the About box should not fail because one table is unreachable
    log.warning("ticket range unavailable: %s", e)
    tickets = {"data_from": None, "data_to": None}
  return {
    "chat_provider": s.llm_provider, "chat_model": s.active_chat_model, "chat_configured": s.chat_configured,
    "version": APP_VERSION, "mcp_enabled": bool(s.mcp_token_list) or users.has_keys(),
    "fiber_latest_run": runs[0].iso if runs else None, "fiber_runs": len(runs),
    "tickets_from": tickets.get("data_from"), "tickets_to": tickets.get("data_to"),
  }
