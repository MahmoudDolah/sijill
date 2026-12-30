# Changelog

Changes to the `sijill` binary. Changes to the specification are in [`spec/CHANGELOG.md`](spec/CHANGELOG.md).

## Unreleased

### Fixed

- A turn dropped because the recording queue was full is recorded with the conversation's next request, as a failed write already was. Before, its messages were never recorded while `serve` kept running. The same holds when another request of the conversation was in flight at the time.
- If a dropped or failed turn was one where the client had rewritten its history, the next request writes the missing `compaction_marker` and flags the replayed messages.

## 0.1.0 — 2026-12-12

First release, built for Linux, macOS and Windows (amd64 and arm64) with no cgo. Archives and `SHA256SUMS` are attached to the GitHub release; the container image is `ghcr.io/mahmouddolah/sijill:0.1.0`.

### Added

- `sijill redact` and `POST /sijill/v1/redact`: clear the content of events by id, session or time range, with a dry run, a confirmation prompt and `--vacuum`.
- `sijill config check`: the effective configuration with the source of each value, and errors for invalid values, unknown file keys and unknown `SIJILL_*` variables (which `serve` also warns about).
- `sijill skill` prints `SKILL.md`, a guide to the memory commands and views for shell-based agents. It is also in every release archive.
- `sijill version`.
- Health reports `divergences`: requests whose history no longer matched their session.
- Release archives with `SHA256SUMS`, reproducible from the tagged commit (`make dist`), and a container image.

### Changed

- The proxy records each turn in one transaction, together with its session chain. A failed write is recorded again with the conversation's next request instead of being lost; `dropped_writes` and `failed_writes` count turns.
- Overlapping requests of one conversation (a retry, parallel sub-agents) no longer record the same messages twice or make the next turn replay history.
- Tool-call arguments are compared in canonical JSON form, so clients that re-serialize them no longer replay their history on every turn. Sessions recorded by an older build replay once, at their first message with tool calls.
- The store runs with `synchronous=NORMAL` (safe in WAL mode); recording is about 2.7× faster.
- `sijill import claude-code` writes 500 records per transaction instead of one; an invalid record is still skipped alone. A 5,000-record import took 1.7 s instead of 2.5 s.
- Both listeners refuse browser requests and unknown `Host` names; the admin API needs `Content-Type: application/json` and, when `admin.token` is set, a bearer token.
- Redaction removes words from the search index's stored data and recomputes a session's project.
- `v_tool_calls` uses index lookups and no longer times out on large stores.
