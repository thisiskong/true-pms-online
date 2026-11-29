"""The current user's profile, preferences and MCP API keys (stored per user in JSON files, see app/users/store.py).

There is no sign-in yet: every request is the configured default user (DEFAULT_USER_NAME, "admin"), and anyone who
can open the app can create MCP keys as that user. Sign-in only has to change current_user().
"""
from typing import Annotated, Any

from fastapi import APIRouter, Depends, HTTPException
from pydantic import BaseModel, Field

from app.config import get_settings
from app.users import store

router = APIRouter(prefix="/api/me", tags=["me"])


def current_user() -> str:
  return get_settings().default_user_name


User = Annotated[str, Depends(current_user)]


def _meta() -> dict[str, Any]:
  return {"authenticated": False, "max_keys": store.MAX_KEYS}


def _bad(e: store.StoreError) -> HTTPException:
  return HTTPException(422, str(e))


@router.get("")
async def me(user: User) -> dict[str, Any]:
  return {**store.public(await store.get(user)), **_meta()}


class ProfilePatch(BaseModel):
  name: str | None = Field(None, min_length=1, max_length=80)
  email: str | None = Field(None, max_length=200, pattern=r"^$|^[^@\s]+@[^@\s]+\.[^@\s]+$")


@router.patch("")
async def update_me(body: ProfilePatch, user: User) -> dict[str, Any]:
  fields = body.model_fields_set
  email = (body.email or None) if "email" in fields else None
  data = await store.update_profile(user, display_name=body.name.strip() if body.name else None,
                                    email=email, set_email="email" in fields)
  return {**store.public(data), **_meta()}


@router.patch("/prefs")
async def update_prefs(patch: dict[str, Any], user: User) -> dict[str, Any]:
  try:
    data = await store.update_prefs(user, patch)
  except store.StoreError as e:
    raise _bad(e) from e
  return store.public(data)["prefs"]


@router.get("/mcp-keys")
async def list_keys(user: User) -> list[dict[str, Any]]:
  return store.public(await store.get(user))["mcp_keys"]


class NewKey(BaseModel):
  name: str = Field(min_length=1, max_length=60)


@router.post("/mcp-keys", status_code=201)
async def create_key(body: NewKey, user: User) -> dict[str, Any]:
  try:
    rec, key = await store.create_key(user, body.name)
  except store.StoreError as e:
    raise _bad(e) from e
  return {**rec, "key": key}


@router.delete("/mcp-keys/{key_id}", status_code=204)
async def revoke_key(key_id: str, user: User) -> None:
  if not await store.revoke_key(user, key_id):
    raise HTTPException(404, "no such key")
