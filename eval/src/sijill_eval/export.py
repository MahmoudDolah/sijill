"""Export a sijill store's public events as ingest-ready JSON lines, for the
dogfood set (SPEC §14.1). This reads the store file directly, read-only; it
is dataset preparation, not part of a run, which only uses HTTP."""

from __future__ import annotations

import json
import sqlite3
from pathlib import Path

_COLUMNS = (
    "session_id, ts, actor, kind, name, content, content_truncated, blob_sha256, payload, "
    "source_adapter, source_client, source_model, source_ref, attrs"
)


def export_events(store: Path, out: Path) -> int:
    """Write every public, unredacted event that has a source.ref. Event ids,
    seq and parent_id are store-assigned and left out; truncated content is
    restored from its blob. Returns the number written."""
    db = sqlite3.connect(f"file:{store}?mode=ro", uri=True)
    db.row_factory = sqlite3.Row
    n = 0
    out.parent.mkdir(parents=True, exist_ok=True)
    with out.open("w") as f:
        rows = db.execute(
            f"SELECT {_COLUMNS} FROM events WHERE internal = 0 AND redacted = 0 "
            "AND kind <> 'redaction' AND source_ref IS NOT NULL ORDER BY id"
        )
        for r in rows:
            content = r["content"]
            if r["content_truncated"] and r["blob_sha256"]:
                blob = db.execute("SELECT data FROM blobs WHERE sha256 = ?", (r["blob_sha256"],)).fetchone()
                if blob:
                    content = bytes(blob[0]).decode("utf-8", errors="replace")
            ev = {
                "session_id": r["session_id"],
                "ts": r["ts"],
                "actor": r["actor"],
                "kind": r["kind"],
                "source": {
                    k: v
                    for k, v in (
                        ("adapter", r["source_adapter"]),
                        ("client", r["source_client"]),
                        ("model", r["source_model"]),
                        ("ref", r["source_ref"]),
                    )
                    if v is not None
                },
            }
            if r["name"] is not None:
                ev["name"] = r["name"]
            if content is not None:
                ev["content"] = content
            if r["payload"] is not None:
                ev["payload"] = json.loads(r["payload"])
            if r["attrs"] is not None:
                ev["attrs"] = json.loads(r["attrs"])
            f.write(json.dumps(ev) + "\n")
            n += 1
    db.close()
    return n
