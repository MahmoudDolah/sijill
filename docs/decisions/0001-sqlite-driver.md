# ADR 0001: SQLite driver

- **Status:** Accepted
- **Date:** 2026-12-06
- **Milestone:** M0

## Context

The store needs a Go SQLite driver that supports FTS5, the JSON functions, an authorizer callback (SPEC §5.1), statement interrupt for query timeouts (Q4), and a read-only second connection beside a WAL writer (Q1). CLAUDE.md names two candidates:

| | `github.com/mattn/go-sqlite3` | `modernc.org/sqlite` |
|---|---|---|
| Version tested | v1.14.53 (2026-11-05) | v1.64.0 (2026-12-01) |
| Bundled SQLite | 3.54.1 | 3.54.1 |
| Implementation | cgo wrapper around the C amalgamation | C amalgamation transpiled to Go (no cgo) |
| Maintenance | Active | Active |

## Spike

`internal/store/spike/` runs the same checks against both drivers, on a temp-file database loaded with the embedded `spec/schemas/sqlite.sql` (`make spike` runs both; `make test` runs modernc only, because mattn needs cgo and a build tag).

| Check | mattn | modernc |
|---|---|---|
| Pragmas via DSN (WAL, foreign_keys, secure_delete, busy_timeout 5 s) | pass | pass |
| FTS5 present; MATCH, phrase, prefix, NOT, `name` column, bm25, snippet « » | pass, **only with `-tags sqlite_fts5`** (without it: `no such module: fts5`) | pass, built in |
| JSON functions (`json_extract`, `json_valid`) | pass | pass |
| `events_immutable` / `events_no_delete` reject edits, partial redactions and deletes | pass | pass |
| The redaction UPDATE is allowed; FTS row removed; FTS integrity-check passes; re-redaction rejected | pass | pass |
| Authorizer callback installable per connection | pass (`SQLiteConn.RegisterAuthorizer` via `sql.Conn.Raw`) | pass (`sqlite.AuthorizerRegisterer` via `sql.Conn.Raw`, or `RegisterConnectionHook` for a whole pool) |
| Authorizer can apply the §5.1 rule (needs the inner-most view argument) | **fail**: the callback gets 3 of SQLite's 4 strings and drops the view name, so every read through a view looks like a base-table read | pass |
| Long query interrupted by `context.WithTimeout` (200 ms) | pass: ~200 ms, `context.DeadlineExceeded`, pool still usable | pass: ~203 ms, `context.DeadlineExceeded`, pool still usable |
| Read-only connection (`mode=ro` + `_query_only`) rejects writes beside a WAL writer | pass | pass |
| `query_only` alone rejects writes | pass | pass |
| Reader keeps its snapshot while the writer commits (WAL) | pass | pass |

The mattn authorizer failure matters most. Without the view argument, the only ways to restrict `memory_query` to the views would be a fork of mattn or a SQL parser that rewrites queries. The spike keeps a test asserting that mattn denies view reads under the §5.1 policy, so it fails if mattn ever starts passing the argument.

### Finding that applies to both drivers: CTE names spoof the view argument

SQLite reports a CTE's name in the same authorizer argument as a view's name. Under the original §5.1 rule (`v_` prefix), `WITH v_x AS (SELECT * FROM events) SELECT * FROM v_x` read the base table. Matching exact view names closes that case, but `WITH v_events AS (SELECT … FROM events) SELECT … FROM v_events` still gets through. `TestAuthorizerSpoofedByCTE` records this. The authorizer alone cannot tell the two apart, so §5.1 now also requires rejecting statements that define a CTE named `v_*` (see `spec/CHANGELOG.md`). That check belongs in `internal/sqlguard` (M2).

The spike also found that a recursive CTE needs `SQLITE_RECURSIVE`, and its self-reference arrives as `SQLITE_READ` with an empty schema name. Q2 allows `WITH … SELECT`, so the amended rule allows both. Stored tables always report a schema, so this exposes no base data.

### Cost

On linux/amd64, Go 1.26.0. These are rough single-machine numbers, three runs each, from a throwaway program outside the repo.

| | mattn | modernc |
|---|---|---|
| Insert 20,000 events in one transaction (FTS and `sessions` triggers firing) | 1.32–1.63 s | 1.62–1.67 s |
| 500 FTS searches (bm25 + snippet, LIMIT 10) | ~230 ms (0.46 ms each) | ~480 ms (0.96 ms each) |
| Stripped binary, driver only | 4.0 MB | 6.5 MB |

Search is about 2× slower on modernc and inserts are 0–25% slower. Both are far below the per-turn budget (§6.8: 10 s of tool time) and the 2 s query timeout.

### Building and cross-compiling

| Target | mattn (`CGO_ENABLED=1`) | modernc (`CGO_ENABLED=0`) |
|---|---|---|
| linux/amd64 (native) | ok (needs gcc) | ok |
| linux/arm64 | fail without a cross C toolchain | ok |
| darwin/arm64 | fail (`clang` not found) | ok |
| windows/amd64 | fail (needs mingw) | ok |
| `CGO_ENABLED=0` | builds, then panics at runtime ("go-sqlite3 requires cgo") | n/a |

With mattn, every release target needs a C cross toolchain (zig cc, osxcross, mingw) or native CI runners, every build needs `-tags sqlite_fts5`, and `go install` users need a C compiler. modernc builds a static binary for any `GOOS/GOARCH` with the plain Go toolchain, which fits G6 (a single binary is enough to run it).

## Decision

Use **`modernc.org/sqlite`**.

1. It passes every check, including the §5.1 authorizer rule. mattn cannot apply that rule without a fork.
2. Pure Go: `CGO_ENABLED=0` static binaries, trivial cross-compilation, and `go install` works without a C toolchain.
3. FTS5 and JSON are built in, so no build tags are needed.
4. The performance cost (about 2× on FTS queries, under 1 ms per search) is acceptable for v0.1. If eval numbers (M7) show the store is the bottleneck, revisit this decision. The store sits behind an interface, so swapping drivers stays local to `internal/store`.

## Consequences

- `internal/store` and `internal/sqlguard` import `modernc.org/sqlite` (driver name `"sqlite"`), set pragmas through `_pragma=` DSN parameters, and install the authorizer with `sqlite.RegisterConnectionHook` or `Driver.RegisterConnectionHook` so every pooled read-only connection gets it.
- `sqlguard` must also reject CTEs named `v_*` (amended §5.1) before preparing a statement.
- CI builds with `CGO_ENABLED=0` to keep the binary cgo-free.
- The spike package, and with it the `mattn/go-sqlite3` test dependency, is deleted once `internal/store` and `internal/sqlguard` cover the same checks (by the end of M2).

**Update, 2026-12-30:** the spike package and the `mattn/go-sqlite3` dependency are still in the repository. Only the spike's tests use them, so mattn is not in the binary. Removing them is listed in `PLAN.md`.
