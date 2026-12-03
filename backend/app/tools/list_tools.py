"""propose_worklist: the assistant drafts a worklist, the user creates it.

The tool only reads (pmsonline, through app.queries.worklist) and never imports the lists store: it checks the items
or filters and returns a draft. The chat shows the draft as a card, and the list is created only when the user clicks
"Create list", which calls POST /api/lists in the browser as that user. So the assistant stays unable to write, and a
list always has the right owner.
"""
from typing import Any, Literal

from pydantic import BaseModel, ConfigDict, Field, model_validator

from app import db
from app.queries import worklist as wl

MAX_DRAFT_ITEMS = 500   # items the model lists itself; bigger sets belong in a smart list (filters)
PREVIEW = 8
MAX_UNMATCHED_SHOWN = 20


class _In(BaseModel):
  model_config = ConfigDict(extra="forbid")


class ListItemIn(_In):
  device_id: int = Field(..., description="Device id (for a PON port: the OLT's device id)")
  ponport: str | None = Field(None, max_length=80, description="PON port name, e.g. 0-0-2-13 (type ponport)")
  l1name: str | None = Field(None, max_length=80,
    description="Type ponport only, instead of ponport: an L1 name from the fiber tools (resolved to its PON port(s))")


class ViewFilters(_In):
  """Filters of the page a smart list follows. Device filters are exact values except q."""
  q: str | None = Field(None, max_length=100, description="Substring of device name or site name, or an IP prefix")
  vendor: str | None = Field(None, max_length=50)
  model: str | None = Field(None, max_length=80)
  network: str | None = Field(None, max_length=50)
  topology: str | None = Field(None, max_length=50)
  region: str | None = Field(None, max_length=50)
  province: str | None = Field(None, max_length=80)
  sitename: str | None = Field(None, max_length=80)
  pollstatus: Literal["Enable", "Disable"] | None = None
  since_hours: int | None = Field(None, ge=1, le=720, description="view reboots: rebooted within this many hours (default 24)")
  not_seen_for_hours: int | None = Field(None, ge=1, le=720, description="view unreachable: no ping for this many hours (default 24)")
  include_never: bool | None = Field(None, description="view unreachable: include devices that never answered (default true)")


class ProposeWorklistIn(_In):
  name: str = Field(..., min_length=1, max_length=120, description="Short list name, e.g. 'Nokia OLTs สมุทรสาคร'")
  description: str = Field("", max_length=2000, description="Optional: what the list is for, where it came from")
  type: Literal["device", "ponport"] = Field(..., description="What the list holds")
  items: list[ListItemIn] | None = Field(None, max_length=MAX_DRAFT_ITEMS,
    description=f"Fixed list: the devices / PON ports, taken from tool results (at most {MAX_DRAFT_ITEMS})")
  view: Literal["devices", "reboots", "unreachable"] | None = Field(None,
    description="Smart list (type device only): follow a page's filters, so the members stay current")
  filters: ViewFilters | None = Field(None, description="Smart list: the view's filters, same values as the device tools")

  @model_validator(mode="after")
  def _one_source(self) -> "ProposeWorklistIn":
    if (self.items is None) == (self.view is None):
      raise ValueError("give either items (a fixed list) or view + filters (a smart list)")
    if self.view is not None and self.type != "device":
      raise ValueError("smart lists (view) hold devices; use type device, or items for PON ports")
    if self.items is not None and not self.items:
      raise ValueError("items is empty")
    return self


async def _l1_ports(pairs: list[tuple[int, str]]) -> dict[tuple[int, str], list[str]]:
  """(device_id, l1name) -> its PON port(s), from the ODN inventory. An L1 is normally one PON port."""
  rows = await db.fetch(
    """WITH want(device_id, l1name) AS (SELECT * FROM unnest($1::bigint[], $2::text[]))
    SELECT DISTINCT w.device_id, w.l1name, o.ponport
    FROM want w JOIN device d ON d.id = w.device_id
    JOIN odn_onu o ON o.device = d.name AND o.l1name = w.l1name
    WHERE o.ponport IS NOT NULL""",
    [p[0] for p in pairs], [p[1] for p in pairs],
  )
  out: dict[tuple[int, str], list[str]] = {}
  for r in rows:
    out.setdefault((r["device_id"], r["l1name"]), []).append(r["ponport"])
  return {k: sorted(v) for k, v in out.items()}


