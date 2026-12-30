# Architecture

This page explains how the `sijill` binary is built: which package does what, how a request moves through it, what runs at the same time, and what happens when a part fails. It is for people changing the code.

[`spec/SPEC.md`](../spec/SPEC.md) holds the rules (what must be true) and is normative. This page describes the reference implementation. Where the two disagree, the spec wins and this page needs fixing.

## The parts at run time

`sijill serve` is one process with one SQLite file. Everything else is a client of it or a model server it calls.

```mermaid
flowchart LR
  client[Chat client] --> proxy
  other[Ingest clients, health checks] --> admin

  subgraph serve [sijill serve]
    proxy[Proxy listener<br/>:8787]
    admin[Admin listener<br/>:8788]
    tools[Four memory tools]
    recorder[Recorder<br/>bounded queue]
    projector[Projector<br/>every 2 s]
    summarizer[Summarizer<br/>every 10 s, off by default]
  end

  proxy --> model[Model server]
  proxy --> tools
  proxy --> recorder
  summarizer --> endpoint[Summaries endpoint]
  tools -->|read only| db[(sijill.db)]
  recorder --> db
  admin --> db
  projector --> db
  summarizer --> db
```

The data is in three layers (SPEC §2):

- **L2, the event log**, is the source of truth: the `events` and `blobs` tables. It is append-only except for redaction, and triggers in [`sqlite.sql`](../spec/schemas/sqlite.sql) enforce that.
- **L1, the scent index**, helps the model find sessions: titles, summaries and entities.
- **L0, the hot cache**, is a few facts added to the system prompt.

L0 and L1 can be deleted and rebuilt from L2 at any time.

The CLI commands (`search`, `import`, `redact`, `project` and so on) open the same file directly. They don't need `serve` to be running, and they can run beside it.

## Packages

| Package | What it does | Imports from this repo |
|---|---|---|
| `sijill` (root) | Embeds the schemas and `SKILL.md`; holds the version. At the root because `go:embed` can't reach files above its package. | none |
| `cmd/sijill` | Subcommands. `serve.go` builds and connects everything below. | most of them |
| `internal/config` | Loads `sijill.yaml` and `SIJILL_*` variables. | none |
| `internal/scrub` | Replaces secrets with `[REDACTED:<type>]`. | none |
| `internal/search` | Turns a model's search query into FTS5 and builds the search SQL. No I/O. | none |
| `internal/sqlguard` | Runs model-written SQL on its own restricted connections. | none |
| `internal/llm` | Small chat-completions client, used for summaries. | none |
| `internal/store` | The SQLite store: migrations, append, read, search, redact. | root, `scrub`, `search` |
| `internal/tools` | The four memory tools: validation, budgets, error codes. | root, `store`, `search`, `sqlguard` |
| `internal/proxy` | The OpenAI-compatible proxy and the admin API. | `store`, `tools` |
| `internal/projector` | Builds L0 and L1 from the log. | `llm` |
| `internal/importers/claudecode` | Maps Claude Code transcripts to events. | `store` |
| `internal/conformance` | The SPEC §13 test suite, run against a store. | root, `store`, `tools` |
| `internal/store/spike` | The driver comparison behind [ADR 0001](decisions/0001-sqlite-driver.md). Tests only. | none |

Packages declare the interfaces they need where they use them. `tools.Store`, `proxy.Store`, `proxy.Tools` and `projector.Writer` are small interfaces that `*store.Store` or `*tools.Tools` satisfies. The proxy, the CLI and the conformance suite all run tools through `tools.Call`, so they behave the same.

The eval harness in [`eval/`](../eval/README.md) is separate Python code that talks to the binary over HTTP only.

## How a chat request is handled

`POST /v1/chat/completions` is the only route with memory. Everything else under `/v1/` is passed through and not recorded. The code starts at `Server.chat` in [`server.go`](../internal/proxy/server.go) and continues in [`turn.go`](../internal/proxy/turn.go), or [`stream.go`](../internal/proxy/stream.go) for streamed requests.

