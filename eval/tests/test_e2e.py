"""End to end against the real sijill binary and a fake model server.

The fake model calls memory_search once when it has the memory tools, then
answers with what the search returned, so the test sees the whole path:
ingest, projector wait, proxy tool loop, headers and summed usage."""

import json
import subprocess
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import pytest

from sijill_eval import judge, report
from sijill_eval.datasets import load_dogfood, lme_item
from sijill_eval.runner import RunConfig, repo_root, run
from sijill_eval.sijill import ServeConfig, Sijill

DATA = Path(__file__).resolve().parents[1] / "data"
USAGE = {"prompt_tokens": 100, "completion_tokens": 10, "total_tokens": 110}


@pytest.fixture(scope="session")
def sijill_bin(tmp_path_factory):
    out = tmp_path_factory.mktemp("bin") / "sijill"
    subprocess.run(
        ["go", "build", "-o", str(out), "./cmd/sijill"],
        cwd=repo_root(), check=True, env={**__import__("os").environ, "CGO_ENABLED": "0"},
    )
    return str(out)


class FakeModel(BaseHTTPRequestHandler):
    requests: list = []

    def log_message(self, *a):
        pass

    def _send(self, obj):
        body = json.dumps(obj).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        self._send({"data": [{"id": "fake"}]})

    def do_POST(self):
        req = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        FakeModel.requests.append(req)
        msgs = req["messages"]
        names = [t["function"]["name"] for t in req.get("tools", [])]
        if msgs[0]["role"] == "system" and msgs[0]["content"].startswith("You write index entries"):
            msg = {"role": "assistant", "content": json.dumps(
                {"title": "Graduation", "summary": "The user graduated in Business Administration.", "topics": ["degree"]})}
        elif msgs[-1]["role"] == "tool":
            msg = {"role": "assistant", "content": "From memory: " + msgs[-1]["content"][:2000]}
        elif "memory_search" in names:
            question = msgs[-1]["content"]
            query = "JSON library" if "JSON" in question else "degree"
            msg = {"role": "assistant", "content": None, "tool_calls": [{
                "id": "c1", "type": "function",
                "function": {"name": "memory_search", "arguments": json.dumps({"query": query})}}]}
        elif msgs[-1]["content"].startswith("I will give you"):
            msg = {"role": "assistant", "content": "yes" if "Business" in msgs[-1]["content"] else "no"}
        else:
            msg = {"role": "assistant", "content": "No memory: " + msgs[-1]["content"][-200:]}
        self._send({"id": "x", "object": "chat.completion", "created": 1, "model": req["model"],
                    "choices": [{"index": 0, "message": msg, "finish_reason": "stop"}], "usage": USAGE})


@pytest.fixture
def fake_model():
    FakeModel.requests = []
    srv = ThreadingHTTPServer(("127.0.0.1", 0), FakeModel)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    yield f"http://127.0.0.1:{srv.server_port}/v1"
    srv.shutdown()


def test_sijill_ingest_and_projector_wait(sijill_bin, fake_model):
    items = load_dogfood(DATA / "dogfood.example.events.jsonl", DATA / "dogfood.example.questions.jsonl")
    with Sijill(sijill_bin, ServeConfig(upstream=fake_model)) as s:
        assert s.ingest(items[0].events) == len(items[0].events)
        assert s.ingest(items[0].events) == 0  # source.ref makes re-ingest a no-op
        s.wait_projected()
        names = {p["name"] for p in s.health()["projections"]}
        assert {"l0_facts", "l1_entities", "l1_session_titles"} <= names


def test_run_all_ablations(sijill_bin, fake_model, tmp_path):
    item = lme_item({
        "question_id": "q1", "question_type": "single-session-user",
        "question": "What degree did I graduate with?", "question_date": "2023/05/30 (Tue) 23:40",
        "answer": "Business Administration", "answer_session_ids": ["s1"],
        "haystack_session_ids": ["s1"], "haystack_dates": ["2023/05/20 (Sat) 02:21"],
        "haystack_sessions": [[{"role": "user", "content": "I graduated with a degree in Business Administration."},
                               {"role": "assistant", "content": "Congratulations!"}]],
    })
    out = tmp_path / "res.jsonl"
    cfg = RunConfig(upstream=fake_model, model="fake", sijill=sijill_bin, context_tokens=4096)
    run([item], ["A0", "A1", "A2", "A3", "A4"], cfg, out, {"subset": {}})
    recs = {r["ablation"]: r for r in map(json.loads, out.read_text().splitlines())}
    assert set(recs) == {"A0", "A1", "A2", "A3", "A4"}
    for ab, r in recs.items():
        assert r["error"] is None, (ab, r["error"])
        assert r["spec_version"] and r["git_sha"] and r["config"]["ablation"]["id"] == ab
    assert recs["A0"]["memory_calls"] is None and recs["A0"]["sessions_kept"] == 1
    assert "Business Administration" in recs["A0"]["hypothesis"]
    summary_requests = [r for r in FakeModel.requests if r["messages"][0]["content"].startswith("You write index entries")]
    assert len(summary_requests) == 1 and summary_requests[0]["response_format"] == {"type": "json_object"}
    assert "Business Administration" in summary_requests[0]["messages"][-1]["content"]
    for ab in ("A1", "A2", "A3", "A4"):
        r = recs[ab]
        assert r["memory_calls"] == 1 and r["memory_result_tokens"] > 0
        assert "Business Administration" in r["hypothesis"], r["hypothesis"]
        assert r["usage"]["total_tokens"] == 2 * USAGE["total_tokens"]  # summed over two rounds
        assert r["events_ingested"] == len(item.events)

    # Resuming skips what is done.
    n = len(FakeModel.requests)
    run([item], ["A0", "A1"], cfg, out, {"subset": {}})
    assert len(FakeModel.requests) == n

    assert judge.judge_file(out, fake_model, "fake") == 5
    rows = report.summarize(report.load([out]))
    assert [r["accuracy"] for r in rows] == [1.0] * 5