async def _fixed(a: ProposeWorklistIn) -> dict[str, Any]:
  assert a.items is not None
  wanted: list[str] = []           # keys in the order given
  unmatched: list[str] = []
  notes: list[str] = []
  if a.type == "device":
    for it in a.items:
      if it.ponport or it.l1name:
        raise ValueError("type device takes device_id only; use type ponport for PON ports")
      wanted.append(wl.device_key(it.device_id))
  else:
    l1 = [(it.device_id, it.l1name) for it in a.items if it.l1name and not it.ponport]
    ports = await _l1_ports([(d, n) for d, n in l1 if n]) if l1 else {}
    for it in a.items:
      if it.ponport:
        wanted.append(wl.ponport_key(it.device_id, it.ponport))
      elif it.l1name:
        found = ports.get((it.device_id, it.l1name), [])
        if not found:
          unmatched.append(f"device {it.device_id} L1 {it.l1name}: no PON port in the ODN inventory")
        if len(found) > 1:
          notes.append(f"L1 {it.l1name} (device {it.device_id}) spans {len(found)} PON ports: {', '.join(found)}")
        wanted += [wl.ponport_key(it.device_id, p) for p in found]
      else:
        raise ValueError("type ponport items need ponport or l1name")
  wanted = list(dict.fromkeys(wanted))
  live = await wl.lookup(a.type, wanted)
  keys = [k for k in wanted if k in live]
  unmatched += [f"{k}: not found" for k in wanted if k not in live]
  return {
    "kind": "fixed", "keys": keys, "count": len(keys), "truncated": False,
    "preview": [{"key": k, "label": wl.label(a.type, live[k])} for k in keys[:PREVIEW]],
    "unmatched": unmatched, "notes": notes,
  }


async def _smart(a: ProposeWorklistIn) -> dict[str, Any]:
  assert a.view is not None
  raw = a.filters.model_dump(exclude_none=True) if a.filters else {}
  model = wl.VIEWS[a.view][1]
  stray = sorted(set(raw) - set(model.model_fields))
  if stray:
    raise ValueError(f"view {a.view} has no filter {', '.join(stray)}")
  cond = wl.parse_view(a.view, raw)
  keys, truncated = await wl.smart_members(a.view, cond)
  live = await wl.lookup("device", keys[:PREVIEW])
  return {
    "kind": "smart", "view": a.view, "params": wl.view_params(cond), "count": len(keys), "truncated": truncated,
    "preview": [{"key": k, "label": wl.label("device", live[k])} for k in keys[:PREVIEW] if k in live],
    "unmatched": [], "notes": [],
  }


async def propose_worklist(a: ProposeWorklistIn) -> dict[str, Any]:
  body = await (_fixed(a) if a.items is not None else _smart(a))
  if body["count"] == 0:
    raise ValueError("no matching devices / PON ports, so there is nothing to put in a list; check the items or filters"
                     + (f" ({'; '.join(body['unmatched'][:5])})" if body["unmatched"] else ""))
  draft = {"name": a.name.strip(), "description": a.description, "type": a.type, **body}
  draft["unmatched_total"] = len(draft["unmatched"])
  draft["unmatched"] = draft["unmatched"][:MAX_UNMATCHED_SHOWN]
  return {"draft": draft}


def model_summary(draft: dict[str, Any]) -> str:
  """What the model is told after a draft is shown: enough to report it, and that nothing is saved yet."""
  what = "devices" if draft["type"] == "device" else "PON ports"
  src = (f"smart list following the {draft['view']} view with filters {draft['params']}" if draft["kind"] == "smart"
         else "fixed list")
  s = (f"Draft shown to the user as a card: '{draft['name']}', {src}, {draft['count']} {what}"
       f"{' (capped at the 5000 limit)' if draft['truncated'] else ''}.")
  if draft["unmatched_total"]:
    s += f" {draft['unmatched_total']} item(s) did not match and were left out: {'; '.join(draft['unmatched'][:5])}."
  if draft["notes"]:
    s += " Notes: " + "; ".join(draft["notes"][:5]) + "."
  return s + (" NOTHING IS SAVED YET: the user creates the list with the card's Create list button (they can rename it"
              " there). Tell them that in one short sentence; never say the list was created.")
