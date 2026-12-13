-- 0003: FTS5 secure-delete for redaction (SPEC §11.2) and an indexed v_tool_calls (SPEC §5).
-- The statements below must leave the store identical to spec/schemas/sqlite.sql;
-- TestMigrationsMatchReferenceSchema checks that.

INSERT INTO events_fts (events_fts, rank) VALUES ('secure-delete', 1);

DROP VIEW v_tool_calls;
CREATE VIEW v_tool_calls AS
SELECT c.event_id                                                AS call_event_id,
       coalesce(rp.event_id, ri.event_id)                        AS result_event_id,
       c.session_id,
       c.ts,
       c.name,
       json_extract(c.payload, '$.arguments')                    AS arguments,
       json_extract(coalesce(rp.payload, ri.payload), '$.is_error') AS is_error,
       substr(coalesce(rp.content, ri.content), 1, 500)          AS result_excerpt
FROM events c
-- A call's result is the tool_result linked by parent_id (which survives redaction),
-- else an unlinked one with the same tool_call_id. Each join is one index search
-- (events_parent, events_tool_call; the kind IN (...) term lets the planner use that
-- partial index). Joins, not correlated subqueries: SQLite authorizes reads in a
-- view's correlated subqueries without the view's name in some queries (count(*)),
-- and memory_query's authorizer (SPEC §5.1) then denies them.
LEFT JOIN events rp
       ON rp.parent_id = c.event_id AND rp.kind = 'tool_result'
LEFT JOIN events ri
       ON rp.id IS NULL
      AND ri.session_id = c.session_id
      AND json_extract(ri.payload, '$.tool_call_id') = json_extract(c.payload, '$.tool_call_id')
      AND ri.kind IN ('tool_call','tool_result') AND ri.kind = 'tool_result'
      AND ri.parent_id IS NULL
WHERE c.kind = 'tool_call' AND c.internal = 0;
