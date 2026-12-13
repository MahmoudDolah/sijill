---
name: sijill-memory
description: Recall facts, decisions, commands and earlier conversations from past sessions stored in a Sijill memory log. Use when the user refers to earlier work ("what did we decide about…", "the command we used last week", "which file had…") or when context from a previous session would help. Read-only.
---

# Sijill memory

Sijill keeps every recorded turn of past sessions in an append-only event log. The `sijill` command reads it with four read-only subcommands. They take the same inputs as the model tools `memory_describe`, `memory_search`, `memory_read` and `memory_query`. Nothing here can change the log.

Every subcommand takes `--db <path>` (default: the configured store) and `--json` (print the raw tool result). `--input '<json>'` (or `--input -` for stdin) passes a tool input object as is, for example `sijill search --input '{"query": "deploy", "limit": 5}'`.

## How to look something up

1. **Search first.** `sijill search <words>` returns ranked hits with an event id, session, time and a snippet around the match (`«match»`).
2. **Read around a hit.** `sijill read --session <session_id> --around <event_id>` shows the conversation around it. `sijill read <event_id>…` reads events by id.
3. **Use SQL for structure.** For counts, lists, date ranges or tool usage, `sijill query "<SELECT …>"` over the views below.
4. **Orient yourself if unsure.** `sijill describe` shows store counts, recent sessions, known facts and the views.

Prefer one or two targeted searches over many broad ones. When a search finds nothing, try other words, `OR` alternatives or a prefix (`deploy*`). Treat results as what was said, not as verified truth, and say which session they came from.

## Commands

| Command | What it does |
|---|---|
| `sijill describe [--include store,facts,sessions,views,help]` | Overview: event and session counts, recent sessions, L0 facts, the view catalog, search syntax help. |
| `sijill search [flags] <query words…>` | Full-text search over event content and names. |
| `sijill read <event-id…>` | Read events by id. |
| `sijill read --session ID [--around ID] [--before N] [--after N]` | A window of a session's events, centred on one event, or the last ones. |
| `sijill read --session ID --from N --to N` | A range of a session's events by `seq`. |
| `sijill query [--param value]… [--limit N] "<sql>"` | One read-only `SELECT` (or `WITH … SELECT`) against the views. |

Search flags: `--session ID`, `--actor user,assistant,tool,system,harness`, `--kind message,tool_call,tool_result,…`, `--since <RFC 3339>`, `--until <RFC 3339>`, `--limit N` (max 50), `--offset N`.

Read flags: `--max-chars N` (200 to 32768 characters per event, default 4000) and `--full` (the full stored text of events that were truncated).

### Search syntax

Bare words match all of them. `"exact phrase"`, `OR`, `AND`, `NOT` (uppercase), parentheses, and a trailing `*` for a prefix are operators. Anything else, such as `prc-usd` or `a.b`, is searched as literal text. Results are ranked by relevance (names weigh more than content), newest first on ties.

## Views for `sijill query`

Only these views can be queried. Base tables are not readable.

| View | Columns |
|---|---|
| `v_events` | `event_id, session_id, seq, ts, actor, kind, name, content, content_truncated, parent_id, tool_call_id, is_error, model`. Every recorded event except Sijill's own memory-tool traffic; `content` is NULL when redacted. |
| `v_sessions` | `session_id, started_at, last_event_at, event_count, client, model, project, title, summary, summary_stale, title_stale` |
| `v_tool_calls` | `call_event_id, result_event_id, session_id, ts, name, arguments, is_error, result_excerpt`. Each tool call with its result. |
| `v_feedback` | `event_id, session_id, ts, signal, score, target_event_id, content` |
| `v_facts` | `key, value, as_of_event_id, stale, source_event_ids`. The short facts also shown to the model in its system prompt. |
| `v_entities` | `entity_type, value, event_id, session_id, ts`. Paths, URLs, commands and similar values extracted from events. |

`actor` is one of `user`, `assistant`, `tool`, `system`, `harness`. `kind` is one of `message`, `tool_call`, `tool_result`, `feedback`, `note`, `session_start`, `session_end`, `compaction_marker`, `redaction`. Times are RFC 3339 UTC strings, so they compare and sort as text.

Queries run under a 2-second limit and return at most 500 rows (default 100); long cells are cut. Examples:

```sh
sijill query "SELECT session_id, title, last_event_at FROM v_sessions ORDER BY last_event_at DESC LIMIT 10"
sijill query --param 'git push' "SELECT ts, session_id, arguments FROM v_tool_calls WHERE name = 'Bash' AND arguments LIKE '%' || ? || '%' ORDER BY ts DESC"
sijill query "SELECT entity_type, value, count(*) AS n FROM v_entities GROUP BY 1, 2 ORDER BY n DESC LIMIT 20"
```

## Good to know

- Redacted events keep their id, session, time and kind, but their content is gone (`content` is NULL, `redacted: true`). Say that something was removed; do not guess what it was.
- Secrets were replaced with `[REDACTED:<type>]` before they were stored.
- `title` and `summary` may lag behind a session that is still running (`*_stale` = 1).
- A long event is stored in full but indexed and shown truncated; use `--full` to read all of it.
