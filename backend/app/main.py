"""Entry point: `uv run uvicorn app.main:app --port 8000`.

`app` is a small ASGI dispatcher:
  /mcp        -> MCP Streamable HTTP server (bearer token required)
  everything  -> FastAPI (REST API, chat SSE, read-only /tsdb proxy, and the built React app if frontend/dist exists)
"""
import asyncio
import hmac
import json
import logging
from contextlib import asynccontextmanager
from pathlib import Path
from typing import Any

from fastapi import FastAPI
from fastapi.middleware.cors import CORSMiddleware
from fastapi.responses import FileResponse, JSONResponse, Response
from fastapi.staticfiles import StaticFiles
from mcp.server.transport_security import TransportSecuritySettings

from app import db
from app.api import access, board, chat, devices, fiber, interfaces, lists, me, network, stats, tsdb_proxy
from app.config import get_settings
from app.lists import db as lists_db
from app.mcp_server.server import mcp
from app.users import store as users

logging.basicConfig(level=logging.INFO, format="%(asctime)s %(levelname)s %(name)s %(message)s")
log = logging.getLogger("app.main")

settings = get_settings()

mcp_app = mcp.streamable_http_app(
  streamable_http_path="/mcp",
  stateless_http=True,
  json_response=True,
  # Host/Origin checks are for unauthenticated localhost servers; this endpoint requires a bearer token.
  transport_security=TransportSecuritySettings(enable_dns_rebinding_protection=False),
)


@asynccontextmanager
async def lifespan(_: FastAPI):
  await db.open_pool()
  await lists_db.open_pool()   # optional: logs and carries on if APP_DB_DSN is unset or down
  log.info("MCP user keys loaded: %d", users.load_index())
  flusher = asyncio.create_task(_flush_last_used())
  async with mcp.session_manager.run():
    yield
  flusher.cancel()
  await users.flush_last_used(force=True)
  await tsdb_proxy.close()
  await lists_db.close_pool()
  await db.close_pool()


async def _flush_last_used() -> None:
  """Write MCP keys' "last used" times now and then, not on every request."""
  while True:
    await asyncio.sleep(60)
    try:
      await users.flush_last_used()
    except Exception:
      log.exception("could not save MCP key last-used times")


api = FastAPI(title="PMS Online prototype API", version="0.1.0", lifespan=lifespan)
api.add_middleware(
  CORSMiddleware, allow_origins=settings.cors_origin_list, allow_methods=["GET", "POST", "PATCH", "DELETE"], allow_headers=["*"],
)


class NoStoreApi:
  """API answers are live data: browsers must not keep and reuse them. Plain ASGI (adds one header to the response
  start), so streamed replies such as the chat pass through untouched."""

  def __init__(self, app: Any) -> None:
    self.app = app

  async def __call__(self, scope: dict[str, Any], receive: Any, send: Any) -> None:
    if scope["type"] != "http" or not scope.get("path", "").startswith("/api/"):
      return await self.app(scope, receive, send)

    async def send_no_store(message: dict[str, Any]) -> None:
      if message["type"] == "http.response.start":
        headers = list(message.get("headers") or [])
        if not any(k.lower() == b"cache-control" for k, _ in headers):
          headers.append((b"cache-control", b"no-store"))
        message = {**message, "headers": headers}
      await send(message)

    await self.app(scope, receive, send_no_store)


api.add_middleware(NoStoreApi)
api.include_router(devices.router)
api.include_router(stats.router)
api.include_router(me.router)
api.include_router(fiber.router)
api.include_router(access.router)
api.include_router(network.router)
api.include_router(interfaces.router)
api.include_router(board.router)
api.include_router(lists.router)
api.include_router(chat.router)
api.include_router(tsdb_proxy.router)  # before the SPA catch-all below

# Serve the production React build (frontend/dist) when present; SPA fallback to index.html.
DIST = Path(__file__).resolve().parents[2] / "frontend" / "dist"
if DIST.is_dir():
  api.mount("/assets", StaticFiles(directory=DIST / "assets"), name="assets")

  @api.get("/{path:path}", include_in_schema=False)
  async def spa(path: str) -> Response:
    if path == "api" or path.startswith("api/"):
      # An unknown API path is an error, not the app page: a 200 HTML reply here gets cached by browsers as the answer.
      return JSONResponse({"detail": "Not Found"}, status_code=404)
    f = DIST / path
    if path and f.is_file() and DIST in f.resolve().parents:
      return FileResponse(f)
    # The page itself must not be cached, or a browser keeps an old build after a deploy.
    return FileResponse(DIST / "index.html", headers={"Cache-Control": "no-cache"})


async def _deny(send: Any, status: int, msg: str) -> None:
  body = json.dumps({"error": msg}).encode()
  await send({"type": "http.response.start", "status": status, "headers": [
    (b"content-type", b"application/json"), (b"www-authenticate", b'Bearer realm="pms-mcp"'),
  ]})
  await send({"type": "http.response.body", "body": body})


def _token_owner(scope: dict[str, Any]) -> str | None:
  """Who the bearer token belongs to: a user's MCP key ("admin/k_1a2b") or a shared MCP_TOKENS entry ("shared"),
  else None."""
  auth = dict(scope.get("headers") or []).get(b"authorization", b"").decode()
  if not auth.lower().startswith("bearer "):
    return None
  given = auth[7:].strip()
  if not given:
    return None
  if hit := users.check_key(given):
    return f"{hit[0]}/{hit[1]}"
  if any(hmac.compare_digest(given, t) for t in settings.mcp_token_list):
    return "shared"
  return None


async def app(scope: dict[str, Any], receive: Any, send: Any) -> None:
  path = scope.get("path", "")
  if scope["type"] == "http" and (path == "/mcp" or path.startswith("/mcp/")):
    if not settings.mcp_token_list and not users.has_keys():
      return await _deny(send, 503, "MCP endpoint disabled: set MCP_TOKENS or create a key on the profile page")
    owner = _token_owner(scope)
    if owner is None:
      return await _deny(send, 401, "missing or invalid bearer token")
    log.info("MCP %s %s by %s", scope.get("method"), path, owner)
    return await mcp_app(scope, receive, send)
  await api(scope, receive, send)
