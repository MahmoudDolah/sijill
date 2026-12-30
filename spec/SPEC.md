# Sijill — Specification

*Sijill* (سجل) is the register in which a qadi's court recorded its cases, in date order, kept by a scribe and consulted later. It is still the everyday Arabic word for a log or record.

| | |
|---|---|
| **Version** | 0.1.0-draft |
| **Status** | Draft |
| **Date** | 2026-12-06 |
| **Reference implementation** | Go core (`sijill` binary), Python eval harness |

The key words MUST, MUST NOT, SHOULD, SHOULD NOT and MAY are used as described in RFC 2119.
Sections marked *(informative)* are explanation, not requirements.

---

## 0. Summary *(informative)*

Sijill is an open, model-agnostic memory layer for LLM agents. Every turn of every session is appended, verbatim, to an immutable **event log**. Agents retrieve from it by running a small loop of **search, read and query** calls, through four standard tools that any tool-calling model can use. Two optional **derived layers** (a hot cache and a scent index) make retrieval faster, but they are always rebuildable from the log and never replace it.

What Sijill standardizes:

1. **The event schema** (§3), the unit of storage.
2. **The tool contract** (§6), four tools with JSON Schema inputs and outputs.
3. **The query surface** (§5), a set of documented read-only SQL views.
4. **The ingest API** (§7), how harnesses and importers write events.
5. **Conformance** (§13), how to tell whether a backend complies.

What Sijill leaves to implementations: storage engine, ranking details, how derived layers are computed, and which wire protocols a given adapter speaks.

The design follows from one observation, argued in Hatchery's "The bitter lesson for agent memory" (Dec 2026): memory systems that compress experience at write time lose what later questions need, and capable models do better by searching the raw history at query time. Appendix B records the rationale and where this spec goes beyond that post.

---

## 1. Goals and non-goals

### 1.1 Goals

- **G1 Lossless.** Store everything that crossed the wire, except secrets scrubbed by policy (§11.1).
- **G2 Model-agnostic.** Work with any model that can call tools, local or hosted, through standard adapters.
- **G3 Closed-loop retrieval.** The model decides when it has enough and can always reach raw events.
- **G4 Rebuildable derived state.** Anything not in the log can be deleted and rebuilt from it.
- **G5 Measurable.** Every layer can be switched on and off and evaluated on its own (§14).
- **G6 Local-first.** A single binary and a single SQLite file are enough to run it.

### 1.2 Non-goals (v0.1)

- Multi-tenant hosting (planned for v2; storage sits behind an interface so this stays possible).
- Letting the model write memory. The harness records; the model only reads (§6.0).
- Semantic or embedding search as a requirement. It MAY be added as an optional extension (§6.7).
- Agent-to-agent memory sharing or memory transfer formats.

---

## 2. Architecture

```
 clients          MCP client     tool-calling client      agent with a shell
                      |                  |                        |
 adapters         MCP server     OpenAI-compatible proxy    CLI + read-only SQL
                      \                  |                        /
                       +---- tool contract: describe / search / read / query ----+
                       |                                                          |
 memory core      L0 hot cache      L1 scent index          L2 event log (source of truth)
                     ^                  ^                         ^
                     +---- projector ---+                         +---- ingestion
```

| Layer | Name | Hops to reach | Contents | Authority |
|---|---|---|---|---|
| L0 | Hot cache | 0 (injected into the prompt) | Small set of facts needed on most turns | Derived |
| L1 | Scent index | 1 | Session titles and summaries, entity → event pointers | Derived |
| L2 | Event log | 1+ | Every event, verbatim | **Source of truth** |

Components:

- **Adapters** expose the tool contract over a wire protocol. v0.1 defines the OpenAI-compatible proxy (§8.1) and the CLI (§8.3). MCP (§8.2) follows.
- **Ingestion** appends events: the proxy for live traffic, importers for existing transcripts, the ingest API for harnesses (§7).
- **Projector** is a background worker that builds L0 and L1 from L2 (§9).

Invariants:

- **I1.** L2 is append-only. The only permitted change to a stored event is redaction (§11.2).
- **I2.** Every derived row records the event ids it was derived from (provenance).
- **I3.** No tool lets the model write L0, L1 or L2.
- **I4.** If the memory core fails, adapters MUST fail open: the user's request proceeds without memory.

---

## 3. Event model

### 3.1 Event fields

The canonical JSON form is defined in `schemas/event.schema.json`. Summary:

| Field | Type | Req. | Set by | Description |
|---|---|---|---|---|
| `event_id` | string (ULID) | yes | store | Globally unique, lexicographically sortable by ingestion time. |
| `session_id` | string | yes | ingester | Groups events into a session. 1–128 chars of `[A-Za-z0-9_.:-]`. |
| `seq` | integer ≥ 1 | yes | store | Position within the session, contiguous from 1. |
| `ts` | string (RFC 3339, UTC) | yes | ingester | When the event **happened**. Importers and benchmarks MUST preserve original timestamps. |
| `ingested_at` | string (RFC 3339, UTC) | yes | store | When the store accepted it. |
| `actor` | enum | yes | ingester | `user`, `assistant`, `tool`, `system`, `harness`. |
| `kind` | enum | yes | ingester | See §3.2. |
| `name` | string | no | ingester | Tool name for `tool_call` / `tool_result`; otherwise optional label. |
| `content` | string | no | ingester | Human-readable text. This is what full-text search indexes. |
| `content_truncated` | boolean | yes | store | True if `content` was cut to the indexing limit (§3.4). |
| `blob_sha256` | string | no | store | Full original content, stored as a blob when truncated. |
| `payload` | object | no | ingester | Structured data for the kind (§3.2). Not full-text indexed. |
| `parent_id` | string (ULID) | no | ingester | Causal parent, e.g. a `tool_result` points at its `tool_call`. |
| `source` | object | yes | ingester | `{adapter, client?, model?, ref?}`. `ref` is an idempotency key (§7.3). |
| `attrs` | object | no | ingester | Flat map of string → scalar. Keys use OTel GenAI names where a mapping exists (Appendix A), otherwise `sijill.*`. |
| `internal` | boolean | yes | ingester | True for memory-tool traffic generated by Sijill itself (§8.1.6). Excluded from search by default. |
| `redacted` | boolean | yes | store | True once redacted (§11.2). |
| `schema_version` | string | yes | store | Event schema version, `"0.1"`. |

### 3.2 Kinds and payloads

| `kind` | Typical `actor` | `payload` |
|---|---|---|
| `message` | user, assistant, system | `{role, finish_reason?}` |
| `tool_call` | assistant | `{tool_call_id, arguments}` — `arguments` is the parsed JSON object when valid, else the raw string |
| `tool_result` | tool | `{tool_call_id, is_error}` |
| `feedback` | user, harness | `{target_event_id?, signal, score?}` — `signal` ∈ `positive`, `negative`, `correction`, `task_result` |
| `note` | user | `{}` — something the user explicitly asked to be remembered; `content` holds it |
| `session_start` | harness | `{cwd?, project?, client_version?}` |
| `session_end` | harness | `{reason?}` |
| `compaction_marker` | harness | `{kept_prefix_len, dropped_count}` — the client rewrote its own history (§8.1.3) |
| `redaction` | harness | `{target: {event_ids?, session_id?, before?, after?}, reason?}` |

Implementations MUST accept unknown `payload` fields and MUST NOT reject events whose `attrs` contain unknown keys.

### 3.3 Identity and ordering

