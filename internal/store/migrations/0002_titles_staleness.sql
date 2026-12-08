-- 0002: rule-based session titles and read-time staleness (SPEC §9.1.3, §9.5).
-- The statements below must leave the store identical to spec/schemas/sqlite.sql;
-- TestMigrationsMatchReferenceSchema checks that.

CREATE TABLE l1_session_titles (  -- rule-based titles (SPEC §9.1.3)
  generation      INTEGER NOT NULL,
  session_id      TEXT NOT NULL,
  title           TEXT,            -- NULL while invalidated by a redaction
  source_event_id TEXT NOT NULL,
  stale           INTEGER NOT NULL DEFAULT 0 CHECK (stale IN (0,1)),
  updated_at      TEXT NOT NULL,
  PRIMARY KEY (generation, session_id)
);

INSERT INTO projection_state (projection, version, updated_at) VALUES
  ('l1_session_titles',    '1', strftime('%Y-%m-%dT%H:%M:%f000Z', 'now'));

DROP VIEW v_sessions;
-- BEGIN v_sessions
CREATE VIEW v_sessions AS
SELECT s.session_id,
       s.started_at,
       s.last_event_at,
       s.event_count,
       s.client,
       s.model,
       s.project,
       coalesce(ss.title, st.title) AS title,
       ss.summary,
       CASE WHEN ss.session_id IS NULL THEN NULL
            WHEN ss.stale = 1 OR ss.as_of_event_id < s.last_event_id THEN 1
            ELSE 0 END AS summary_stale,
       CASE WHEN ss.title IS NOT NULL THEN
                 CASE WHEN ss.stale = 1 OR ss.as_of_event_id < s.last_event_id THEN 1 ELSE 0 END
            WHEN st.session_id IS NOT NULL THEN st.stale
            ELSE NULL END AS title_stale
FROM sessions s
LEFT JOIN l1_session_summaries ss
       ON ss.session_id = s.session_id
      AND ss.generation = (SELECT active_generation FROM projection_state
                           WHERE projection = 'l1_session_summaries')
LEFT JOIN l1_session_titles st
       ON st.session_id = s.session_id
      AND st.generation = (SELECT active_generation FROM projection_state
                           WHERE projection = 'l1_session_titles');
-- END v_sessions

DROP VIEW v_facts;
-- BEGIN v_facts
-- project.current is stale while a session_start naming a project waits past the watermark (SPEC §9.5).
CREATE VIEW v_facts AS
SELECT f.key,
       f.value,
       f.as_of_event_id,
       CASE WHEN f.stale = 1 THEN 1
            WHEN f.key = 'project.current' AND EXISTS (
                   SELECT 1 FROM events e
                   WHERE e.kind = 'session_start' AND e.internal = 0 AND e.redacted = 0
                     AND e.id > (SELECT watermark FROM projection_state WHERE projection = 'l0_facts')
                     AND coalesce(json_extract(e.payload, '$.project'), '') <> '') THEN 1
            ELSE 0 END AS stale,
       f.source_event_ids
FROM l0_facts f
WHERE f.generation = (SELECT active_generation FROM projection_state WHERE projection = 'l0_facts');
-- END v_facts
