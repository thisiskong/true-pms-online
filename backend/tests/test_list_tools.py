"""propose_worklist: drafts a worklist from items or filters, against the real read-only DB. It never writes."""
import re
from pathlib import Path

import pytest

from app import db
from app.chat.orchestrator import _run_tool
from app.queries import worklist as wl
from app.tools.registry import MCP_TOOLS, TOOLS_BY_NAME, ToolInputError

TOOL = TOOLS_BY_NAME["propose_worklist"]


@pytest.fixture
async def pool():
  try:
    await db.open_pool()
  except Exception as e:  # pragma: no cover
    pytest.skip(f"database unreachable: {e}")
  yield
  await db.close_pool()


def test_chat_only_and_never_imports_the_lists_store():
  assert "propose_worklist" not in {t.name for t in MCP_TOOLS}   # MCP clients have no card to confirm with
  src = (Path(__file__).resolve().parents[1] / "app" / "tools" / "list_tools.py").read_text(encoding="utf-8")
  assert not re.search(r"app\.lists|from app import .*\blists\b", src)


@pytest.mark.parametrize("bad", [
  {"name": "x", "type": "device"},                                                          # neither items nor view
  {"name": "x", "type": "device", "items": [{"device_id": 1}], "view": "devices"},           # both
  {"name": "x", "type": "ponport", "view": "devices"},                                      # smart lists hold devices
  {"name": "x", "type": "device", "items": []},
  {"name": "", "type": "device", "view": "devices"},
  {"name": "x", "type": "device", "view": "nowhere"},
  {"name": "x", "type": "device", "items": [{"device_id": 1}] * 501},
])
async def test_rejects_bad_input(bad):
  with pytest.raises(ToolInputError):
    await TOOL.run(bad)


async def test_fixed_device_list_drops_unknown_ids(pool):
  ids = [r["id"] for r in await db.fetch("SELECT id FROM device WHERE name IS NOT NULL ORDER BY id LIMIT 3")]
  r = await TOOL.run({"name": " my devices ", "type": "device",
                      "items": [{"device_id": i} for i in ids] + [{"device_id": ids[0]}, {"device_id": -5}]})
  d = r["draft"]
  assert d["name"] == "my devices" and d["kind"] == "fixed"
  assert d["keys"] == [str(i) for i in ids] and d["count"] == 3           # order kept, duplicate dropped
  assert d["unmatched_total"] == 1 and d["unmatched"][0].startswith("-5")
  assert len(d["preview"]) == 3 and all(p["label"] for p in d["preview"])


async def test_device_type_rejects_ports(pool):
  with pytest.raises(ToolInputError, match="type ponport"):
    await TOOL.run({"name": "x", "type": "device", "items": [{"device_id": 1, "ponport": "0-0-0-0"}]})


async def test_nothing_matched_is_an_error(pool):
  with pytest.raises(ToolInputError, match="nothing to put in a list"):
    await TOOL.run({"name": "x", "type": "device", "items": [{"device_id": -1}]})


async def test_ponport_by_name_and_by_l1(pool):
  row = await db.fetchrow(
    """SELECT d.id, o.ponport, o.l1name FROM odn_onu o JOIN device d ON d.name = o.device
    JOIN ponport p ON p.device_id = d.id AND p.ponport = o.ponport
    WHERE o.l1name IS NOT NULL LIMIT 1""")
  if row is None:
    pytest.skip("no ODN inventory")
  key = wl.ponport_key(row["id"], row["ponport"])
  d = (await TOOL.run({"name": "ports", "type": "ponport", "items": [
    {"device_id": row["id"], "ponport": row["ponport"]},
    {"device_id": row["id"], "l1name": row["l1name"]},
    {"device_id": row["id"], "l1name": "no-such-L1"},
  ]}))["draft"]
  assert key in d["keys"] and d["keys"].count(key) == 1                    # by name and by L1: one item
  assert any("no-such-L1" in u for u in d["unmatched"])


async def test_smart_list_counts_like_the_devices_view(pool):
  row = await db.fetchrow(
    "SELECT vendor, topology, province, count(*) AS n FROM device WHERE vendor IS NOT NULL AND topology IS NOT NULL "
    "AND province IS NOT NULL GROUP BY 1, 2, 3 ORDER BY n DESC LIMIT 1")
  f = {"vendor": row["vendor"], "topology": row["topology"], "province": row["province"]}
  d = (await TOOL.run({"name": "smart", "type": "device", "view": "devices", "filters": f}))["draft"]
  assert d["kind"] == "smart" and d["view"] == "devices" and d["params"] == f
  assert d["count"] == min(row["n"], wl.MAX_MEMBERS) and "keys" not in d
  with pytest.raises(ToolInputError, match="no filter since_hours"):
    await TOOL.run({"name": "s", "type": "device", "view": "devices", "filters": {"since_hours": 24}})


class _Block:
  def __init__(self, input: dict) -> None:
    self.id, self.name, self.input = "toolu_1", "propose_worklist", input


async def test_chat_gets_a_card_and_the_model_is_told_nothing_is_saved(pool):
  ids = [r["id"] for r in await db.fetch("SELECT id FROM device ORDER BY id LIMIT 2")]
  tr, events = await _run_tool(_Block({"name": "pair", "type": "device", "items": [{"device_id": i} for i in ids]}))
  card = next(e for e in events if e["type"] == "list_draft")
  assert card["draft"]["keys"] == [str(i) for i in ids] and card["draft"]["name"] == "pair"
  assert "NOTHING IS SAVED YET" in tr["content"] and "is_error" not in tr