- `event_id` MUST be a ULID generated by the store, monotonic within one store process.
- The store MUST normalize `ts` and `ingested_at` to UTC with exactly six fractional digits and a trailing `Z` (`2026-12-06T23:54:33.116198Z`), so string order equals time order.
- Ingesters SHOULD set `parent_id` on every `tool_result` to its `tool_call` event. Unlike `payload.tool_call_id`, `parent_id` survives redaction.
- `seq` MUST be assigned by the store at append time, as `max(seq)+1` within the session, inside the same transaction as the insert.
- Ordering within a session is by `seq`. Ordering across sessions is by `ts`, then `event_id`.

### 3.4 Content limits

- `content` of up to **32,768 bytes** (UTF-8) is indexed whole.
- Longer content MUST be stored whole in the blob store, keyed by the SHA-256 of its (scrubbed, §11.1) UTF-8 bytes. The indexed `content` then holds at most the first 24,576 bytes, the 19-byte marker `\n…[truncated]…\n`, and at most the last 8,192 bytes, each part cut on a character boundary, and `content_truncated` is true. A truncated `content` is therefore up to 32,787 bytes.
- `memory_read` (§6.4) returns indexed content by default and the full blob only when asked.

---

## 4. Storage (reference: SQLite)

The normative requirements are behavioral (§4.1). The reference DDL is `schemas/sqlite.sql`.

### 4.1 Requirements

- **S1.** The event table MUST reject `DELETE`, and MUST reject `UPDATE` except the redaction transition (§11.2). The reference DDL enforces this with triggers so that a bug in application code cannot violate I1.
- **S2.** Full-text search MUST cover `content` and `name`. The reference uses an FTS5 external-content table with `porter unicode61` tokenization.
- **S3.** Append MUST be atomic: event row, FTS row, blob (if any) and deterministic projections (§9.2) commit in one transaction.
- **S4.** The store MUST record its schema version and run forward-only migrations. `schemas/sqlite.sql` is always the full current reference schema; a store created by an earlier version reaches it through migrations, never by re-running the file.
- **S5.** The store MUST verify at startup that FTS5 and JSON functions are available and refuse to start otherwise. The reference store also requires SQLite 3.43 or later, for FTS5's `secure-delete` option (§11.2).
- **S6.** SQLite stores SHOULD run with `journal_mode=WAL`, `foreign_keys=ON`, `secure_delete=ON` (so redacted content is overwritten on disk, §11.2) and a busy timeout of at least 5 s. `synchronous=NORMAL` is allowed in WAL mode (the reference uses it): a power cut can lose the last commits but cannot corrupt the store.

### 4.2 Tables (reference)

| Table | Kind | Purpose |
|---|---|---|
| `events` | log | The event log. |
| `events_fts` | index | FTS5 index over `events.content`, `events.name`. |
| `blobs` | log | Full content of truncated events, by SHA-256. |
| `sessions` | deterministic projection | One row per session: first/last event, counts, client, model, project. |
| `l1_session_summaries` | model-derived projection | Title, summary, topics per session. |
| `l1_session_titles` | deterministic projection | A rule-based title per session (§9.1.3), used when there is no summary title. |
| `l1_entities` | deterministic projection | Entity (file path, URL, error name, …) → event. |
| `l0_facts` | projection | Hot facts with values and provenance. |
| `provenance` | projection metadata | (derived table, derived key) → source event id. |
| `projection_state` | projection metadata | Version, generation, watermark, status per projection. |
| `llm_cache` | projection metadata | Content-addressed cache of model-derived outputs. |
| `meta` | store metadata | Schema version, store id, created time. |

---

## 5. Query surface

The `memory_query` tool (§6.5) and `sijill query` CLI run SQL against **documented views only**. Views are the public, versioned contract; base tables may change between versions.

| View | Columns |
|---|---|
| `v_events` | `event_id, session_id, seq, ts, actor, kind, name, content, content_truncated, parent_id, tool_call_id, is_error, model` — excludes `internal` events; `content` is NULL when redacted |
| `v_sessions` | `session_id, started_at, last_event_at, event_count, client, model, project, title, summary, summary_stale, title_stale` — `title` is the summary's title when there is one, else the rule-based title |
| `v_tool_calls` | `call_event_id, result_event_id, session_id, ts, name, arguments, is_error, result_excerpt` — public tool calls with their results: a call's result is the `tool_result` whose `parent_id` is the call, else any `tool_result` in the same session with the same `tool_call_id` and no `parent_id`; a call with no result has one row with NULL result columns |
| `v_feedback` | `event_id, session_id, ts, signal, score, target_event_id, content` |
| `v_facts` | `key, value, as_of_event_id, stale, source_event_ids` |
| `v_entities` | `entity_type, value, event_id, session_id, ts` |

Column types and semantics are defined in `schemas/sqlite.sql` and returned by `memory_describe`. Adding a column is a minor version change; removing or renaming one is a major change.

Views are queried under a short time limit (§5.1 Q4), so a view MUST NOT need work that grows faster than its result: each joined row is found by an index lookup, not a scan of the log.

### 5.1 Query safety

An implementation of `memory_query` MUST:

- **Q1.** Run on a separate read-only connection (`mode=ro` and `PRAGMA query_only=ON`).
- **Q2.** Accept exactly one statement, which must be a `SELECT` or `WITH … SELECT`.
- **Q3.** Reject `ATTACH`, `PRAGMA`, and any write, using the driver's authorizer or `sqlite3_stmt_readonly` plus statement inspection.
- **Q4.** Enforce a wall-clock timeout (default 2 s) by interrupting the statement.
- **Q5.** Cap returned rows (default 100, max 500) and cell size (default 2,000 chars, longer values cut with `…`).
- **Q6.** Read only through the views in §5. A statement that reads any other table or view, directly or through a subquery or CTE, is rejected with `forbidden`. The views hide data on purpose (internal events, `payload`, `attrs`, blobs, projector and proxy state), and base tables are not part of the versioned contract. The mechanism is the implementation's choice (for example an authorizer, or a database role granted SELECT on the views only); the reference SQLite mechanism follows.

In SQLite, Q6 is enforced with an authorizer callback, which is why the reference driver must support one. The authorizer's `SQLITE_READ` callback reports the inner-most view as its last argument, so the rule is: allow `SQLITE_SELECT`, `SQLITE_RECURSIVE` and allowlisted `SQLITE_FUNCTION`; allow `SQLITE_READ` when the table or the reporting view is one of the views in §5 (exact name, not a prefix), or when the read has no schema name (a recursive CTE reading itself; stored tables always report one); deny everything else.

