# CLAUDE.md — Sijill

Sijill is an open, model-agnostic memory layer for LLM agents: every turn goes into an immutable event log, and models retrieve from it through four read-only tools (`memory_describe`, `memory_search`, `memory_read`, `memory_query`). Derived layers (L0 hot cache, L1 scent index) are rebuildable caches over the log.

## Source of truth

- `spec/SPEC.md` is normative. Read the relevant section before implementing anything.
- `spec/schemas/event.schema.json`, `spec/schemas/tools.schema.json` and `spec/schemas/sqlite.sql` are part of the spec. Embed them in the binary (`embed.FS`) and use them directly: validate ingest against the event schema, build tool definitions from `x-sijill-tools`. `sqlite.sql` is the full current schema; the store applies frozen migrations from `internal/store/migrations/` (0001 is the first `sqlite.sql`), and a test checks they build exactly `sqlite.sql`. A schema change edits `sqlite.sql` and adds the next migration in the same change.
- `docs/architecture.md` explains how the code implements the spec: packages, request flow, concurrency, failure handling. Update it when a change makes it wrong.
- `PLAN.md` is the build order. Work one milestone at a time and tick its boxes when its acceptance criteria pass.
- If implementation shows the spec is wrong or unclear, change `SPEC.md` (and schemas) in the same change and add a line to `spec/CHANGELOG.md`. Never let code and spec silently disagree.

## Invariants (never break these)

1. Events are append-only. The only UPDATE is redaction (SPEC §11.2). The DB triggers enforce this; do not work around them.
2. No tool, endpoint or code path lets the model write to the log, L0 or L1.
3. Every derived row records its source events (`provenance`, `llm_cache_sources`).
4. The proxy fails open: if memory is unavailable, the user's request still goes through.
5. Recording never blocks forwarding: writes go through a bounded async queue.
6. Never log or store the `Authorization` header. Scrub secrets before every write.
7. Importers only read source transcripts; never modify or move them.
8. Telemetry never exports prompt or response content by default.

## Stack

- Go (current stable), standard library first: `net/http`, `log/slog`, `encoding/json`, `embed`, `context`.
- SQLite driver: `modernc.org/sqlite` (pure Go, no cgo), chosen in M0 by a spike test; see `docs/decisions/0001-sqlite-driver.md`. Build with `CGO_ENABLED=0`.
- ULIDs: `github.com/oklog/ulid/v2` with a monotonic entropy source.
- JSON Schema validation: a validator with draft 2020-12 support (for example `github.com/santhosh-tekuri/jsonschema`). In 2020-12, `format` is annotation-only by default: turn on format assertion, or parse timestamps explicitly (SPEC §7.2).
- Later: MCP via the official Go SDK (`github.com/modelcontextprotocol/go-sdk`), OTel via `go.opentelemetry.io/otel`.
- Check current versions and maintenance status before adding any dependency; keep the list short.
- Eval harness: Python in `eval/`, managed with `uv`, talking to the binary over HTTP only.

## Repo layout

```
cmd/sijill/              main, subcommands (serve, describe, search, read, query, import, redact, project, doctor, config, skill, version)
schemas.go, skill.go     embed spec/schemas and SKILL.md in the binary
internal/config/         sijill.yaml, SIJILL_* overrides, `sijill config check`
internal/store/          SQLite open/pragmas, migrations, Append, Redact, blobs, startup capability checks
internal/scrub/          secret patterns applied before writes
internal/search/         FTS query sanitizer, ranking, snippets
internal/sqlguard/       read-only connection, single-statement check, authorizer, timeout, caps
internal/tools/          the four tools: input validation, execution, output shaping, errors, budgets
internal/proxy/          OpenAI-compatible proxy: sessions, recording, injection, tool loop, streaming
internal/llm/            chat-completions client for model-derived projections
internal/projector/      watermarks, generations, entity extractors, L0 rules, summaries
internal/importers/      claudecode/ (then codex/)
internal/conformance/    conformance suite (SPEC §13), runs against the store interface
spec/                    SPEC.md, schemas/, checks/, CHANGELOG.md
eval/                    Python harness
testdata/                fixtures (recorded transcripts, upstream responses, golden outputs)
scripts/                 release build (dist.sh)
docs/                    architecture.md, local-llm.md (user guide)
docs/decisions/          short ADRs
docs/reviews/            dated reviews; a snapshot, not current state
```

## Conventions

- `context.Context` is the first parameter of anything that does I/O.
- Wrap errors with `%w`; map them to SPEC §6.6 error codes only at the tool boundary.
- Structured logging with `slog`; no `fmt.Println` outside the CLI's output layer.
- No package-level mutable state. Dependencies are passed in constructors.
- Define interfaces where they are consumed (for example `tools` depends on a small `Store` interface).
- Table-driven tests. Run `go test -race ./...`. Tests that hit SQLite use a temp file, not `:memory:`, so WAL and read-only connections behave as in production.
- The proxy is tested against a fake upstream (`httptest.Server`) replaying recorded responses from `testdata/`, including streamed SSE.
- Times: store and compare normalized UTC strings (SPEC §3.3). Use an injectable clock in tests.

## Commands

- `make build`: `bin/sijill`, without cgo.
- `make test` (`go test -race ./...`), `make lint` (`golangci-lint run`), `make conformance`.
- `make spec-check`: the Python checks in `spec/checks/`. Run it after changing the spec or schemas.
- `make eval`: the eval harness's own tests. `make -C eval ablate` reproduces results.
- `make vuln`: `govulncheck`. `make dist` and `make dist-check`: release archives, and that they are reproducible.

CI runs `make test`, `make lint`, `make spec-check`, `make eval`, `make vuln` and `make dist-check` or their equivalents. The conformance suite is part of `make test`.

## Working with the author's data

The first real dataset is the author's own Claude Code transcripts under `~/.claude/projects/`. Ask before reading them. Build the importer against small, anonymized fixtures in `testdata/` first, then run it on the real files with `--dry-run` to report counts and skipped record types before writing anything.
