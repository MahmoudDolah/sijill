"""sijill-eval: run benchmarks against sijill (SPEC §14)."""

from __future__ import annotations

import argparse
import contextlib
import json
import logging
import sys
from pathlib import Path

from . import judge as judge_mod
from . import report
from .ablations import ABLATIONS
from .datasets import load_dogfood, load_longmemeval
from .export import export_events
from .llama import DEFAULT_IMAGE, LlamaServer
from .runner import RunConfig, repo_root, run

EVAL_DIR = repo_root() / "eval"


def _items(a: argparse.Namespace):
    if a.dataset == "longmemeval-s":
        items = load_longmemeval(Path(a.data), per_type=a.per_type, seed=a.seed, limit=a.limit)
        meta = {"subset": {"per_type": a.per_type, "seed": a.seed, "limit": a.limit}}
    else:
        items = load_dogfood(Path(a.data), Path(a.questions), limit=a.limit)
        meta = {"subset": {"limit": a.limit}}
    return items, meta


def _ablations(s: str) -> list[str]:
    abl = [x.strip().upper() for x in s.split(",") if x.strip()]
    bad = [x for x in abl if x not in ABLATIONS]
    if bad:
        raise SystemExit(f"unknown ablations {bad}; have {sorted(ABLATIONS)}")
    return abl


def _add_data_args(p: argparse.ArgumentParser) -> None:
    p.add_argument("--dataset", choices=["longmemeval-s", "dogfood"], default="longmemeval-s")
    p.add_argument("--data", required=True, help="longmemeval_s_cleaned.json, or the dogfood events JSONL")
    p.add_argument("--questions", help="dogfood questions JSONL")
    p.add_argument("--per-type", type=int, default=10, help="LongMemEval items per question type (0 = all)")
    p.add_argument("--seed", type=int, default=0)
    p.add_argument("--limit", type=int, default=0, help="at most this many items (0 = no limit)")
    p.add_argument("--ablations", default="A0,A1,A2,A3,A4")
    p.add_argument("--context-tokens", type=int, default=16384, help="the model server's context size")
    p.add_argument("--sijill", default=str(repo_root() / "bin" / "sijill"))


def _run_config(a, upstream: str, model: str) -> RunConfig:
    return RunConfig(upstream=upstream, model=model, sijill=a.sijill, context_tokens=a.context_tokens)


def _write_report(results: list[Path], md: Path | None) -> str:
    recs = report.load(results)
    text = report.markdown(report.summarize(recs), report.by_type(recs))
    if md:
        md.write_text(text)
    return text


def cmd_run(a) -> int:
    items, meta = _items(a)
    run(items, _ablations(a.ablations), _run_config(a, a.upstream, a.model), Path(a.out), meta)
    return 0


def cmd_judge(a) -> int:
    abl = set(_ablations(a.ablations)) if a.ablations else None
    n = judge_mod.judge_file(Path(a.results), a.upstream, a.judge_model, ablations=abl)
    print(f"judged {n} records")
    return 0


def cmd_report(a) -> int:
    paths = [Path(p) for p in a.results]
    print(_write_report(paths, Path(a.md) if a.md else None), end="")
    if a.json:
        Path(a.json).write_text(json.dumps(report.summarize(report.load(paths)), indent=2) + "\n")
    return 0


