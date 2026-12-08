import json
from pathlib import Path

from sijill_eval import report
from sijill_eval.ablations import a0_messages, estimate_tokens, memory_messages
from sijill_eval.datasets import load_dogfood, lme_item, stratified
from sijill_eval.judge import PROMPT_VERSION, judge_prompt, needs_judging, parse_verdict

DATA = Path(__file__).resolve().parents[1] / "data"


def lme_raw(qid="q1", qtype="single-session-user"):
    return {
        "question_id": qid,
        "question_type": qtype,
        "question": "What degree did I graduate with?",
        "question_date": "2023/05/30 (Tue) 23:40",
        "answer": 42,
        "answer_session_ids": ["s2"],
        # Out of date order on purpose: the loader sorts by date.
        "haystack_session_ids": ["s2", "s1"],
        "haystack_dates": ["2023/05/21 (Sun) 10:00", "2023/05/20 (Sat) 02:21"],
        "haystack_sessions": [
            [{"role": "user", "content": "I graduated in Business Administration."}, {"role": "assistant", "content": "Congrats!"}],
            [{"role": "user", "content": "Hi"}],
        ],
    }


def test_lme_item_events_and_sessions():
    it = lme_item(lme_raw())
    assert it.reference == "42"
    assert [s.session_id for s in it.sessions] == ["lme:s1", "lme:s2"]
    kinds = [(e["session_id"], e["kind"], e["actor"]) for e in it.events]
    assert kinds == [
        ("lme:s1", "session_start", "harness"),
        ("lme:s1", "message", "user"),
        ("lme:s2", "session_start", "harness"),
        ("lme:s2", "message", "user"),
        ("lme:s2", "message", "assistant"),
    ]
    assert it.events[0]["ts"] == "2023-05-20T02:21:00.000000Z"
    assert it.events[4]["ts"] == "2023-05-21T10:00:02.000000Z"
    refs = [e["source"]["ref"] for e in it.events]
    assert len(set(refs)) == len(refs)


def test_lme_abstention_flag():
    assert lme_item(lme_raw("q1_abs")).abstention


def test_stratified_is_seeded_and_balanced():
    raws = [{"question_id": str(i), "question_type": "ab"[i % 2]} for i in range(40)]
    a = stratified(raws, 5, seed=7)
    assert a == stratified(raws, 5, seed=7)
    assert a != stratified(raws, 5, seed=8)
    assert sum(r["question_type"] == "a" for r in a) == 5 and len(a) == 10
    assert [int(r["question_id"]) for r in a] == sorted(int(r["question_id"]) for r in a)
    assert stratified(raws, 0, seed=7) == raws


def test_a0_keeps_newest_sessions_that_fit():
    it = lme_item(lme_raw())
    msgs, kept = a0_messages(it, 10_000)
    assert kept == 2
    text = msgs[0]["content"]
    assert text.index("2023/05/20") < text.index("2023/05/21")  # date order
    assert "Question: What degree" in text and "Current date: 2023/05/30" in text

    newest = f"### Session on {it.sessions[1].date}\n{it.sessions[1].text}\n"
    msgs, kept = a0_messages(it, estimate_tokens(newest))
    assert kept == 1 and "2023/05/21" in msgs[0]["content"] and "2023/05/20" not in msgs[0]["content"]

    msgs, kept = a0_messages(it, 5)  # not even the newest fits: its tail is kept
    assert kept == 1 and "(truncated)" in msgs[0]["content"]


def test_memory_messages_have_only_question_and_date():
    it = lme_item(lme_raw())
    msgs = memory_messages(it)
    assert [m["role"] for m in msgs] == ["system", "user"]
    assert "2023/05/30" in msgs[0]["content"] and msgs[1]["content"] == it.question
    assert "Business" not in json.dumps(msgs)


def test_dogfood_example_loads():
    items = load_dogfood(DATA / "dogfood.example.events.jsonl", DATA / "dogfood.example.questions.jsonl")
    assert [i.item_id for i in items] == ["ex-1", "ex-2", "ex-3"]
    assert items[2].abstention and items[1].evidence == ["example:2:3", "example:2:4"]
    refs = {e["source"]["ref"] for e in items[0].events}
    assert all(r in refs for i in items for r in i.evidence)
    s2 = items[0].sessions[1].text
    assert "assistant called Bash" in s2 and "tool result: --- FAIL" in s2


def test_judge_prompts_and_verdicts():
    assert "off-by-one" in judge_prompt("temporal-reasoning", False, "q", "a", "r")
    assert "updated answer" in judge_prompt("knowledge-update", False, "q", "a", "r")
    assert "Rubric: a" in judge_prompt("single-session-preference", False, "q", "a", "r")
    assert "cannot be answered" in judge_prompt("multi-session", True, "q", "a", "r")
    assert parse_verdict("Yes.") and parse_verdict(" yes") and not parse_verdict("No")
    # Version 2: refusals and generic preference answers are spelled out as wrong.
    assert "not mentioned" in judge_prompt("single-session-user", False, "q", "a", "r")
    assert "generic response" in judge_prompt("single-session-preference", False, "q", "a", "r")
    assert "not mentioned" not in judge_prompt("multi-session", True, "q", "a", "r")


def test_needs_judging():
    cur = {"ablation": "A1", "judge_model": "j", "judge_prompt_version": PROMPT_VERSION}
    assert not needs_judging(cur, "j")
    assert needs_judging(cur, "other")
    assert needs_judging({"ablation": "A1", "judge_model": "j"}, "j")  # older prompt
    assert needs_judging({"ablation": "A1"}, "j")
    assert not needs_judging({"ablation": "A1", "error": "boom"}, "j")
    assert not needs_judging({"ablation": "A4"}, "j", ablations={"A0", "A1"})


def test_report_summary():
    recs = [
        {"benchmark": "b", "model": "m", "ablation": "A1", "qtype": "t", "latency_s": s, "correct": c,
         "memory_calls": 2, "memory_result_tokens": 100, "usage": {"total_tokens": 1000}, "judge_model": "j"}
        for s, c in [(1.0, True), (2.0, False), (3.0, True), (4.0, True)]
    ] + [{"benchmark": "b", "model": "m", "ablation": "A1", "qtype": "t", "error": "boom"}]
    (row,) = report.summarize(recs)
    assert row["n"] == 5 and row["errors"] == 1 and row["judged"] == 4
    assert row["accuracy"] == 0.75 and row["memory_calls"] == 2 and row["total_tokens"] == 1000
    assert row["latency_p50_s"] == 2.0 and row["latency_p95_s"] == 4.0
    md = report.markdown([row], report.by_type(recs))
    assert "| b | m | A1 | 4 (1 err) | 75.0% |" in md and "| t | 75.0% |" in md