The function allowlist MUST include the functions the views themselves call (SQLite authorizes a view's body when the view is used) and MUST NOT include `load_extension`, functions that read files or change state, or functions that build large values from a small input (`randomblob`, `zeroblob`). The reference allowlist is SQLite's core scalar, aggregate, window, date/time and JSON scalar functions, plus the `LIKE`, `GLOB`, `->` and `->>` operators, which SQLite authorizes as functions.

SQLite reports a CTE's name in the same argument as a view's, so `WITH v_events AS (SELECT … FROM events) SELECT … FROM v_events` passes the authorizer while reading a base table. An implementation that enforces Q6 with the authorizer MUST therefore also reject, as `forbidden`, any statement that defines a CTE whose name starts with `v_` (case-insensitive, quoted or not). (Verified against SQLite 3.54.1 with the reference DDL; see `docs/decisions/0001-sqlite-driver.md`.)

---

## 6. Tool contract

Exact input and output schemas are in `schemas/tools.schema.json`. This section is normative for behavior.

### 6.0 Principles

- Four read-only tools: `memory_describe`, `memory_search`, `memory_read`, `memory_query`. Names use underscores so they are valid function names in every major tool-calling format.
- There is no write tool. A user's "remember this" is captured by the harness as a `note` event.
- Results favor **information scent**: ids, titles and short snippets first, full content only on `memory_read`.
- Every derived value in a result carries `stale` and, where relevant, `as_of_event_id`.
- Errors are returned as tool results, not transport errors (§6.6), so the model can recover.
- Input schemas are flat objects with no top-level `oneOf`/`anyOf`, so they work with strict tool modes and grammar-constrained decoding in local runtimes. Cross-field rules (such as `memory_read`'s modes) are checked by the server and reported as `invalid_argument`.

### 6.1 Tool descriptions

Adapters MUST present these descriptions to the model (they MAY append, not replace):

- **memory_describe** — "Overview of your long-term memory: what is stored, recent sessions, known facts, and the SQL views you can query. Call this first if you are unsure where to look."
- **memory_search** — "Full-text search over past events (messages, tool calls, results). Returns short snippets with event ids. Use quotes for phrases, OR for alternatives, a trailing * for prefixes. Search again with different words if results are thin."
- **memory_read** — "Read full events by id, or a window of events around one event in a session. Use after memory_search to see context."
- **memory_query** — "Run one read-only SQL SELECT against the memory views (see memory_describe). Use for counts, filters, joins and 'latest value of X' questions."

### 6.2 memory_describe

Input: `{include?: ["store","facts","sessions","views","help"]}` (default: all).

Output includes: store stats (`event_count`, `session_count`, `first_ts`, `last_ts`, `sijill_version`, `schema_version`); up to 20 L0 facts; the 10 most recent sessions with titles (and summaries, when there are any; §9.4.1); the view catalog with column descriptions; a short search-syntax help string; and the caller's remaining budget (§6.8).

### 6.3 memory_search

Input: `query` (required), optional filters `session_id`, `actor[]`, `kind[]`, `since`, `until`, `include_internal` (default false), and paging `limit` (default 10, max 50), `offset`.

Behavior:

- **Query syntax.** Accept bare terms, `"phrases"`, `OR`, `AND`, `NOT` (uppercase, as in FTS5), balanced parentheses, and a trailing `*` on a term or phrase. Every other token, including column filters (`content:foo`), `NEAR(…)`, `^` and terms with punctuation (`prc-usd`, `a.b`), is treated as literal text by quoting it, never as an FTS5 operator and never as an error. A NUL character separates tokens, like a space.
- **Repair.** In FTS5, `AND`, `OR` and `NOT` are all binary, so `a AND NOT b`, a dangling `OR` or a leading `NOT` would not parse. Before the query runs, these rules are applied until none applies: an unmatched `)` is dropped and an unmatched `(` is closed at the end; empty parentheses are dropped; `AND NOT` becomes `NOT`; a `NOT` with no term or group on its left is dropped together with the term or group it applies to (FTS5 cannot search for "everything but `b`", and searching `b` instead would invert the query); any other operator without a term or group on each side is dropped. A query left empty returns no hits. If the result still fails to parse, retry once with every token quoted. Always report the query actually run in `query_used`; when it was repaired or quoted, the result's `hint` says so, whether or not there are hits.
- **Filters.** `since` and `until` are RFC 3339 timestamps, normalized as in §3.3; an unparsable value is `invalid_argument`. A `session_id` that names no session is `not_found`.
- **Ranking.** `bm25` with `content` weighted 1.0 and `name` weighted 2.0, ties broken by newer `ts`. Implementations MAY use other ranking and MUST report it in `memory_describe.help`.
- **Snippets.** Each hit carries a snippet of about 32 tokens around the match, with matches wrapped in `«` `»`.
- **Empty results.** Return `hits: []` and a `hint` suggesting broader terms, `OR` alternatives or prefixes.
- Each hit includes `session_title` from L1 when available (and `session_title_stale`).

### 6.4 memory_read

Input is exactly one of:

- `{event_ids: [...]}` (1–20 ids), or
- `{session_id, around_event_id?, before?, after?}` (window; defaults 5 and 5, max 25 each; without `around_event_id`, the session's last events), or
- `{session_id, from_seq, to_seq}` (range, max 50 events).

Optional: `max_chars_per_event` (default 4,000, max 32,768), `full_content` (default false; when true and a blob exists, return the blob, still capped by `max_chars_per_event`).

Redacted events are returned with `content: null` and `redacted: true` so the model can see a gap exists.

Internal events (§8.1.6) are returned in `event_ids` mode, since `memory_search` with `include_internal` can surface their ids, and skipped in window and range modes, so a window counts only public events. Without `around_event_id`, a window is the session's last `before + 1 + after` public events (11 by default). In `event_ids` mode, ids that match no event are listed in `missing_event_ids`; the call fails with `not_found` only when none match. In window mode, an `around_event_id` that is unknown or belongs to another session is `not_found`. More than one mode, or none, is `invalid_argument`.

### 6.5 memory_query

Input: `{sql, params?, limit?}`. Output: `{columns, rows, row_count, truncated, elapsed_ms}`. Safety per §5.1. An infinite float, which JSON cannot hold, is returned as the string `"Infinity"` or `"-Infinity"`.

### 6.6 Errors

Every tool returns either a result object or `{"error": {"code", "message", "hint?"}}`.

| `code` | Meaning |
|---|---|
| `invalid_argument` | Input failed schema validation, or asked for a result larger than the turn's remaining result budget (§6.8). |
| `syntax_error` | Search or SQL syntax could not be parsed. |
| `not_found` | Unknown event or session id. |
| `forbidden` | SQL tried to write, attach, pragma, or read outside the views. |
| `timeout` | Query exceeded its time limit. |
| `budget_exhausted` | Per-turn budget used up (§6.8). |
| `unavailable` | Store not reachable. Adapters treat this as fail-open (I4). |
| `internal` | Anything else. |

### 6.7 Extensions

Implementations MAY add tools prefixed `memory_x_` (for example `memory_x_semantic_search`). Conformance (§13) only covers the four core tools. Extensions MUST NOT write to the store.

### 6.8 Budgets

Adapters that run a tool loop on the model's behalf (§8.1) MUST enforce per-turn limits:

| Limit | Default |
|---|---|
| Memory tool calls per user turn | 8 |
| Memory result size per user turn | 12,000 tokens (estimated as bytes/4) |
| Wall time spent in memory tools per turn | 10 s |

When a limit is hit, the next memory tool call returns `budget_exhausted` with hint "Answer with what you have." Remaining budget is reported by `memory_describe`.

No single result may take the turn past its result-token limit. A call whose result would be larger than the result tokens left returns `invalid_argument` instead, with a message naming both sizes and a hint to ask for less (fewer ids, a smaller window or `max_chars_per_event`, a lower `limit`). The refusal counts as a call and is charged its own size, so a smaller request can still fit. Without this, one `memory_read` (up to 20 events of 4,000 characters by default) could overshoot the limit several times over.

---

## 7. Ingest API

### 7.1 Interface

The store exposes one write operation, `Append(events[]) → results[]`. Over HTTP (admin listener only, §8.1.8):

```
POST /sijill/v1/events
Content-Type: application/json

{"events": [ <event without store-assigned fields> ]}
→ 200 {"results": [{"event_id", "session_id", "seq", "duplicate": bool}]}
```

Store-assigned fields (`event_id`, `seq`, `ingested_at`, `content_truncated`, `blob_sha256`, `redacted`, `schema_version`) MUST be ignored if supplied.

The admin listener also serves redaction (§11.2), which is not an append and never reachable by a model:

```
POST /sijill/v1/redact
Content-Type: application/json

{"target": {"event_ids": [...], "session_id": "...", "before": "<ts>", "after": "<ts>"}, "reason": "...", "dry_run": false}
→ 200 {"redaction_event_id", "event_ids": [...], "session_ids": [...], "dry_run": bool}
```

Unknown body fields are `invalid_argument` (a misspelled selector must not change the target); an unknown event or session is `not_found` (404).

### 7.2 Validation

Events MUST validate against `schemas/event.schema.json`. Store-assigned fields are removed before validation, so a supplied value is ignored rather than rejected (§7.1). Events of kind `redaction` are rejected with `invalid_argument`: only the redaction operation (§11.2) writes them. A batch is all-or-nothing. JSON Schema 2020-12 treats `format` as an annotation by default, so implementations MUST either enable format assertion or parse `ts` explicitly; an unparseable `ts` is `invalid_argument`.

### 7.3 Idempotency

If `source.ref` is present it MUST be unique per store. Appending an event whose `source.ref` already exists returns the existing ids with `duplicate: true` and writes nothing. Importers MUST set `source.ref` (for example `claude-code:<file-path>:<message-uuid>`), so re-imports are safe.

### 7.4 Importers (v0.1)

- **Claude Code** transcripts (`~/.claude/projects/**/*.jsonl`). The format is not a published standard; the importer is best-effort, tested against recorded fixtures, and MUST skip unknown record types with a warning rather than fail.
- **Codex** transcripts: planned, same rules.
- **Benchmark loaders** (eval harness, §14) use the HTTP ingest API and MUST preserve dataset timestamps in `ts`.

---

## 8. Adapters

### 8.1 OpenAI-compatible proxy (v0.1)

The proxy sits between any OpenAI-compatible client and any OpenAI-compatible model server (llama.cpp, vLLM, Ollama, LM Studio, or a hosted API). It records traffic and gives the model the memory tools, with no client changes.

#### 8.1.1 Endpoints

| Endpoint | Behavior |
|---|---|
| `POST /v1/chat/completions` | Full memory behavior, streaming and non-streaming. |
| `GET /v1/models` | Pass through. |
| Anything else under `/v1/` | Pass through unchanged, not recorded. |

Planned: `/v1/responses` (Open Responses) and Anthropic `/v1/messages` front-ends. Each is a translation layer onto the same core and MUST NOT change the event schema or tool contract.

#### 8.1.2 Session identification

In order of precedence:

1. Header `X-Sijill-Session: <id>`.
2. Prefix matching: the proxy keeps, per session, a hash chain of normalized messages (`role` + `content` + tool calls, whitespace-trimmed), where `hash_k = sha256(hash_{k-1} || message_k)`. Because each hash covers the whole prefix, the longest match is a single indexed lookup over the request's chain hashes. A request continues the session with the longest matching prefix, provided the match covers at least the system message (if any) and the first user message.
3. Otherwise a new session is created, with a `session_start` event.

Session hash chains MUST be persisted (they are rebuildable from the log) so sessions survive restarts.

Normalization (reference): a message hashes as its `role`, its text (a string `content`, or the `text` parts of an array joined by newlines, other parts as their compact JSON), its `tool_call_id`, and each tool call's `id`, `name` and canonical arguments, each trimmed and separated by a zero byte. Canonical arguments are the `arguments` JSON parsed and re-encoded with sorted object keys, no insignificant whitespace, and numbers as IEEE 754 doubles, so a client that parses the arguments it received and serializes them again still matches; arguments that are not valid JSON are used as sent, trimmed. Hashes cover the messages as the client sent them, before any injection (§8.1.4, §8.1.5). After a response, the returned assistant message is added to the chain, so the client's next request matches it. When several sessions share the longest matching prefix, the most recently active one wins.

#### 8.1.3 Recording

- Only messages **after** the matched prefix are appended, so the resent history is not logged twice.
- If the request diverges from the stored chain inside the session (the client edited or compacted its history), the proxy appends a `compaction_marker` and then the divergent messages with `attrs["sijill.replayed"]=true`. The marker's `kept_prefix_len` is the matched prefix length and `dropped_count` the number of stored chain messages after it; the stored chain is then replaced from that point by the request's.
- Messages from the request are recorded with `ts` set to the time the proxy received it; the response with the time it arrived.
- After the upstream response completes, the assistant message and any tool calls are appended.
- **Turn isolation.** A turn is one chat request, from its arrival until the proxy has answered it or given up (upstream error, fail open, client gone). Memory tools run during a turn MUST NOT see any event recorded from that turn: the request's messages (including its system prompt and any replayed history), the turn's internal memory calls and results (§8.1.6), and its response. Nor may anything derived from them (store stats in `memory_describe`, `v_sessions` counts and titles, L0 facts, entities). Everything in the request is already in the model's context, so hiding it loses nothing; returning it makes the model quote the question back as if it were a memory, and makes the question the newest event in date-range queries. Events of earlier turns, including earlier turns of the same session, stay visible. The proxy meets this by holding the turn's events and queueing them only when the turn ends, in order (request, internal calls and results, response), whatever way it ends, so the request is always recorded. Recorded `ts` values are unchanged: request messages still carry the time the request was received.
- A client's own tool results arrive in the next request and are recorded as `tool_result` events linked by `tool_call_id`.
- Recording MUST NOT delay forwarding of the upstream response to the client by more than the time to enqueue the write. Writes happen asynchronously through a bounded queue; if the queue is full the proxy drops the turn's write, logs an error, and increments a counter; the client's next request records the turn (see "One turn, one write"). It never blocks the client.
- **Overlapping requests.** Two requests of one conversation can be in flight at once (a client retry after a timeout, parallel sub-agents that share a prefix). Finding the matching session and claiming the request's messages in the session chain MUST be one atomic step, so the second request finds the first one's new messages already claimed and records only what is new to it. A response is chained after the messages of the request it answers, not after whatever the chain ends with when it arrives; if an overlapping request replaced the chain meanwhile, the conversation whose response arrived last becomes the chain. A session's turns are written in the order they claimed the chain, so a question is never logged after an answer to it: a turn that finishes first waits (without delaying its client) for the earlier turn's write.
- **One turn, one write.** A turn's events and its session chain update (§8.1.2) are written in one transaction, so either all of them are stored or none. If the write fails, or is dropped because the queue is full, the proxy MUST also take the turn's messages back out of its in-memory chain, so the client's next request matches less and records them then (or a later one does, if that write is lost too). A turn of the session still in flight that had matched any of those messages MUST NOT put them back: its events are recorded, but it no longer updates the chain, so they may be recorded twice, never lost. If the lost turn diverged, its `compaction_marker` is lost too, so the next request MUST be treated as diverging from the same point: it writes the marker, with `dropped_count` covering the messages the lost turn had dropped, and flags the messages it records as replayed. The health counters (§8.1.8) count turns: `dropped_writes` and `failed_writes` are turns not recorded at that point.

#### 8.1.4 Tool injection

- The four memory tools are added to the request's `tools`.
- If the client set `tool_choice` to `"none"` or forced a specific function, no tools are injected.
- If a client tool's name collides with a memory tool, the client's tool wins, memory tools are not injected for that request, and a warning is logged.

#### 8.1.5 L0 injection

When enabled (default on), the proxy adds an L0 block to the system prompt: up to 800 tokens of facts from `l0_facts` (non-stale first), plus a two-line note that memory tools exist. Because many chat templates accept only one system message, the block is **appended to the first system message**, or inserted as a new first system message if there is none. It is delimited as `<sijill_memory> … </sijill_memory>`. The note about memory tools is included only when the tools were injected (§8.1.4); with no facts and no tools, no block is added.

#### 8.1.6 Internal tool loop

When the model calls memory tools:

1. The proxy executes them (respecting §6.8), appends the calls and results to the conversation, and calls upstream again.
2. This repeats until the model returns a response with no memory tool calls, or the budget is exhausted.
3. The client sees only the final response. If the final response contains client tool calls, they are returned to the client as normal.
4. If a response mixes memory and client tool calls, the proxy executes the memory calls and re-queries; it does not return a partial set of client calls. The assistant turn it appends carries only the memory calls, since the client calls have no results.
   Once the budget is exhausted, the calls that hit it get `budget_exhausted` results, and the next upstream request is sent without memory tools, so the model has to answer. The proxy also withdraws the memory tools after `max_calls + 2` upstream rounds, as a backstop.
   **Late memory calls.** A memory tool call in a response to a request sent without memory tools is never returned to the client, which did not declare that tool. The first time, each such call gets a `budget_exhausted` result without running, and the proxy re-queries once more, still without memory tools (client calls in that response are dropped, as for any mixed response). If the response after that still has memory calls, they are removed from it; its client calls and text are returned, and if no call is left a `finish_reason` of `"tool_calls"` becomes `"stop"`. This applies only when the memory tools were injected for the request (§8.1.4); otherwise a `memory_*` call is the client's own tool and is returned like any client call.
5. All memory tool calls and results are recorded with `internal: true`, late calls (rule 4) included; a late call removed from the final response is recorded without a result.
6. **Usage and memory accounting.** A non-streamed final response's `usage` has `prompt_tokens`, `completion_tokens` and `total_tokens` summed over all upstream rounds of the turn, as for streams (§8.1.7 rule 5); other usage fields come from the last round. When the memory tools were injected, a non-streamed response also carries `X-Sijill-Memory-Calls` (memory calls begun this turn, including any answered `budget_exhausted`) and `X-Sijill-Memory-Result-Tokens` (the result tokens charged to the turn's budget, §6.8). A streamed response does not carry them, because its headers are sent before the tool loop ends.

#### 8.1.7 Streaming

When the client requests `stream: true`:

- Text deltas are forwarded immediately.
- Tool-call deltas are buffered until the upstream stream ends.
- If buffered calls include memory tools, the proxy runs the loop (§8.1.6) and streams the follow-up upstream response into the **same** client stream, under one completion id, re-indexing tool-call `index` values so they are consistent. The client receives a single `[DONE]`.
- Text the model emitted before a memory call ("let me check…") reaches the client. This is accepted behavior in v0.1.

The rules in detail:

1. **Forwarding.** Each upstream chunk is forwarded as it arrives, with its `tool_calls` removed from the delta and its `finish_reason` and any usage-only chunk held back. Other delta fields (for example `reasoning` or `reasoning_content`) pass through unchanged. A chunk left with nothing to deliver (a delta that is empty or holds only an empty or null `content`, and no `finish_reason`) is dropped; a first-round delta that carries `role` is still delivered.
2. **Buffering.** Tool-call deltas are merged by their `index`: `id`, `type` and `function.name` come from the first fragment that carries them, and `function.arguments` fragments are concatenated. Runtimes differ here (some send each call whole in one chunk, others split the arguments over many chunks); both are valid.
3. **End of a round.** When the upstream stream ends (`[DONE]` or end of body) and the buffered calls hold no memory calls, the proxy sends the client calls in one chunk, numbered from `index` 0 in order, then the held `finish_reason`, then usage, then a single `data: [DONE]`.
4. **Follow-up rounds.** Follow-up upstream requests are streamed too. Their chunks are sent with the `id` and `created` of the first upstream response, and without `role` in the delta. Client calls in a mixed round are dropped, as in §8.1.6.
5. **Usage.** If upstream sent usage, the client gets one usage chunk at the end whose `prompt_tokens`, `completion_tokens` and `total_tokens` are summed over all rounds; other usage fields come from the last round.
6. **Recording.** The recorded assistant message holds all the `content` the client received across rounds, since that is what the client sends back next turn (§8.1.2). The internal tool-call events of a round carry only the calls, so no text is recorded twice. If the client disconnects mid-stream, the response is not recorded and not added to the chain.
7. **Errors.** If the first upstream response is not a `200` event stream, it is returned to the client unchanged. If a follow-up upstream request fails once the client stream has started, the proxy sends one event `data: {"error": {"message": ..., "type": "upstream_error"}}` and then `data: [DONE]`.
8. **Fail open mid-stream.** If a memory tool returns `unavailable` or `internal`, the proxy re-sends the client's original request upstream, without memory tools or L0, and streams its response into the same client stream. Text already sent stays. Memory calls in that response are removed at once (§8.1.6 rule 4), since nothing can answer them.
9. **Several choices.** A streaming request with `n` greater than 1 is forwarded unchanged and not recorded.

#### 8.1.8 Security and operations

- Binds to `127.0.0.1` by default. The admin API (`/sijill/v1/*`) runs on a separate listener, also loopback-only by default.
- **Browsers are not clients.** A loopback address does not keep web pages out: a page can send a CORS-simple POST (`text/plain`, no preflight) to `127.0.0.1`, and DNS rebinding can point the page's own name at `127.0.0.1` so that its reads succeed too. Through the admin API such a page could plant a `note`, which becomes an L0 fact in every later system prompt. Both listeners therefore MUST reject:
  - a request whose `Host` header names neither an IP address, `localhost` or a `*.localhost` name, nor a host the operator allowed (`allowed_hosts`, §12); DNS rebinding needs a name, so this defeats it;
  - a cross-origin browser request with an unsafe method, detected by `Sec-Fetch-Site` (`cross-site` or `same-site`) or, without it, by an `Origin` whose host differs from `Host`. Programs send neither header and are unaffected.
- The admin API MUST also reject a request with a body unless its `Content-Type` is `application/json`, which a page can send only after a CORS preflight that Sijill never approves. When `admin.token` is set, every admin request MUST carry `Authorization: Bearer <token>`. The token is never logged.
- The `Authorization` header is passed upstream unchanged and MUST NOT be logged or recorded.
- Secret scrubbing (§11.1) runs before any write.
- **Fail open (I4).** If the store is unavailable, or a memory tool fails with `unavailable` or `internal`, the proxy forwards the request without memory tools and L0, and the user's request still completes.
- Upstream errors are returned to the client unchanged.
- `GET /sijill/v1/health` (admin listener) returns `store` (whether memory is available), the recording queue counters `queued_writes`, `dropped_writes` and `failed_writes`, `divergences` (requests whose history diverged from their session's chain since start, §8.1.3; one that climbs with every turn means a client rewrites its history and the log grows with each replay), and `projections`: one object per projection with `name`, `version`, `status`, `generation`, `watermark` and `lag` (log positions not yet processed). A client that has just ingested events knows a projection has caught up when its `lag` is 0. `projections` is empty when the store is unavailable.

### 8.2 MCP server (planned, v0.2)

Exposes the four tools over MCP (stdio and Streamable HTTP), targeting the current stable MCP revision. It does not record traffic by itself; the host's transcripts reach the log through importers or the proxy.

### 8.3 CLI

`sijill` subcommands call the same code paths as the tools, so the CLI doubles as a test harness and a shell-agent interface:

| Command | Purpose |
|---|---|
| `sijill serve` | Run the proxy (and admin API). |
| `sijill describe` / `search` / `read` / `query` | The four tools, JSON in and out (`--json`) or human-readable. |
| `sijill import claude-code [path]` | Import transcripts. |
| `sijill redact --event <id> \| --session <id> \| --before <ts> \| --after <ts> [--dry-run] [--yes] [--vacuum]` | Redaction (§11.2). Lists the targets and asks for confirmation before writing unless `--yes`; `--dry-run` only lists them; `--vacuum` compacts the file afterwards (alone, it only compacts). Never exposed as a model tool. |
| `sijill project [--rebuild [--projection <name>]...]` | Run the projector once, or force a full rebuild of every projection or only the named ones. |
| `sijill doctor` | Check FTS5/JSON support, schema version, integrity, projection status. |
| `sijill config check` | Print the effective configuration with each value's source, and what is wrong with it (§12). |
| `sijill skill` | Print `SKILL.md`. |
| `sijill version` | Print the release version. |

A `SKILL.md` describing the views and commands SHOULD ship with the binary for shell-based agents. The reference embeds it (`sijill skill` prints it) and puts it in every release archive; it is written as an agent skill (YAML front matter with `name` and `description`), and a test checks that it names every view in §5.

---

## 9. Projector

### 9.1 Projections

Each projection has a name, a version, and is either **deterministic** (computed by code from events) or **model-derived** (computed with an LLM).

| Projection | Type | v0.1 |
|---|---|---|
| `sessions` | deterministic | yes (maintained in the append transaction) |
| `l1_entities` | deterministic | yes |
| `l1_session_titles` | deterministic | yes |
| `l0_facts` (from `note` events and rules) | deterministic | yes |
| `l1_session_summaries` | model-derived | behind a flag |
| `l0_facts` (LLM-extracted) | model-derived | later |

Deterministic projections read only public, unredacted events (`internal = 0`, `redacted = 0`): Sijill's own memory-tool traffic never becomes an entity, fact or title.

#### 9.1.1 Entities

`l1_entities` holds one row per (type, value, event). The sources are the `content` of `message`, `note`, `tool_call` and `tool_result` events, plus a tool call's name and arguments. The reference rules:

| Type | Rule |
|---|---|
| `url` | `http://` or `https://` followed by characters other than whitespace, quotes, backticks and `<>`. Trailing `.,;:!?'"*` are removed, and a trailing `)` or `]` when the URL has no matching opener. |
| `path` | A token (split on whitespace, quotes, backticks and `()<>[]{},;=`) that is not part of a URL and either starts with `~/`, `./` or `../`, or starts with `/` and has at least two segments or a file extension, or contains a `/` and ends in a file extension (`.` plus 1–8 letters or digits). Surrounding `*` (markdown emphasis), a trailing `:line` or `:line:col` and trailing `.,:;` are removed. 2 to 512 characters. |
| `error` | A name ending in `Error` or `Exception` after at least one more character (`TypeError`, `java.lang.NullPointerException`; dotted prefixes kept), or one of the errno names `EACCES EADDRINUSE ECONNREFUSED ECONNRESET EEXIST EISDIR ENOENT ENOTDIR EPERM EPIPE ETIMEDOUT`. |
| `git_ref` | A commit SHA: 7 to 40 lowercase hex characters with at least one digit and one letter, not touching other letters, digits or `-` (so UUID parts and longer hex runs do not count). A branch: the name argument of `git checkout [-b\|-B]`, `git switch [-c\|-C]`, `git branch`, `git merge`, `git rebase` and `git push [-u\|--set-upstream] <remote>` in a tool call's command, or the name after `On branch ` in a tool result. Names match `[A-Za-z0-9._/-]+`, do not start with `-`, and are not `HEAD`. |
| `tool` | The `name` of a `tool_call` event. |
| `command` | For a `tool_call` whose arguments object has a string `command` or `cmd`: its first word, after skipping `NAME=value` assignments and the wrappers `sudo`, `env`, `time` and `nohup`, reduced to its base name (`/usr/bin/git` → `git`). It must match `[A-Za-z0-9._+-]{1,64}`; the shell keywords `for`, `while`, `until`, `if`, `case` and `select` yield none. |

An event yields at most 100 entities; duplicates within an event count once.

#### 9.1.2 L0 facts

| Key | Value | Source |
|---|---|---|
| `note:<event_id>` | The note's content, whitespace collapsed, at most 500 characters (cut at a word boundary, ending with `…`). | The note event. |
| `project.current` | `payload.project` of the `session_start` event with the latest `ts` among those that name a non-empty project (ties broken by log position). | That event. |

#### 9.1.3 Session titles

`l1_session_titles` holds one title per session, from the session's earliest `user` `message` (by `seq`) whose cleaned text is not empty. Cleaning removes XML-like tag blocks (`<name …>…</name>`) and lone tags, collapses whitespace, and cuts the text to 80 characters at a word boundary, ending with `…`. A title never changes once set, except after a redaction (§9.5).

### 9.2 Incremental processing

- Each projection keeps a **watermark**: the log position (reference: `events.id`) of the last event it processed, in `projection_state`. Log position is used rather than `event_id` because it is strictly increasing even across clock changes.
- The projector processes events after the watermark in batches and advances the watermark in the same transaction as its writes.
- Deterministic projections that are cheap per event (`sessions`) MAY be maintained inside the append transaction instead.
- Each batch runs in one write transaction that re-reads the watermark, so two projector processes on one store never apply an event twice. The reference batch size is 500 events.
- Inside `sijill serve` the projector runs every few seconds and soon after the proxy records a turn (reference: every 2 s). `sijill project` runs it once, until it has caught up.

### 9.3 Versions and generations

- Every projection row carries a `generation`. `projection_state` names the active generation.
- A **full rebuild** happens only when the projection's version changes (new code, prompt or model) or on `sijill project --rebuild`. It builds a new generation alongside the active one and switches over atomically when complete. Reads never see a half-built generation.
- Old generations are deleted after the switch.
- The reference build: set `building_generation` to one more than any generation in use, `building_version` to the code's version, `building_watermark` to 0 and `status` to `building`; process the whole log into the building generation in batches, advancing `building_watermark`; then, in one transaction, process any events that arrived meanwhile, copy the building fields into `active_generation`, `version` and `watermark`, clear them and set `status` to `active`. Rows and `provenance` of other generations are deleted afterwards.
- An interrupted build resumes from `building_watermark` if `building_version` still matches the code; otherwise it starts over.
- While a build runs, the active generation keeps serving but is not updated; its staleness (§9.5) shows the lag.

### 9.4 Model-derived outputs

- Each output is keyed by `input_hash = sha256(projection name, projection version, model id, prompt version, ordered source event ids and their content hashes)` and cached in `llm_cache`, with one `llm_cache_sources` row per source event. A rebuild reuses every cached output whose key is unchanged, so a rebuild with an unchanged prompt and model makes no model calls.
- Model-derived projections call a configurable OpenAI-compatible endpoint (which may be the same local model). The model is called outside any write transaction, so recording never waits for it.
- A model-derived projection's version names its code, prompt and model (reference: `1/p1/<model>` for summaries), so changing the model or prompt rebuilds it (§9.3).
- A failed model call, or a reply that cannot be parsed, is not cached. The item is retried on a later run (reference: after 10 minutes), and the projection's watermark does not advance while an item is left over.

#### 9.4.1 Session summaries

- **When:** a session is summarized once it has been idle for a configurable period (default 15 min, measured from `last_event_at`) or has a `session_end` event, and has at least one public message. It is summarized again, under the same rules, when it has newer events than its summary (`as_of_event_id` < the session's last event) or the summary was invalidated by a redaction.
- **Input (reference):** the session's public, unredacted `message` and `tool_call` events in `seq` order, one line each: `[<actor>] <content>` for a message, `[tool call] <name> <arguments JSON>` for a tool call, whitespace collapsed and cut to 2,000 characters (arguments to 200), after a header line with the session's start time. When the lines exceed 24,000 characters, the first third and as much of the end as fits are kept, with a line saying how many events were left out. The source events are the events whose lines were kept; the content hash of each is the SHA-256 of its line, and the header is hashed with the projection version.
- **Output:** a JSON object with `title` (cleaned and cut as in §9.1.3), `summary` (at most 1,200 characters) and `topics` (at most 8 strings of at most 40 characters). The reference prompt asks for a title of at most 10 words, a 2–4 sentence summary with the specifics someone might ask about later, and up to 5 topics. A reply without a non-empty `summary` is a failure.
- **Provenance:** a summary's `provenance` rows and `llm_cache_sources` rows are its source events. A summary is not written if one of its source events was redacted after its input was read.
- **Watermark:** summaries are per session, not per event. The watermark is the last log position at a run that left no due session unsummarized, so `lag` (§8.1.8) is 0 once every due session has a current summary; sessions that are not idle yet do not count as lag.
- Summaries reach the model through `v_sessions` (`title`, `summary`) and as `summary` in the session objects of `memory_describe` and `memory_read` (§6).

### 9.5 Staleness and invalidation

- A derived row is **stale** when an event that would change it has arrived but has not yet been processed, or when a source event was redacted.
- On redaction, the projector looks up affected rows in `provenance`, marks them stale, and recomputes them. Rows derived from redacted content MUST NOT be served (other than as stale placeholders without the redacted content) once the redaction commits.
- Tools return `stale: true` for stale values rather than hiding them, so the model can decide to check L2.
- Views compute staleness when read, against the projection's watermark:
  - `v_facts.stale` is 1 for a fact invalidated by redaction, and for `project.current` while a `session_start` naming a project is past the `l0_facts` watermark. Note facts are never stale otherwise: a new note adds a fact without changing others.
  - `v_sessions.title_stale` is `summary_stale` when the title comes from the summary, the rule-based title's redaction flag otherwise, and NULL when the session has no title.
  - Entities have no staleness flag; a new event only adds entities, so they can lag but not be wrong.
- The projector recomputes invalidated rows on its next run: a note fact whose note was redacted is deleted, `project.current` and session titles are recomputed from the remaining events.

### 9.6 Who triggers rebuilds *(informative)*

No one, in normal operation: the projector runs in the background inside `sijill serve`. An operator may run `sijill project --rebuild` after changing the summarizer model. The model never triggers or waits for a rebuild; while L0/L1 are stale or missing, it can always search L2.

---

## 10. Telemetry

*Not implemented in the 0.1 reference.* It accepts `telemetry.otlp_endpoint` and warns at startup that the key is ignored. The health endpoint (§8.1.8) carries the recording and projection counters meanwhile.

- The binary SHOULD export OpenTelemetry traces and metrics over OTLP when configured.
- Tool executions are spans named `execute_tool {tool name}` with GenAI attributes (Appendix A). Proxy upstream calls are spans named `chat {model}`.
- Metrics: memory tool calls per turn, tool latency, result bytes, budget exhaustion count, dropped writes, projection lag (events behind watermark).
- Prompt and response **content** MUST NOT be exported in telemetry by default.

---

## 11. Privacy, deletion and secrets

### 11.1 Secret scrubbing

- Before any write, content and payloads pass through a scrubber that replaces matches with `[REDACTED:<type>]`.
- Every string in `payload` and `attrs` is scrubbed, and a string that is the value of a JSON object key is scrubbed as `key=value`, so `{"password": "hunter22"}` (a tool call's parsed arguments, say) is caught as `password=hunter22` would be in `content`.
- v0.1 ships patterns for common credential formats (cloud provider keys, GitHub and Slack tokens, private-key blocks, bearer tokens, `password=`-style assignments). Patterns are configurable.
- This is the one deliberate exception to G1: a secret is never worth keeping verbatim.

### 11.2 Redaction

- Redaction targets events by id, by session, or by time range (`ts < before`, `ts >= after`), via CLI or admin API only (§7.1, §8.3). Given selectors combine with AND. A dry run reports the target events and their sessions and changes nothing; the CLI always does one and asks before redacting.
- It appends a `redaction` event (actor `harness`) to the reserved session `sijill:admin`, so redaction never changes the shape of the sessions it targets. Events of kind `redaction` and events already redacted are never targets.
- In the same transaction, for each target event it sets `redacted=1` and clears `content`, `payload`, `attrs` and `blob_sha256` (the only UPDATE the storage layer allows), deletes its FTS entry so that its tokens leave the index's stored data (not only its search results; the reference uses FTS5's `secure-delete` option), deletes its blob (if no other event references the blob), recomputes values copied from it into the `sessions` projection (`project`, from the remaining `session_start` events), deletes cached model outputs that used it (`llm_cache_sources`), and invalidates derived rows via `provenance` (§9.5): rows that can be recomputed are marked stale with their derived values cleared until the projector recomputes them, and entity rows pointing at the event are deleted.
- The `redaction` event itself records only targets, the count and the reason, never the redacted content. The reason is free text and is scrubbed (§11.1) like any write.
- With `secure_delete=ON`, SQLite overwrites the freed content on disk. After the transaction the store checkpoints its write-ahead log (reference: `PRAGMA wal_checkpoint(TRUNCATE)`), so old pages do not linger in the WAL file. Operators SHOULD run `VACUUM` after large redactions (`sijill redact --vacuum`). Copies and backups of the store are not reached (§11.3); the CLI says so after each redaction.
- Event ids, sessions, `seq`, `ts`, `actor` and `kind` remain, so the log's shape is preserved and the model can see that something was removed.

### 11.3 Backups and crypto-shredding *(informative)*

On a single local SQLite file, overwriting is a stronger guarantee than encryption, because the FTS index holds plaintext tokens anyway. Crypto-shredding (a per-subject key whose destruction makes copies unreadable) matters once data is replicated or backed up, and is planned with the multi-tenant v2 storage backend.

---

## 12. Configuration (reference)

`sijill.yaml`, with every key overridable by an `SIJILL_`-prefixed environment variable. A list key, such as `scrub.extra_patterns`, takes a YAML list (`["a", "b"]`) or one item per line, never a comma-separated value, since a pattern may contain a comma.

The store path is resolved the same way by the proxy and every CLI command: `SIJILL_STORE_PATH`, else `store.path` from the file, else `$XDG_DATA_HOME/sijill/sijill.db`, else `~/.local/share/sijill/sijill.db`. A command's `--db` flag overrides all of them.

```yaml
store:
  path: ~/.local/share/sijill/sijill.db
proxy:
  listen: 127.0.0.1:8787
  upstream: http://127.0.0.1:8080/v1
  inject_tools: true
  inject_l0: true
  l0_max_tokens: 800
  budget: {max_calls: 8, max_result_tokens: 12000, max_seconds: 10}
  queue_size: 1024        # recording queue (§8.1.3)
  allowed_hosts: []       # Host names accepted besides IP addresses and localhost (§8.1.8)
admin:
  listen: 127.0.0.1:8788
  allowed_hosts: []
  token: ""               # when set, required as a bearer token (§8.1.8); prefer SIJILL_ADMIN_TOKEN
projector:
  enabled: true
  summaries:
    enabled: false
    endpoint: http://127.0.0.1:8080/v1
    model: ""
    idle_minutes: 15
scrub:
  extra_patterns: []
telemetry:
  otlp_endpoint: ""
```

A key the file does not know is an error, so a typo fails instead of falling back to a default. A `SIJILL_*` variable that names no key is ignored; the reference warns about each one at startup. `sijill config check` prints every key's effective value and its source (default, file or environment; `admin.token` only as set or not), and exits non-zero on an invalid value, an unknown key or an unknown `SIJILL_*` variable. A test keeps this example in step with the keys the code reads.

`projector.summaries.idle_minutes` must be at least 1 when summaries run (`projector.enabled` and `projector.summaries.enabled`). It is not checked otherwise, since nothing reads it.

---

## 13. Conformance

A backend conforms to Sijill 0.1 if it passes the conformance suite, which covers:

| Area | Checks |
|---|---|
| Event schema | Valid events accepted; invalid rejected; store-assigned fields ignored; unknown payload fields kept. |
| Immutability | UPDATE (other than redaction) and DELETE on events fail. |
| Ordering | `seq` contiguous per session under concurrent appends. |
| Idempotency | Duplicate `source.ref` returns the original ids with `duplicate: true`. |
| Truncation | Content over 32 KiB is truncated as specified and the blob is retrievable. |
| Search | Phrase, OR, NOT and prefix queries; operator and parenthesis repair, with its hint; filters; paging; snippets; empty-result hint; internal events excluded by default. |
| Read | By ids, window and range; limits; redacted events shown as gaps. |
| Query safety | Writes, ATTACH, PRAGMA and multiple statements rejected with `forbidden`; reads of base tables rejected with `forbidden`, including through a subquery or a CTE named like a view; recursive CTEs over the views allowed; timeout enforced; row and cell caps applied. |
| Views | Every view and column in §5 exists with the documented meaning; `v_tool_calls` links calls to results as §5 defines. |
| Errors | Each error code produced in its documented situation. |
| Redaction | Content gone from events, blobs and FTS, including the index's stored tokens; `sessions.project` recomputed; dependent derived rows invalidated. |
| Staleness | Derived values report `stale` correctly before and after projection: `project.current` is stale between a new `session_start` with a project and the next projector run, and current after it; a redacted note's fact and a redacted first message's title are stale placeholders without content until the projector runs, then the fact is gone and the title comes from the next message. |

The proxy has its own suite: session prefix matching, no double-recording, divergence handling, tool injection rules, internal loop, budgets, streaming reassembly, L0 injection placement, fail-open, no `Authorization` header in the log, and browser requests refused on both listeners (§8.1.8).

---

## 14. Evaluation

The eval harness (Python, `eval/`) is part of the project, so every claim about a layer has a number behind it.

### 14.1 Datasets (v0.1)

1. **Dogfood set.** The author's own coding-agent transcripts, imported with `source.ref`, plus about 50 hand-written questions, each with a reference answer and the events that support it. Supporting events are named by `source.ref`, because `event_id` is store-assigned and changes in every fresh store. The questions quote private transcripts, so they are kept out of the public repository; only the format and a synthetic example are published.
2. **LongMemEval** (S first, then M).
3. **BEAM** (100K first, then larger sizes).

Each benchmark history is loaded through the ingest API with original timestamps, into a fresh store per run. For LongMemEval, a run is one question under one configuration, since every question has its own history. A first run may use a fixed, seeded subset stratified by question type; the subset's size and seed are part of the recorded configuration.

### 14.2 Ablations

| Id | Configuration |
|---|---|
| A0 | No memory (history truncated to the model's context) |
| A1 | L2 only: four tools, no L0 injection, no L1 |
| A2 | A1 + L1 (session titles, entities; summaries off) |
| A3 | A2 + L0 injection |
| A4 | A3 + model-derived session summaries |
| A5 | A3 + embedding search extension (later) |

Each runs on at least three open models of different sizes (small, medium, large), chosen at eval time.

### 14.3 Metrics

Accuracy (using each benchmark's official scoring where one exists), memory tool calls per question, memory result tokens, total tokens, and wall-clock latency (p50, p95). Results are written as JSON lines with the full configuration, model, spec version and git SHA.

- Memory tool calls and result tokens come from the proxy's response headers (§8.1.6 rule 6); total tokens from the response's summed `usage`.
- When a benchmark's official judge cannot be used (for example LongMemEval's GPT-4o judge), the harness may use another model with the benchmark's judge prompts. A smaller judge may need extra rules the official judge does not, such as stating that a refusal does not contain the answer; such rules only make the judge stricter and are documented with the harness. Such results record the judge model and the judge prompt version, and are labelled unofficial.
- A0 sends the history directly to the model, newest sessions first until the context budget is used, formatted with session dates. A1 to A3 send only the question and the current date through the proxy.

---

## 15. Versioning

- The spec uses semantic versioning. Events carry `schema_version`; `memory_describe` reports `sijill_version`.
- Minor versions may add optional fields, view columns, tools under `memory_x_`, and error codes. Major versions may change or remove anything.
- Stores MUST read events written by any earlier minor version of the same major version.

---

## 16. Open questions

1. **Proxy session matching edge cases.** Clients that put timestamps or other volatile text in the system prompt will break prefix matching. Option: normalize with configurable regexes, or require `X-Sijill-Session` for such clients.
2. **Streaming pre-tool text.** Should the proxy offer a mode that buffers all text until it knows no memory call follows, trading latency for a cleaner response?
3. **L0 contents.** Which rule-based facts earn a place in the prompt? Start with explicit `note` events and the current project, and measure.
4. **FTS tokenization for code.** `porter unicode61` splits identifiers such as `prc_usd` and `getUserById` poorly. A second trigram index may help code-heavy transcripts; decide from dogfood results.
5. **Tool count for small models.** Do small models do better with a single `memory` tool that takes an `action` argument? Test in the eval matrix.
6. **Benchmark licensing and access.** Confirm terms and download paths for LongMemEval and BEAM before automating them.

---

## Appendix A. OpenTelemetry GenAI mapping *(informative)*

The OTel GenAI semantic conventions are at **Development** stability and live in their own repository (`open-telemetry/semantic-conventions-genai`) since June 2026. Sijill pins a version of them for this mapping and owns its own schema; if OTel renames an attribute, the mapping changes and stored events do not. **Implementers: pin a specific commit or release and verify every name below against it before relying on it.**

| Sijill | OTel GenAI attribute (to verify against the pinned version) |
|---|---|
| `session_id` | `gen_ai.conversation.id` |
| `source.model` | `gen_ai.request.model` / `gen_ai.response.model` |
| `source.client` | (none; `sijill.client`) |
| `name` on tool events | `gen_ai.tool.name` |
| `payload.tool_call_id` | `gen_ai.tool.call.id` |
| `payload.finish_reason` | `gen_ai.response.finish_reasons` |
| token usage in `attrs` | `gen_ai.usage.input_tokens`, `gen_ai.usage.output_tokens` |
| provider in `attrs` | `gen_ai.provider.name` |
| operation in telemetry | `gen_ai.operation.name` (`chat`, `execute_tool`) |

The planned OTLP receiver ingests spans and log events that carry GenAI content attributes. Most instrumentations do not capture message content unless it is explicitly enabled; without it the receiver can record only metadata.

## Appendix B. Design rationale *(informative)*

- **Why a raw log.** Encoding and consolidation compress events by guessing future questions, and the guess loses information. Hatchery's results show search over a raw log matching or beating dedicated memory systems, with the gap growing as models get stronger.
- **Why derived layers anyway.** The same post found wiki-style consolidation helped weaker models (Sonnet 5.5, Haiku 5.5, GPT-6 Luna) while adding nothing for the strongest. Most locally run open models are in the weaker group, so L0/L1 are first-class here, but always rebuildable and always measured.
- **Why the proxy first.** It records traffic and exposes tools in one component and works with any OpenAI-compatible client and server.
- **Why standardize the log and not memory items.** Existing memory-standard efforts define the shape of compressed memory items. Sijill standardizes what sits underneath them: the raw events and the retrieval contract.
- **Where Sijill goes beyond the post.** Measured derived layers (the post's L0/L1/L2 design was not implemented or evaluated), a deletion story, per-turn budgets for latency, and an optional semantic search extension to test the cost of keyword-only search.
