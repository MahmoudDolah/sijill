"""Ablation configurations (SPEC §14.2) and the prompts each one sends."""

from __future__ import annotations

from dataclasses import dataclass

from .datasets import Item


@dataclass(frozen=True)
class Ablation:
    id: str
    description: str
    memory: bool  # through the proxy with a store, or straight to the model
    projector: bool = False  # L1 (titles, entities) and L0 facts kept current
    inject_l0: bool = False
    summaries: bool = False  # model-derived session summaries (SPEC §9.4.1), by the answering model


ABLATIONS = {
    a.id: a
    for a in (
        Ablation("A0", "no memory: history truncated to the context", memory=False),
        Ablation("A1", "L2 only: four tools, no L0, no L1", memory=True),
        Ablation("A2", "A1 + L1 (titles, entities)", memory=True, projector=True),
        Ablation("A3", "A2 + L0 injection", memory=True, projector=True, inject_l0=True),
        Ablation("A4", "A3 + session summaries", memory=True, projector=True, inject_l0=True, summaries=True),
    )
}

# Characters per token used to fit A0's history. Deliberately low (real
# English text is about 4), so the estimate errs towards fitting.
CHARS_PER_TOKEN = 3.0

A0_INSTRUCTION = (
    "Below are past chat sessions between you and the user, oldest first, each with its date. "
    "Answer the question using the relevant sessions."
)

MEMORY_SYSTEM = (
    "You have had many past conversations with this user. Answer the user's question about them. "
    "Current date: {date}."
)


def estimate_tokens(text: str) -> int:
    return int(len(text) / CHARS_PER_TOKEN) + 1


def a0_messages(item: Item, history_tokens: int) -> tuple[list[dict], int]:
    """The A0 prompt: the newest sessions that fit in history_tokens, in date
    order. Returns the messages and how many sessions were kept. If not even
    the newest session fits, its tail is kept."""
    kept: list[str] = []
    used = 0
    for s in reversed(item.sessions):
        block = f"### Session on {s.date}\n{s.text}\n"
        cost = estimate_tokens(block)
        if used + cost > history_tokens:
            if not kept and history_tokens > 0:
                keep_chars = int(history_tokens * CHARS_PER_TOKEN)
                kept.append(f"### Session on {s.date} (truncated)\n…{s.text[-keep_chars:]}\n")
            break
        kept.append(block)
        used += cost
    history = "\n".join(reversed(kept))
    user = (
        f"{A0_INSTRUCTION}\n\n{history}\n\nCurrent date: {item.question_date}\n"
        f"Question: {item.question}\nAnswer:"
    )
    return [{"role": "user", "content": user}], len(kept)


def memory_messages(item: Item) -> list[dict]:
    """A1 to A3: only the question and the date; history comes from memory tools."""
    return [
        {"role": "system", "content": MEMORY_SYSTEM.format(date=item.question_date)},
        {"role": "user", "content": item.question},
    ]
