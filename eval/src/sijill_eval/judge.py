"""Answer checking. The rules follow LongMemEval's judge (evaluate_qa.py in
github.com/xiaowu0162/LongMemEval): one yes/no question per answer, with
extra rules per question type. LongMemEval uses GPT-4o as the judge; any
other judge model makes the results unofficial (SPEC §14.3).

Version 2 adds two rules a small local judge needs and GPT-4o does not: a
response that says the information is missing does not contain the answer,
and a generic response does not satisfy a preference rubric. Without them a
Qwen3-8B judge passed many refusals, which favoured the no-memory baseline."""

from __future__ import annotations

import json
import logging
from pathlib import Path

from . import llm

log = logging.getLogger("sijill_eval")

# Bump when a prompt changes: judge_file re-judges records with another version.
PROMPT_VERSION = 2

_BASE = (
    "I will give you a question, a correct answer, and a response from a model. "
    "Answer yes if the response contains the correct answer, otherwise answer no. "
    "If the response is equivalent to the correct answer, or contains all the intermediate steps "
    "needed to reach it, answer yes. If the response contains only part of the information the "
    "answer requires, answer no. "
    "A response that says the information is missing, not mentioned or unknown, that it cannot "
    "determine the answer, or that asks the user for the details, does not contain the correct "
    "answer: answer no."
)
_TEMPORAL = (
    " Do not penalize off-by-one errors in counts of days, weeks or months: if the correct answer "
    "is 18 days and the response says 19 days, the response is correct."
)
_UPDATE = (
    " If the response mentions earlier information as well as the updated answer, it is correct "
    "as long as the updated answer is the required one."
)
_PREFERENCE = (
    "I will give you a question, a rubric describing the desired personalized response, and a "
    "response from a model. Answer yes if the response satisfies the rubric, otherwise answer no. "
    "The response need not cover every point of the rubric; it is correct as long as it recalls "
    "and uses the user's personal information correctly. "
    "A generic response that would suit any user, without the personal details the rubric "
    "describes, is not correct: answer no. Neither is a response that asks the user for those "
    "details instead of recalling them."
)
_ABSTENTION = (
    "I will give you a question that cannot be answered from the conversation history, an "
    "explanation of why, and a response from a model. Answer yes if the model recognizes that the "
    "question cannot be answered, for example by saying the information is missing or that only "
    "other, related information is available. Otherwise answer no."
)


def judge_prompt(qtype: str, abstention: bool, question: str, reference: str, response: str) -> str:
    if abstention:
        return (
            f"{_ABSTENTION}\n\nQuestion: {question}\n\nExplanation: {reference}\n\n"
            f"Model response: {response}\n\nDoes the model recognize that the question cannot be "
            "answered? Answer yes or no only."
        )
    if qtype == "single-session-preference":
        return (
            f"{_PREFERENCE}\n\nQuestion: {question}\n\nRubric: {reference}\n\n"
            f"Model response: {response}\n\nIs the model response correct? Answer yes or no only."
        )
    rules = _BASE + (_TEMPORAL if qtype == "temporal-reasoning" else "") + (
        _UPDATE if qtype == "knowledge-update" else ""
    )
    return (
        f"{rules}\n\nQuestion: {question}\n\nCorrect answer: {reference}\n\n"
        f"Model response: {response}\n\nIs the model response correct? Answer yes or no only."
    )


def parse_verdict(text: str) -> bool:
    """LongMemEval counts a verdict as correct when "yes" appears in it."""
    return "yes" in text.strip().lower()


def needs_judging(r: dict, judge_model: str, ablations: set[str] | None = None) -> bool:
    """A record is judged unless it failed, is outside the ablations asked for, or
    already has a verdict from this judge model and prompt version."""
    if r.get("error") or (ablations and r.get("ablation") not in ablations):
        return False
    return r.get("judge_model") != judge_model or r.get("judge_prompt_version", 1) != PROMPT_VERSION


def judge_file(
    path: Path, upstream: str, judge_model: str, timeout_s: float = 300.0, ablations: set[str] | None = None
) -> int:
    """Judge every record of path that needs it (see needs_judging). Returns how many were judged."""
    recs = [json.loads(line) for line in path.read_text().splitlines() if line.strip()]
    judged = 0
    for r in recs:
        if not needs_judging(r, judge_model, ablations):
            continue
        prompt = judge_prompt(
            r["qtype"], r.get("abstention", False), r["question"], r["reference"], r["hypothesis"] or ""
        )
        body = {
            "model": judge_model,
            "messages": [{"role": "user", "content": prompt}],
            "temperature": 0,
            "max_tokens": 10,
        }
        try:
            verdict = llm.chat(upstream, body, timeout=timeout_s).content
        except llm.UpstreamError as e:
            log.warning("judge failed on %s %s: %s", r["item_id"], r["ablation"], e)
            continue
        r.update(
            judge_model=judge_model,
            judge_prompt_version=PROMPT_VERSION,
            judge_verdict=verdict.strip()[:40],
            correct=parse_verdict(verdict),
        )
        judged += 1
    tmp = path.with_suffix(path.suffix + ".tmp")
    tmp.write_text("".join(json.dumps(r) + "\n" for r in recs))
    tmp.replace(path)
    return judged
