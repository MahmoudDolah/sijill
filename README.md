# Sijill

An open, model-agnostic memory layer for LLM agents.

*Sijill* (سجل) was the register in which a qadi's court wrote down its cases in date order, to be consulted later. Sijill does the same for an agent's history.

- **Log everything.** Every turn is appended, verbatim, to an immutable event log (SQLite + FTS5).
- **Search, don't summarize.** Models retrieve with four read-only tools — `memory_describe`, `memory_search`, `memory_read`, `memory_query` — in a loop until they have what they need.
- **Caches, not memories.** An L0 hot cache and L1 scent index speed things up, but are always rebuildable from the log.
- **Any model.** The first adapter is an OpenAI-compatible proxy that sits in front of llama.cpp, vLLM, Ollama, LM Studio or a hosted API, with no client changes.

Status: specification draft 0.1, implementation not started.

| Document | Contents |
|---|---|
| [`spec/SPEC.md`](spec/SPEC.md) | The specification |
| [`spec/schemas/`](spec/schemas) | Event schema, tool contract, reference SQLite schema |
| [`PLAN.md`](PLAN.md) | Build order and acceptance criteria |
| [`CLAUDE.md`](CLAUDE.md) | Guidance for coding agents working in this repo |
| [`spec/checks/`](spec/checks) | Python checks: `python3 spec/checks/test_ddl.py spec/schemas/sqlite.sql` and `python3 spec/checks/check_spec.py .` (needs `jsonschema`) |

Inspired by Hatchery's "The bitter lesson for agent memory" (Dec 2026).

## License

Apache-2.0. See [`LICENSE`](LICENSE).

SPDX-License-Identifier: Apache-2.0
