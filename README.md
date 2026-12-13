# Sijill

An open, model-agnostic memory layer for LLM agents.

*Sijill* (سجل) was the register in which a qadi's court wrote down its cases in date order, to be consulted later. Sijill does the same for an agent's history.

- **Log everything.** Every turn is appended, verbatim, to an immutable event log (SQLite + FTS5).
- **Search, don't summarize.** Models retrieve with four read-only tools — `memory_describe`, `memory_search`, `memory_read`, `memory_query` — in a loop until they have what they need.
- **Caches, not memories.** An L0 hot cache and L1 scent index speed things up, but are always rebuildable from the log.
- **Any model.** The first adapter is an OpenAI-compatible proxy that sits in front of llama.cpp, vLLM, Ollama, LM Studio or a hosted API, with no client changes.

Status: specification draft 0.1. Everything in v0.1 except telemetry export is implemented: the store, the four tools and CLI, redaction, the Claude Code importer, the proxy (streaming included), the projector, model-written session summaries, and the eval harness. First results are in [`eval/results/`](eval/results/README.md). The MCP server is planned for v0.2.

## Does it help?

![Accuracy and median time per answer, without memory and with Sijill's memory tools](docs/img/memory-vs-no-memory.svg)

On small local models, giving the model Sijill's memory tools instead of the newest history that fits in its context raised accuracy by 8–13 points and cut the median answer time from 23–41 s to 8–9 s for Qwen3-8B. Read these as early numbers:

- The samples are small (60 and 53 questions). The clearest gains are Qwen3-8B on LongMemEval (p = 0.057) and on dogfood (p = 0.039 for its best ablation). The 4B differences are within noise.
- The judge is Qwen3-8B, not LongMemEval's official GPT-4o judge, so the scores are unofficial.
- The dogfood questions are about the author's own coding sessions and are private; only the aggregates are published.
- These runs predate a fix that stopped the memory tools from finding the question being asked. A re-run on the fixed code is in progress.

Details, all ablations and how to reproduce them: [`eval/results/`](eval/results/README.md). The chart is drawn by [`docs/img/make_readme_chart.py`](docs/img/make_readme_chart.py).

## Quick start

With an OpenAI-compatible model server already running on `127.0.0.1:8080` (llama.cpp, for example):

```bash
make build          # or unpack a release archive, which needs no Go
bin/sijill serve    # proxy on 127.0.0.1:8787, forwarding to 127.0.0.1:8080/v1
```

Then point your client's base URL at `http://127.0.0.1:8787/v1`. [`docs/local-llm.md`](docs/local-llm.md) covers setting up a local model server, the config file, and checking that memory works.

## Documents

| Document | Contents |
|---|---|
| [`docs/local-llm.md`](docs/local-llm.md) | Running and configuring Sijill with a local model |
| [`SKILL.md`](SKILL.md) | The memory commands and views, for shell-based agents (`sijill skill`) |
| [`CHANGELOG.md`](CHANGELOG.md) | Changes to the binary |
| [`spec/SPEC.md`](spec/SPEC.md) | The specification |
| [`spec/schemas/`](spec/schemas) | Event schema, tool contract, reference SQLite schema |
| [`PLAN.md`](PLAN.md) | Build order and acceptance criteria |
| [`CLAUDE.md`](CLAUDE.md) | Guidance for coding agents working in this repo |
| [`eval/`](eval/README.md) | The evaluation harness and how to reproduce the results |
| [`spec/checks/`](spec/checks) | Python checks for the spec, run by `make spec-check` |

Inspired by Hatchery's "The bitter lesson for agent memory" (Dec 2026).

## License

Apache-2.0. See [`LICENSE`](LICENSE).

SPDX-License-Identifier: Apache-2.0
