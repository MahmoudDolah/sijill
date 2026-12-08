"""Benchmark loaders (SPEC §14.1). Each yields Items: a question, its reference
answer, the events to ingest, and the history formatted for A0."""

from __future__ import annotations

import json
import random
from collections import defaultdict
from dataclasses import dataclass, field
from datetime import datetime, timedelta, timezone
from pathlib import Path


@dataclass
class Session:
    session_id: str
    date: str  # as shown to the model in A0
    text: str  # the session's transcript, as shown to the model in A0


@dataclass
class Item:
    benchmark: str
    item_id: str
    qtype: str
    question: str
    reference: str
    question_date: str
    events: list[dict] = field(default_factory=list)
    sessions: list[Session] = field(default_factory=list)  # oldest first
    abstention: bool = False
    evidence: list[str] = field(default_factory=list)  # source.ref of supporting events


def rfc3339(dt: datetime) -> str:
    return dt.astimezone(timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%fZ")


# ---- LongMemEval --------------------------------------------------------------

LME_TYPES = (
    "single-session-user",
    "single-session-assistant",
    "single-session-preference",
    "multi-session",
    "temporal-reasoning",
    "knowledge-update",
)


def _lme_date(s: str) -> datetime:
    # "2023/05/20 (Sat) 02:21"; the dataset has no time zone, so UTC.
    return datetime.strptime(s[:10] + s[-5:], "%Y/%m/%d%H:%M").replace(tzinfo=timezone.utc)


def lme_item(raw: dict) -> Item:
    qid = raw["question_id"]
    events: list[dict] = []
    sessions: list[Session] = []
    order = sorted(
        range(len(raw["haystack_sessions"])), key=lambda i: _lme_date(raw["haystack_dates"][i])
    )
    for i in order:
        sid, date, turns = (
            raw["haystack_session_ids"][i],
            raw["haystack_dates"][i],
            raw["haystack_sessions"][i],
        )
        start = _lme_date(date)
        session_id = f"lme:{sid}"
        src = {"adapter": "eval", "client": "longmemeval"}
        events.append(
            {
                "session_id": session_id,
                "ts": rfc3339(start),
                "actor": "harness",
                "kind": "session_start",
                "payload": {},
                "source": {**src, "ref": f"longmemeval:{qid}:{sid}:start"},
            }
        )
        lines = []
        for j, turn in enumerate(turns):
            role = turn["role"] if turn["role"] in ("user", "assistant") else "user"
            events.append(
                {
                    "session_id": session_id,
                    "ts": rfc3339(start + timedelta(seconds=j + 1)),
                    "actor": role,
                    "kind": "message",
                    "content": turn["content"],
                    "source": {**src, "ref": f"longmemeval:{qid}:{sid}:{j}"},
                }
            )
            lines.append(f"{role}: {turn['content']}")
        sessions.append(Session(session_id, date, "\n".join(lines)))
    return Item(
        benchmark="longmemeval-s",
        item_id=qid,
        qtype=raw["question_type"],
        question=raw["question"],
        reference=str(raw["answer"]),
        question_date=raw["question_date"],
        events=events,
        sessions=sessions,
        abstention=qid.endswith("_abs"),
    )


def stratified(raws: list[dict], per_type: int, seed: int, key: str = "question_type") -> list[dict]:
    """A fixed subset: per_type items of each type, chosen with a seeded RNG,
    in dataset order. per_type <= 0 means everything."""
    if per_type <= 0:
        return list(raws)
    by_type: dict[str, list[int]] = defaultdict(list)
    for i, r in enumerate(raws):
        by_type[r[key]].append(i)
    rng = random.Random(seed)
    chosen: set[int] = set()
    for t in sorted(by_type):
        idx = by_type[t]
        chosen.update(rng.sample(idx, min(per_type, len(idx))))
    return [raws[i] for i in sorted(chosen)]


def load_longmemeval(path: Path, per_type: int = 10, seed: int = 0, limit: int = 0) -> list[Item]:
    raws = json.loads(Path(path).read_text())
    raws = stratified(raws, per_type, seed)
    if limit > 0:
        raws = raws[:limit]
    return [lme_item(r) for r in raws]


# ---- Dogfood --------------------------------------------------------------------
#
# Two JSON-lines files (see data/dogfood.example.*.jsonl):
#   events:    sijill events in ingest form, with source.ref set (SPEC §7.3)
#   questions: {"id", "type", "question", "answer", "question_date", "evidence": [source.ref, ...]}

_TOOL_ARGS_CHARS = 500
_TOOL_RESULT_CHARS = 1000


def _event_line(e: dict) -> str | None:
    kind, actor = e.get("kind"), e.get("actor")
    content = e.get("content") or ""
    if kind == "message":
        return f"{actor}: {content}"
    if kind == "note":
        return f"note: {content}"
    if kind == "tool_call":
        args = (e.get("payload") or {}).get("arguments")
        args = args if isinstance(args, str) else json.dumps(args)
        return f"assistant called {e.get('name')}({(args or '')[:_TOOL_ARGS_CHARS]})"
    if kind == "tool_result":
        return f"tool result: {content[:_TOOL_RESULT_CHARS]}"
    return None


def sessions_from_events(events: list[dict]) -> list[Session]:
    """Group events into A0 sessions, oldest first by each session's first ts."""
    groups: dict[str, list[dict]] = defaultdict(list)
    for e in events:
        groups[e["session_id"]].append(e)
    out = []
    for sid, evs in groups.items():
        lines = [line for line in map(_event_line, evs) if line]
        first = min(e["ts"] for e in evs)
        out.append((first, Session(sid, first[:16].replace("T", " "), "\n".join(lines))))
    return [s for _, s in sorted(out, key=lambda x: x[0])]


def load_dogfood(events_path: Path, questions_path: Path, limit: int = 0) -> list[Item]:
    events = [json.loads(line) for line in Path(events_path).read_text().splitlines() if line.strip()]
    sessions = sessions_from_events(events)
    items = []
    for line in Path(questions_path).read_text().splitlines():
        if not line.strip():
            continue
        q = json.loads(line)
        items.append(
            Item(
                benchmark="dogfood",
                item_id=q["id"],
                qtype=q.get("type", "dogfood"),
                question=q["question"],
                reference=q["answer"],
                question_date=q["question_date"],
                events=events,
                sessions=sessions,
                abstention=q.get("type") == "abstention",
                evidence=q.get("evidence", []),
            )
        )
    return items[:limit] if limit > 0 else items
