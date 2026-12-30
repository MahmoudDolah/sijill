# Sijill

An open, model-agnostic memory layer for LLM agents.

*Sijill* (سجل) was the register in which a qadi's court wrote down its cases in date order, to be consulted later. Sijill does the same for an agent's history.

- **Log everything.** Every turn is appended, verbatim, to an immutable event log (SQLite + FTS5).
- **Search, don't summarize.** Models retrieve with four read-only tools — `memory_describe`, `memory_search`, `memory_read`, `memory_query` — in a loop until they have what they need.
- **Caches, not memories.** An L0 hot cache and L1 scent index speed things up, but are always rebuildable from the log.
- **Any model.** The first adapter is an OpenAI-compatible proxy that sits in front of llama.cpp, vLLM, Ollama, LM Studio or a hosted API, with no client changes.

Status: [v0.1.0](https://github.com/MahmoudDolah/sijill/releases/tag/v0.1.0) is released, with binaries for Linux, macOS and Windows and a container image. The specification is still a draft (0.1). Everything in it for v0.1 except telemetry export is implemented: the store, the four tools and CLI, redaction, the Claude Code importer, the proxy (streaming included), the projector, model-written session summaries, and the eval harness. First results are in [`eval/results/`](eval/results/README.md). The MCP server is planned for v0.2.

## Does it help?

![Accuracy on LongMemEval-S and median time per answer, without memory and with Sijill](docs/img/memory-vs-no-memory.svg)

On small local models, Sijill's default setup (memory tools, projector and L0 cache) instead of the newest history that fits in the context raised LongMemEval-S accuracy from 16.7% to 35.6% for Qwen3-8B (15 questions gained, 4 lost, p = 0.019) and to 28.8% for Qwen3-4B (p = 0.12, within noise). In an earlier run, the memory tools also cut Qwen3-8B's median answer time from 23–41 s to 8–9 s. Read these as early numbers:

- The sample is small: 60 questions, one seed.
- The judge is Qwen3-8B, not LongMemEval's official GPT-4o judge, so the scores are unofficial.
- The accuracy numbers come from a re-run after a fix that stopped the memory tools from finding the question being asked. That re-run's per-question records were lost before they were committed; only its aggregates survive, and a full re-run is planned.
- The latency numbers, and everything on the dogfood set (53 questions about the author's own coding sessions, kept private), come from the earlier run, before that fix.

Details, all ablations and how to reproduce them: [`eval/results/`](eval/results/README.md). The chart is drawn by [`docs/img/make_readme_chart.py`](docs/img/make_readme_chart.py).

## Quick start

With an OpenAI-compatible model server already running on `127.0.0.1:8080` (llama.cpp, for example):

```bash
make build          # or download a release archive, which needs no Go
bin/sijill serve    # proxy on 127.0.0.1:8787, forwarding to 127.0.0.1:8080/v1
```

Then point your client's base URL at `http://127.0.0.1:8787/v1`. [`docs/local-llm.md`](docs/local-llm.md) covers setting up a local model server, the config file, and checking that memory works.

## Documents

| Document | Contents |
|---|---|
| [`docs/local-llm.md`](docs/local-llm.md) | Running and configuring Sijill with a local model |
| [`docs/architecture.md`](docs/architecture.md) | How the code works: packages, request flow, concurrency, failure handling |
| [`SKILL.md`](SKILL.md) | The memory commands and views, for shell-based agents (`sijill skill`) |
| [`CHANGELOG.md`](CHANGELOG.md) | Changes to the binary |
| [`spec/SPEC.md`](spec/SPEC.md) | The specification |
| [`spec/schemas/`](spec/schemas) | Event schema, tool contract, reference SQLite schema |
| [`PLAN.md`](PLAN.md) | Build order, acceptance criteria and what is next |
| [`CLAUDE.md`](CLAUDE.md) | Guidance for coding agents working in this repo |
| [`eval/`](eval/README.md) | The evaluation harness and how to reproduce the results |
| [`spec/checks/`](spec/checks) | Python checks for the spec, run by `make spec-check` |

Inspired by Hatchery's "The bitter lesson for agent memory" (Dec 2026).

## License

Apache-2.0. See [`LICENSE`](LICENSE).

SPDX-License-Identifier: Apache-2.0
