# Sijill eval harness

Python, managed with [uv](https://docs.astral.sh/uv/), standard library only. It talks to the `sijill` binary over HTTP (SPEC §14):

1. For each question and ablation, it starts `sijill serve` with a fresh store and its own config.
2. It loads the question's history through `POST /sijill/v1/events`, keeping the dataset's timestamps.
3. It waits for the projector to catch up: `GET /sijill/v1/health` reports `lag` 0.
4. It asks the question through the proxy.
5. It reads memory use from the `X-Sijill-Memory-*` response headers, and total tokens from the summed `usage` (SPEC §8.1.6).

## Ablations

| Id | What the model gets |
|---|---|
| A0 | No memory. The newest sessions that fit the context, with their dates, sent straight to the model. |
| A1 | The question and the date through the proxy. Four memory tools; no L0, no projector. |
| A2 | A1 plus the projector (session titles and entities, L1). |
| A3 | A2 plus L0 injection. That is the `<sijill_memory>` block: known facts and a note about the memory tools. |
| A4 | A3 plus model-derived session summaries (SPEC §9.4.1), written by the answering model before the question is asked. |

LongMemEval histories have no notes and no projects, so they produce no L0 facts. On that benchmark, A3 differs from A2 only by the memory-tools note.

## Datasets

- **LongMemEval-S**: `longmemeval_s_cleaned.json` from [xiaowu0162/longmemeval-cleaned](https://huggingface.co/datasets/xiaowu0162/longmemeval-cleaned) (about 280 MB). Pass it with `--data`. `--per-type 10 --seed 0` picks a fixed subset of 10 questions per question type (60 in all); `--per-type 0` runs all 500.
- **Dogfood**: questions about the author's own coding-agent transcripts. They quote private transcripts, so the real set lives in `data/private/`, which git ignores. `data/dogfood.example.*.jsonl` shows the format:
  - **events:** sijill events in ingest form, with `source.ref` set.
  - **questions:** `id`, `type`, `question`, `answer`, `question_date`, and `evidence` (the `source.ref` of each supporting event).
  - **Making the events file:** `sijill-eval export-dogfood --store <store.db> --out data/private/dogfood-events.jsonl` writes it from an imported store. It reads the store file read-only.

## Reproducing the A0–A4 table for one model

You need Docker, the llama.cpp server image (`ghcr.io/ggml-org/llama.cpp:server-vulkan`; pass `--cpu` for no GPU) and GGUF files. One command builds sijill, starts llama.cpp, runs A0–A4, judges the answers and prints the table:

```bash
make -C eval ablate MODEL=qwen3-4b GGUF=/path/Qwen3-4B-Q4_K_M.gguf \
    JUDGE=qwen3-8b JUDGE_GGUF=/path/Qwen3-8B-Q4_K_M.gguf \
    DATA=/path/longmemeval_s_cleaned.json
```

This writes `eval/results/<dataset>-<model>.jsonl` and a `.md` table next to it. A run that stops resumes where it left off.

- **A4 is slow:** every session in a question's history is summarized first, which is one model call per session, and LongMemEval-S histories have about 48 sessions. On an 8 GB GPU, A4 takes several hours for 60 questions. Pass `ABLATIONS=A0,A1,A2,A3` to leave it out.

- **Your own model server:** use `uv run sijill-eval ablate --upstream http://host:port/v1 ...` against any OpenAI-compatible server.
- **Separate steps:** `run`, `judge` and `report` do the same work one step at a time.
- **Thinking off:** llama.cpp is started with `enable_thinking: false` in the chat template, so hybrid reasoning models answer directly.

## Judging

LongMemEval's official judge is GPT-4o. The harness asks one yes/no question per answer, following LongMemEval's per-type rules (off-by-one tolerance for temporal questions, the latest value for knowledge updates, a rubric for preferences, and abstention). With any other judge model, results are **unofficial**; each record names the judge it got and its `judge_prompt_version`.

Prompt version 2 adds two rules for small local judges: an answer that says the information is missing (or asks the user for it) is wrong, and a generic answer that ignores the user's details fails a preference rubric. A Qwen3-8B judge passed many such answers under version 1, which flattered the no-memory baseline. `judge` re-judges any record with an older version; `--ablations A0,A1` limits it to some ablations.

## Results format

One JSON line per (question, ablation), with:
- the question, the reference answer and the model's answer;
- latency, summed `usage`, `memory_calls` and `memory_result_tokens`;
- the full config (ablation, context size, budgets, subset and seed);
- the model, `spec_version`, `git_sha` (with `-dirty` if the tree had changes), and the judge verdict.

`sijill-eval report results.jsonl` prints the table. Latency is wall-clock time for the chat request only: ingest and the projector wait are recorded separately, in `prepare_s`.

## Tests

```bash
make eval    # builds sijill, then runs the unit tests and an end-to-end test against a fake model server
```
