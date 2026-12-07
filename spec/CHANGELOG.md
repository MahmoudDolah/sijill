# Spec changelog

## 0.1.0-draft — 2026-12-06

- §3.4: reworded the truncation rule. Content over 32,768 bytes becomes head (≤ 24,576 bytes) + 19-byte marker + tail (≤ 8,192 bytes), up to 32,787 bytes; the old text implied a hard 32,768-byte cap. The blob key is the SHA-256 of the scrubbed content.
- §7.2: store-assigned fields are removed before validation; events of kind `redaction` are rejected at ingest, since only the redaction operation writes them.
- §11.2: redaction events go to the reserved session `sijill:admin`; redaction events and already-redacted events are never targets; derived rows are invalidated in the redaction transaction (stale, values cleared; entity rows deleted) until the projector recomputes them.
- §5.1: restricting `memory_query` to the documented views is now a requirement (new Q6), not a SHOULD. The mechanism is the implementation's choice; the SQLite authorizer rule is the reference mechanism. This matches §6.6, which already defined `forbidden` for reading outside the views. §13 query-safety conformance now covers base-table reads, the CTE bypass and recursive CTEs.
- §5.1: the authorizer rule matches the exact view names instead of the `v_` prefix, allows `SQLITE_RECURSIVE` and schema-less reads (a recursive CTE reading itself), and is paired with a new MUST: reject statements that define a CTE named `v_*`. The M0 driver spike showed that SQLite reports CTE names in the authorizer's view argument, so the old rule let `WITH v_x AS (SELECT * FROM events) …` read base tables, and that the old rule rejected recursive CTEs that Q2 allows. Verified against SQLite 3.54.1.
- `sqlite.sql`: the `projection_state` seed rows now write `updated_at` with six fractional digits (`%f000`), as §3.3 requires. SQLite's `%f` gives only three.
- Named Sijill (was the working name OAM). Binary `sijill`, header `X-Sijill-Session`, admin path `/sijill/v1/`, env prefix `SIJILL_`, attribute prefix `sijill.*`, schema ids `urn:sijill:schema:0.1:*`.
- Initial draft: event schema, reference SQLite schema, query views, four-tool contract, ingest API, OpenAI-compatible proxy behavior, projector, redaction, conformance and evaluation plan.
