# Build plan — Sijill

M0–M8 built v0.1 and are done. What comes after is under [Next](#next).

Work top to bottom. Each milestone ends with its acceptance criteria passing in `make test` (and `make lint`). Section numbers refer to `spec/SPEC.md`.

## M0 — Skeleton and driver spike

- [x] Go module, `cmd/sijill` with subcommand stubs, Makefile, golangci-lint config, CI running test + lint.
- [x] Spike test for each SQLite driver candidate: FTS5 present, JSON functions present, authorizer callback, interrupting a long query, WAL + read-only second connection.
- [x] Pick the driver; write `docs/decisions/0001-sqlite-driver.md`. (Chose `modernc.org/sqlite`.)
- [x] Port the spec checks from `spec/checks/` (DDL behavior, schema samples, cross-file consistency) into Go tests, or keep them as a CI step. (Kept as a CI step and `make spec-check`.)

**Done when:** spike tests pass for the chosen driver and the ADR records why.

## M1 — Store

- [x] `store.Open` applies pragmas (§4.1 S6), checks capabilities (S5), runs `sqlite.sql` as migration 0001.
- [x] `Append(ctx, []Event)`: validate against `event.schema.json`, normalize timestamps, assign ULID and `seq` in one transaction, truncate content over 32 KiB and store the blob (§3.4), idempotency on `source.ref` (§7.3).
- [x] Scrubber (§11.1) applied to content and payload before write, with tests for each pattern.
- [x] `Redact(ctx, target)` per §11.2, including FTS delete, blob cleanup, `llm_cache_sources` cleanup. (Reachable from `sijill redact` and `POST /sijill/v1/redact` since the P1 production work.)
- [x] Conformance tests: event schema, immutability, ordering under concurrent appends, idempotency, truncation, redaction.

**Done when:** those conformance areas pass and `sijill doctor` reports a healthy store.

## M2 — Tools and CLI

- [x] `internal/sqlguard`: read-only connection, single statement, authorizer restricted to `v_*` views, 2 s timeout, row and cell caps (§5.1).
- [x] `internal/search`: query sanitizer with fallback quoting and `query_used`, bm25 weights, snippets with « », filters, paging, empty-result hint (§6.3).
- [x] The four tools with input validation from `tools.schema.json`, error codes (§6.6), staleness fields.
- [x] CLI `describe`, `search`, `read`, `query` (JSON and human output) using the same code paths.
- [x] Conformance tests: search, read, query safety, views, errors.

**Done when:** the conformance suite for §13 (minus staleness) passes, and `sijill search` works on a fixture store.

## M3 — Claude Code importer (first real data)

- [x] Recorded, anonymized fixtures of Claude Code transcript files in `testdata/`. (Synthetic: written by hand, no real data.)
- [x] `sijill import claude-code [path]`: maps records to events, sets `parent_id` on tool results, `source.ref` per record, preserves timestamps, skips unknown record types with a warning, `--dry-run`.
- [x] Run on the author's transcripts (with permission): report sessions, events, skipped types; spot-check with `sijill search`.

**Done when:** re-importing the same files writes nothing new, and a handful of real lookups via the CLI find the right events.

## M4 — Proxy (non-streaming)

- [x] `sijill serve` with config (§12), loopback listeners, upstream pass-through for `/v1/models` and other routes.
- [x] Session identification: header, then chained-hash prefix matching (§8.1.2), persisted in `proxy_chains`.
- [x] Recording of only new messages, divergence handling with `compaction_marker` (§8.1.3), async bounded write queue.
- [x] Tool injection rules (§8.1.4), L0 injection into the first system message (§8.1.5).
- [x] Internal tool loop with budgets (§8.1.6, §6.8), internal events flagged.
- [x] Fail-open on store errors; `Authorization` never recorded.
- [x] Tests with a fake upstream: multi-turn session, resent history not double-logged, compaction, tool-name collision, `tool_choice: none`, loop with budget exhaustion, store down.

**Done when:** a real local model behind llama.cpp or Ollama answers a question that needs an earlier session, through the proxy, with the tool calls visible in the log as internal events.

## M5 — Proxy streaming

- [x] Forward text deltas immediately, buffer tool-call deltas, run the loop, continue in the same client stream with consistent ids and indexes, single `[DONE]` (§8.1.7).
- [x] Recorded SSE fixtures from at least two runtimes (for example llama.cpp server and Ollama) to catch format differences.

**Done when:** a streaming client (for example an OpenAI SDK script) gets one well-formed stream across a memory loop.

## M6 — Projector (deterministic)

- [x] Watermarks, generations, blue/green rebuild, `sijill project [--rebuild]` (§9.2, §9.3).
- [x] `l1_entities` extractors (§9.1) with tests per entity type.
- [x] `l0_facts` from `note` events and the current-project rule.
- [x] Staleness and redaction invalidation via `provenance` (§9.5); staleness conformance tests.
- [x] Session titles shown in search hits and `memory_describe`.

**Done when:** staleness conformance passes, and a rebuild with a bumped version swaps generations with no read seeing a partial state.

## M7 — Eval harness, first numbers

- [x] `eval/` Python project: loaders for LongMemEval-S and the dogfood set, ingest via `POST /sijill/v1/events` into a fresh store per run, runner that asks questions through the proxy, scorer per benchmark protocol.
- [x] Dogfood set: about 50 questions with reference answers and supporting event ids.
- [x] Ablations A0–A3 (§14.2) on at least two open model sizes; results as JSON lines with config, model, spec version and git SHA.
- [x] A short results note in `eval/results/README.md`.

**Done when:** one command reproduces the A0–A3 table for one model.

## M8 — Model-derived summaries

- [x] Session summaries via a configurable OpenAI-compatible endpoint, idle trigger, content-addressed `llm_cache` with `llm_cache_sources` (§9.4).
- [x] Ablation A4 added to the eval.

**Done when:** a rebuild with an unchanged prompt and model makes zero model calls, and A4 numbers exist.

## Next

v0.1.0 was released on 2026-12-12 with M0–M8 and the P0 and P1 items of the [M0–M8 review](docs/reviews/2026-12-m0-m8-review.md). The items below are not scheduled as milestones yet.

**Planned for v0.2**

- [ ] MCP server adapter (§8.2).

**Eval**

- [ ] Full LongMemEval-S re-run after the self-retrieval fix, with its per-question records committed. The first re-run's records were lost (`eval/results/README.md`).
- [ ] Dogfood re-run after the same fix.

**Open from the review** (its P2 list and low-severity findings)

- [ ] Backups: `sijill backup`, and a copy of the store before a migration.
- [ ] Observability: metrics on the admin port, or telemetry spans and metrics (§10).
- [ ] Failure handling: upstream timeouts, a deadline per tool call, giving up on a summary that keeps failing.
- [ ] A result budget derived from the model's context size.
- [ ] More secret patterns (Hugging Face, GitLab, npm and PyPI tokens, credentials in URLs).
- [ ] Remove the driver spike and its `mattn/go-sqlite3` dependency.

## Later

- OTLP receiver.
- `/v1/responses` and Anthropic `/v1/messages` front-ends.
- Embedding search extension and ablation A5.
- BEAM and LongMemEval-M; Codex importer.
- v2: Postgres backend, multi-tenant, crypto-shredding for backups.
