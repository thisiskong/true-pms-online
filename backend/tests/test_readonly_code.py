"""Static guard: no write/DDL SQL anywhere in the application code."""
import re
from pathlib import Path

WRITE_SQL = re.compile(r"\b(INSERT\s+INTO|UPDATE\s+\w+\s+SET|DELETE\s+FROM|DROP\s+(TABLE|INDEX|VIEW|SCHEMA|DATABASE)|ALTER\s+TABLE|CREATE\s+(TABLE|INDEX|VIEW|SCHEMA)|TRUNCATE\s|GRANT\s|COPY\s+\w+\s+FROM)", re.I)


# The only code allowed to write: worklists, in their own database (pms_app) through their own pool.
WRITERS = {Path("lists/db.py"), Path("lists/store.py")}


def test_no_write_sql_in_app():
  root = Path(__file__).resolve().parents[1] / "app"
  hits = []
  for f in root.rglob("*.py"):
    if f.relative_to(root) in WRITERS:
      continue
    for n, line in enumerate(f.read_text(encoding="utf-8").splitlines(), 1):
      if WRITE_SQL.search(line):
        hits.append(f"{f.relative_to(root)}:{n}: {line.strip()}")
  assert not hits, "write SQL found:\n" + "\n".join(hits)


def test_writers_never_use_the_pmsonline_pool():
  """The worklist store writes only through app.lists.db (pms_app); it must not import the pmsonline pool, and no
  other module may import the read-write pool."""
  root = Path(__file__).resolve().parents[1] / "app"
  pmsonline_pool = re.compile(r"^\s*(from app import (.*\b)?db\b|import app\.db\b|from app\.db import)", re.M)
  for rel in WRITERS:
    assert not pmsonline_pool.search((root / rel).read_text(encoding="utf-8")), f"{rel} imports the pmsonline pool"
  rw_pool = re.compile(r"from app\.lists(\.db)? import .*\bdb\b|from app\.lists\.db import|import app\.lists\.db")
  allowed = WRITERS | {Path("main.py"), Path("api/lists.py")}
  bad = [str(f.relative_to(root)) for f in root.rglob("*.py")
         if f.relative_to(root) not in allowed and rw_pool.search(f.read_text(encoding="utf-8"))]
  assert not bad, f"modules importing the read-write lists pool: {bad}"