def cmd_ablate(a) -> int:
    """One command for one model: run every ablation, judge, print the table."""
    items, meta = _items(a)
    out = Path(a.out or EVAL_DIR / "results" / f"{a.dataset}-{a.model}.jsonl")
    judge_model = a.judge_model or a.model

    def server(gguf: str | None, alias: str):
        if not gguf:
            return contextlib.nullcontext()
        return LlamaServer(Path(gguf), alias, port=a.port, context_tokens=a.context_tokens, image=a.image, gpu=not a.cpu)

    upstream = a.upstream or f"http://127.0.0.1:{a.port}/v1"
    with server(a.gguf, a.model):
        run(items, _ablations(a.ablations), _run_config(a, upstream, a.model), out, meta)
        if judge_model == a.model and not a.judge_upstream:
            judge_mod.judge_file(out, upstream, judge_model)
    if judge_model != a.model or a.judge_upstream:
        judge_upstream = a.judge_upstream or f"http://127.0.0.1:{a.port}/v1"
        with server(a.judge_gguf, judge_model):
            judge_mod.judge_file(out, judge_upstream, judge_model)
    md = Path(a.md) if a.md else out.with_suffix(".md")
    print(_write_report([out], md), end="")
    print(f"\nresults: {out}\ntable:   {md}")
    return 0


def cmd_export(a) -> int:
    n = export_events(Path(a.store), Path(a.out))
    print(f"wrote {n} events to {a.out}")
    return 0


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(prog="sijill-eval", description=__doc__)
    ap.add_argument("-v", "--verbose", action="store_true")
    sub = ap.add_subparsers(dest="cmd", required=True)

    p = sub.add_parser("run", help="run items under ablations against a running model server")
    _add_data_args(p)
    p.add_argument("--upstream", required=True, help="OpenAI-compatible base URL ending in /v1")
    p.add_argument("--model", required=True)
    p.add_argument("--out", required=True)
    p.set_defaults(fn=cmd_run)

    p = sub.add_parser("judge", help="judge the answers in a results file")
    p.add_argument("--results", required=True)
    p.add_argument("--upstream", required=True)
    p.add_argument("--judge-model", required=True)
    p.add_argument("--ablations", help="only these, for example A0,A1 (default: all)")
    p.set_defaults(fn=cmd_judge)

    p = sub.add_parser("report", help="print the ablation table for results files")
    p.add_argument("results", nargs="+")
    p.add_argument("--md", help="also write the table here")
    p.add_argument("--json", help="also write the summary rows here")
    p.set_defaults(fn=cmd_report)

    p = sub.add_parser("ablate", help="one command: run A0-A4 for one model, judge, print the table")
    _add_data_args(p)
    p.add_argument("--model", required=True, help="model name (the llama.cpp alias when --gguf is given)")
    p.add_argument("--gguf", help="start llama.cpp in Docker with this model file")
    p.add_argument("--upstream", help="use an already running model server instead of --gguf")
    p.add_argument("--judge-model", help="default: the model itself")
    p.add_argument("--judge-gguf", help="model file for the judge, if it differs from the model")
    p.add_argument("--judge-upstream", help="an already running judge server")
    p.add_argument("--port", type=int, default=8080)
    p.add_argument("--image", default=DEFAULT_IMAGE)
    p.add_argument("--cpu", action="store_true", help="no GPU (slow)")
    p.add_argument("--out", help="results JSONL (default eval/results/<dataset>-<model>.jsonl)")
    p.add_argument("--md", help="table output (default: next to the results)")
    p.set_defaults(fn=cmd_ablate)

    p = sub.add_parser("export-dogfood", help="export a store's public events for the dogfood set")
    p.add_argument("--store", required=True)
    p.add_argument("--out", required=True)
    p.set_defaults(fn=cmd_export)

    a = ap.parse_args(argv)
    logging.basicConfig(
        level=logging.DEBUG if a.verbose else logging.INFO, format="%(asctime)s %(message)s", stream=sys.stderr
    )
    if getattr(a, "dataset", None) == "dogfood" and not a.questions:
        ap.error("--dataset dogfood needs --questions")
    if a.cmd == "ablate" and not (a.gguf or a.upstream):
        ap.error("ablate needs --gguf or --upstream")
    if a.cmd == "ablate" and a.judge_model and a.judge_model != a.model and not (a.judge_gguf or a.judge_upstream):
        ap.error("a different --judge-model needs --judge-gguf or --judge-upstream")
    return a.fn(a)


if __name__ == "__main__":
    sys.exit(main())