1. **Guard** ([`guard.go`](../internal/proxy/guard.go)). Requests from web pages and unknown `Host` names are refused.
2. **Find the session** ([`chain.go`](../internal/proxy/chain.go)). Each message is hashed together with the hash before it, so one hash stands for a whole prefix. The session with the longest matching prefix is continued, unless the client named one in `X-Sijill-Session`. Under the same lock, the turn claims the request's messages as that session's chain, so an overlapping request won't record them too.
3. **Hold the new messages.** Messages after the matched prefix become events. They are kept in memory for now (see [turn isolation](#design-decisions)).
4. **Inject** ([`inject.go`](../internal/proxy/inject.go)). The four tools are added to the request, and the L0 block to the first system message.
5. **Tool loop.** The request goes upstream. If the model calls memory tools, the proxy runs them, adds the results and asks again. The loop ends when a response has no memory calls. Once the budget or the round limit is reached, the tools are withdrawn so the model has to answer.
6. **Answer the client.** It sees only the final response. When streaming, text is forwarded as it arrives, and tool calls are held back until the round ends.
7. **Commit.** However the turn ended, its held events are queued as one job: request, memory calls, response. The recorder writes the job and the session's chain in one transaction.

## The write path

Every event goes through `store.write` in [`append.go`](../internal/store/append.go), whether it comes from the proxy, the admin API or an importer:

1. Validate against the embedded `event.schema.json` and normalize the timestamp.
2. Scrub secrets from content, payload and attributes.
3. Truncate content over 32 KiB for indexing, and keep the full text as a blob.
4. In one transaction, link tool results to their calls, skip events whose `source.ref` is already stored, and insert the rest. Triggers update the full-text index and the `sessions` table.

Redaction ([`redact.go`](../internal/store/redact.go)) is the only operation that changes a stored event. It is reachable from the CLI and the admin API, never from a tool.

## Reading

There are two separate ways to read, because only one of them runs SQL a model wrote:

- `memory_describe`, `memory_search` and `memory_read` use fixed queries on the store's read-only connections.
- `memory_query` goes through `sqlguard`. Its connections are read-only and have an authorizer that allows only the `v_*` views. Statements are checked before they run, time out after 2 seconds, and return a capped number of rows.

## The projector

[`projector.go`](../internal/projector/projector.go) keeps three deterministic projections: `l1_entities`, `l1_session_titles` and `l0_facts`. For each one it reads events after a saved position (the watermark), in batches of 500. It writes the derived rows and the new watermark in one transaction, so a crash never applies an event twice.

When a projection's rules change, its version is bumped. The projector then builds a new **generation** of rows beside the current one and switches over in a single transaction, so readers never see a half-built state.

Session summaries ([`summaries.go`](../internal/projector/summaries.go)) work per session instead of per event, and call a model. They run in their own loop, outside any write transaction, so a slow model doesn't delay recording or the other projections. Results are cached by a hash of their input.

`sessions` is also derived, but a trigger maintains it as events are inserted.

## Concurrency

- **One writer.** The store has a single write connection, and each transaction takes SQLite's write lock at the start. Appends, redactions and projector batches therefore run one at a time. This is also what makes `seq` numbering safe.
- **Readers don't wait for the writer.** The store runs in WAL mode, so reads see the last committed state while a write is in progress.
- **Recording never blocks a client.** Turns go into a bounded queue (`proxy.queue_size`) that one goroutine drains. If the queue is full, the turn is dropped and counted, and its messages are recorded with the conversation's next request.
- **Turns of one session are written in the order they claimed its chain.** A turn that finishes early waits in memory for the earlier one. Its client has already been answered.
- **Several processes can share a store.** SQLite's lock serializes their writes, and the projector re-reads its watermark in each transaction.

On shutdown, `serve` stops the listeners, drains the recording queue, stops the projector and closes the store, in that order. In-flight requests and the queue share a 30-second limit.

## When something fails

The rule is that a memory problem must not stop the user's request (SPEC invariant I4).

| Failure | What happens |
|---|---|
| The store can't be opened at startup | `serve` runs as a plain proxy. Health shows `store: false`. |
| L0 facts can't be read | The client's original request is forwarded without memory. |
| A memory tool returns `unavailable` or `internal` | The original request is sent again without memory. A stream continues in the same response. |
| Any other tool error (bad SQL, not found, timeout) | The model gets it as a tool result and can try again. |
| The model server is unreachable | The client gets a 502, or an error event if the stream has already started. |
| The model server returns an error on the first round | The client gets it unchanged. |
| The model server hangs | The request waits until the client gives up. There is no upstream timeout yet. |
| A turn's write fails, or the recording queue is full | `failed_writes` or `dropped_writes` goes up and the turn's chain claim is undone, so the conversation's next request records those messages again. That includes the turn's response if the client sends it back, as chat clients do. Its internal memory calls are lost. If the lost turn had diverged, the next request also writes the missing `compaction_marker`. |
| The projector fails | It logs the error and tries again on its next run. L0 and L1 go stale; search and read still work. |
| A summary fails | That session is retried after 10 minutes. The projection's `lag` stays above 0 until it succeeds. |

## Design decisions

- **Session matching by hash chain.** Chat clients resend the whole conversation and don't send a session id. Matching prefixes follows them with no client changes. The cost is that a client that rewrites its history diverges, and its history is recorded again (SPEC §8.1.2, §8.1.3).
- **Turn isolation.** A turn's events stay out of the log until the turn ends. Without this, search found the question being asked and the model quoted it back as a memory (SPEC §8.1.3).
- **One transaction per turn.** Events and the chain are stored together or not at all, so the chain never claims messages that weren't written.
- **Generations instead of in-place rebuilds.** Rules can change without downtime, and an interrupted rebuild can resume (SPEC §9.3).
- **An authorizer instead of a SQL parser.** SQLite itself reports what a statement reads, so the rule doesn't depend on parsing SQL correctly. One gap, CTEs named like a view, needs a separate check (SPEC §5.1).
- **A pure Go SQLite driver.** See [ADR 0001](decisions/0001-sqlite-driver.md).

## Where to make a change

| Change | Start here |
|---|---|
| A tool's input or output | `spec/schemas/tools.schema.json`, then `internal/tools` |
| The database schema | `spec/schemas/sqlite.sql` **and** a new file in `internal/store/migrations/`, listed in `migrations()` in `store.go`. A test checks that they match. |
| What becomes an entity, title or fact | `internal/projector`, and bump that projection's version |
| A secret pattern | `DefaultPatterns` in `internal/scrub/scrub.go` |
| A config key | `internal/config/config.go`, SPEC §12 and [`local-llm.md`](local-llm.md) |
| A new transcript format | A new package under `internal/importers/` |
| A new wire protocol | An adapter that calls `tools.Call`, as `internal/proxy` does |

Behavior changes also need `SPEC.md` and a line in [`spec/CHANGELOG.md`](../spec/CHANGELOG.md).
