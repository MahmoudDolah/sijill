"""Aggregate judged results into the ablation table (SPEC §14.3)."""

from __future__ import annotations

import json
import statistics
from collections import defaultdict
from pathlib import Path


def percentile(xs: list[float], p: float) -> float | None:
    """Nearest-rank percentile; None for no data."""
    if not xs:
        return None
    s = sorted(xs)
    k = max(0, min(len(s) - 1, round(p / 100 * len(s) + 0.5) - 1))
    return s[k]


def _mean(xs):
    xs = [x for x in xs if x is not None]
    return statistics.fmean(xs) if xs else None


def summarize(records: list[dict]) -> list[dict]:
    """One row per (benchmark, model, ablation)."""
    groups: dict[tuple, list[dict]] = defaultdict(list)
    for r in records:
        groups[(r["benchmark"], r["model"], r["ablation"])].append(r)
    rows = []
    for (bench, model, ab), rs in sorted(groups.items()):
        ok = [r for r in rs if not r.get("error")]
        judged = [r for r in ok if "correct" in r]
        lat = [r["latency_s"] for r in ok]
        rows.append(
            {
                "benchmark": bench,
                "model": model,
                "ablation": ab,
                "n": len(rs),
                "errors": len(rs) - len(ok),
                "judged": len(judged),
                "accuracy": (sum(r["correct"] for r in judged) / len(judged)) if judged else None,
                "memory_calls": _mean([r.get("memory_calls") for r in ok]),
                "memory_result_tokens": _mean([r.get("memory_result_tokens") for r in ok]),
                "total_tokens": _mean([(r.get("usage") or {}).get("total_tokens") for r in ok]),
                "latency_p50_s": percentile(lat, 50),
                "latency_p95_s": percentile(lat, 95),
                "judge_model": next((r["judge_model"] for r in judged), None),
                "spec_version": rs[0].get("spec_version"),
                "git_sha": rs[0].get("git_sha"),
            }
        )
    return rows


def by_type(records: list[dict]) -> dict[str, dict[str, float]]:
    """Accuracy per question type and ablation, for judged records."""
    acc: dict[str, dict[str, list[bool]]] = defaultdict(lambda: defaultdict(list))
    for r in records:
        if "correct" in r:
            acc[r["qtype"]][r["ablation"]].append(r["correct"])
    return {t: {a: sum(v) / len(v) for a, v in d.items()} for t, d in sorted(acc.items())}


def _fmt(v, pct=False, digits=1):
    if v is None:
        return "–"
    if pct:
        return f"{100 * v:.1f}%"
    return f"{v:.{digits}f}"


def markdown(rows: list[dict], types: dict | None = None) -> str:
    out = [
        "| Benchmark | Model | Ablation | n | Accuracy | Memory calls | Memory result tokens | Total tokens | Latency p50 (s) | Latency p95 (s) |",
        "|---|---|---|---|---|---|---|---|---|---|",
    ]
    for r in rows:
        n = f"{r['judged']}" + (f" ({r['errors']} err)" if r["errors"] else "")
        out.append(
            f"| {r['benchmark']} | {r['model']} | {r['ablation']} | {n} | {_fmt(r['accuracy'], pct=True)} | "
            f"{_fmt(r['memory_calls'])} | {_fmt(r['memory_result_tokens'], digits=0)} | "
            f"{_fmt(r['total_tokens'], digits=0)} | {_fmt(r['latency_p50_s'])} | {_fmt(r['latency_p95_s'])} |"
        )
    if types:
        abl = sorted({a for d in types.values() for a in d})
        out += ["", "| Question type | " + " | ".join(abl) + " |", "|---|" + "---|" * len(abl)]
        for t, d in types.items():
            out.append(f"| {t} | " + " | ".join(_fmt(d.get(a), pct=True) for a in abl) + " |")
    return "\n".join(out) + "\n"


def load(paths: list[Path]) -> list[dict]:
    recs = []
    for p in paths:
        recs += [json.loads(line) for line in Path(p).read_text().splitlines() if line.strip()]
    return recs
