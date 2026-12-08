"""Run items under ablations and write one JSON line per (item, ablation)."""

from __future__ import annotations

import json
import logging
import subprocess
import time
from dataclasses import asdict, dataclass
from datetime import datetime, timezone
from pathlib import Path

from . import llm
from .ablations import ABLATIONS, Ablation, a0_messages, estimate_tokens, memory_messages
from .datasets import Item
from .sijill import DETERMINISTIC_PROJECTIONS, SUMMARIES, ServeConfig, Sijill

log = logging.getLogger("sijill_eval")

HARNESS_VERSION = "0.1.0"


@dataclass
class RunConfig:
    upstream: str  # the model server, ending in /v1
    model: str
    sijill: str  # path to the sijill binary
    context_tokens: int = 16384
    max_answer_tokens: int = 512
    temperature: float = 0.0
    timeout_s: float = 600.0
    max_calls: int = 8
    max_result_tokens: int = 12000
    max_seconds: float = 10.0


def repo_root() -> Path:
    return Path(__file__).resolve().parents[3]


def spec_version() -> str:
    for line in (repo_root() / "spec" / "SPEC.md").read_text().splitlines():
        if line.startswith("| **Version** |"):
            return line.split("|")[2].strip()
    return "unknown"


def git_sha() -> str:
    def git(*args: str) -> str:
        return subprocess.run(
            ["git", *args], cwd=repo_root(), capture_output=True, text=True, check=False
        ).stdout.strip()

    sha = git("rev-parse", "HEAD") or "unknown"
    return sha + ("-dirty" if git("status", "--porcelain", "--", ".", ":!eval/runs", ":!eval/results") else "")


def done_keys(out: Path) -> set[tuple[str, str]]:
    """(item_id, ablation) pairs already in out, so a run can resume."""
    keys = set()
    if out.exists():
        for line in out.read_text().splitlines():
            if line.strip():
                r = json.loads(line)
                if not r.get("error"):
                    keys.add((r["item_id"], r["ablation"]))
    return keys


def _body(cfg: RunConfig, messages: list[dict]) -> dict:
    return {
        "model": cfg.model,
        "messages": messages,
        "temperature": cfg.temperature,
        "max_tokens": cfg.max_answer_tokens,
    }


def run_a0(cfg: RunConfig, item: Item) -> tuple[llm.Reply, dict]:
    """Straight to the model, history truncated to fit. On a context overflow
    (the estimate was off), retry with 80% of the history budget."""
    prompt_overhead = estimate_tokens(item.question) + 200
    budget = cfg.context_tokens - cfg.max_answer_tokens - prompt_overhead
    for _ in range(6):
        messages, kept = a0_messages(item, budget)
        try:
            reply = llm.chat(cfg.upstream, _body(cfg, messages), timeout=cfg.timeout_s)
            return reply, {"sessions_kept": kept, "sessions_total": len(item.sessions)}
        except llm.ContextOverflow:
            budget = int(budget * 0.8)
    raise llm.UpstreamError("history does not fit the context even after shrinking")


def run_memory(cfg: RunConfig, item: Item, ab: Ablation) -> tuple[llm.Reply, dict]:
    serve = ServeConfig(
        upstream=cfg.upstream,
        inject_tools=True,
        inject_l0=ab.inject_l0,
        projector=ab.projector,
        summaries=ab.summaries,
        summary_model=cfg.model,
        max_calls=cfg.max_calls,
        max_result_tokens=cfg.max_result_tokens,
        max_seconds=cfg.max_seconds,
    )
    with Sijill(cfg.sijill, serve) as s:
        t = time.monotonic()
        new = s.ingest(item.events)
        if ab.summaries:
            # One model call per session: minutes, not seconds.
            s.wait_projected((*DETERMINISTIC_PROJECTIONS, SUMMARIES), timeout=cfg.timeout_s * 6)
        elif ab.projector:
            s.wait_projected()
        prep = time.monotonic() - t
        reply = llm.chat(
            s.proxy,
            _body(cfg, memory_messages(item)),
            timeout=cfg.timeout_s,
            headers={"X-Sijill-Session": f"eval:{item.item_id}"},
        )
        return reply, {"events_ingested": new, "prepare_s": round(prep, 3)}


def run(items: list[Item], ablations: list[str], cfg: RunConfig, out: Path, run_meta: dict) -> None:
    out.parent.mkdir(parents=True, exist_ok=True)
    skip = done_keys(out)
    meta = {
        "spec_version": spec_version(),
        "git_sha": git_sha(),
        "harness_version": HARNESS_VERSION,
        **run_meta,
    }
    config = {k: v for k, v in asdict(cfg).items() if k not in ("sijill", "upstream")}
    total = len(items) * len(ablations)
    n = 0
    with out.open("a") as f:
        for item in items:
            for ab_id in ablations:
                n += 1
                if (item.item_id, ab_id) in skip:
                    continue
                ab = ABLATIONS[ab_id]
                rec = {
                    "benchmark": item.benchmark,
                    "item_id": item.item_id,
                    "qtype": item.qtype,
                    "abstention": item.abstention,
                    "ablation": ab_id,
                    "model": cfg.model,
                    "question": item.question,
                    "reference": item.reference,
                    "question_date": item.question_date,
                    "config": {**config, "ablation": asdict(ab)},
                    **meta,
                    "started_at": datetime.now(timezone.utc).isoformat(timespec="seconds"),
                }
                try:
                    reply, extra = run_a0(cfg, item) if not ab.memory else run_memory(cfg, item, ab)
                    rec.update(
                        hypothesis=reply.content,
                        latency_s=round(reply.latency_s, 3),
                        usage={k: reply.usage.get(k) for k in ("prompt_tokens", "completion_tokens", "total_tokens")},
                        memory_calls=reply.memory_calls,
                        memory_result_tokens=reply.memory_result_tokens,
                        **extra,
                        error=None,
                    )
                except Exception as e:  # noqa: BLE001 - recorded, and the run goes on
                    log.warning("%s %s failed: %s", item.item_id, ab_id, e)
                    rec.update(hypothesis=None, error=f"{type(e).__name__}: {e}")
                f.write(json.dumps(rec) + "\n")
                f.flush()
                log.info(
                    "[%d/%d] %s %s %.1fs calls=%s",
                    n, total, item.item_id, ab_id, rec.get("latency_s") or 0, rec.get("memory_calls"),
                )
