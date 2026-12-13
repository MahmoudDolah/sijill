-- Sijill reference SQLite schema, spec v0.1.0-draft
-- Requires SQLite >= 3.43 with FTS5 and JSON1 (check at startup, SPEC §4.1 S5);
-- 3.43 is the first with FTS5's secure-delete option.
--
-- Connection settings the store applies on open (not part of this file):
--   PRAGMA journal_mode = WAL;
--   PRAGMA foreign_keys = ON;
--   PRAGMA secure_delete = ON;
--   PRAGMA busy_timeout = 5000;
--
-- Timestamps: the store normalizes every ts / *_at value to UTC with exactly six
-- fractional digits and a trailing Z (e.g. 2026-12-06T23:54:33.116198Z), so that
-- string comparison equals time comparison.

------------------------------------------------------------------------------
-- Store metadata
------------------------------------------------------------------------------
CREATE TABLE meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
INSERT INTO meta (key, value) VALUES ('schema_version', '0.1');

------------------------------------------------------------------------------
-- L2: the event log (append-only; SPEC §3, §4)
------------------------------------------------------------------------------
CREATE TABLE blobs (
  sha256 TEXT PRIMARY KEY,
  bytes  INTEGER NOT NULL,
  data   BLOB NOT NULL
);

CREATE TABLE events (
  id                INTEGER PRIMARY KEY,          -- log position; projector watermarks use this
  event_id          TEXT NOT NULL UNIQUE,         -- ULID
  session_id        TEXT NOT NULL,
  seq               INTEGER NOT NULL CHECK (seq >= 1),
  ts                TEXT NOT NULL,                -- when it happened
  ingested_at       TEXT NOT NULL,
  actor             TEXT NOT NULL CHECK (actor IN ('user','assistant','tool','system','harness')),
  kind              TEXT NOT NULL CHECK (kind IN ('message','tool_call','tool_result','feedback','note',
                                                  'session_start','session_end','compaction_marker','redaction')),
  name              TEXT,
  content           TEXT,
  content_truncated INTEGER NOT NULL DEFAULT 0 CHECK (content_truncated IN (0,1)),
  blob_sha256       TEXT REFERENCES blobs(sha256),
  payload           TEXT CHECK (payload IS NULL OR json_valid(payload)),
  parent_id         TEXT,
  source_adapter    TEXT NOT NULL,
  source_client     TEXT,
  source_model      TEXT,
  source_ref        TEXT UNIQUE,                  -- idempotency key (SPEC §7.3)
  attrs             TEXT CHECK (attrs IS NULL OR json_valid(attrs)),
  internal          INTEGER NOT NULL DEFAULT 0 CHECK (internal IN (0,1)),
  redacted          INTEGER NOT NULL DEFAULT 0 CHECK (redacted IN (0,1)),
  schema_version    TEXT NOT NULL DEFAULT '0.1',
  UNIQUE (session_id, seq)
);

CREATE INDEX events_ts        ON events (ts);
CREATE INDEX events_kind      ON events (kind, ts);
CREATE INDEX events_parent    ON events (parent_id) WHERE parent_id IS NOT NULL;
CREATE INDEX events_tool_call ON events (session_id, json_extract(payload, '$.tool_call_id'))
  WHERE kind IN ('tool_call','tool_result');

-- I1: append-only. The only UPDATE allowed is the redaction transition (SPEC §11.2):
-- redacted 0 -> 1, content/payload/attrs/blob_sha256 cleared, everything else unchanged.
CREATE TRIGGER events_immutable BEFORE UPDATE ON events
WHEN NOT (
      OLD.redacted = 0 AND NEW.redacted = 1
  AND NEW.content IS NULL AND NEW.payload IS NULL AND NEW.attrs IS NULL AND NEW.blob_sha256 IS NULL
  AND NEW.id IS OLD.id                       AND NEW.event_id IS OLD.event_id
  AND NEW.session_id IS OLD.session_id       AND NEW.seq IS OLD.seq
  AND NEW.ts IS OLD.ts                       AND NEW.ingested_at IS OLD.ingested_at
  AND NEW.actor IS OLD.actor                 AND NEW.kind IS OLD.kind
  AND NEW.name IS OLD.name                   AND NEW.content_truncated IS OLD.content_truncated
  AND NEW.parent_id IS OLD.parent_id         AND NEW.source_adapter IS OLD.source_adapter
  AND NEW.source_client IS OLD.source_client AND NEW.source_model IS OLD.source_model
  AND NEW.source_ref IS OLD.source_ref       AND NEW.internal IS OLD.internal
  AND NEW.schema_version IS OLD.schema_version
)
BEGIN
  SELECT RAISE(ABORT, 'sijill: events are immutable (only redaction is allowed)');
END;

CREATE TRIGGER events_no_delete BEFORE DELETE ON events
BEGIN
  SELECT RAISE(ABORT, 'sijill: events are append-only');
END;

------------------------------------------------------------------------------
-- Full-text index (external content over events; SPEC §4.1 S2)
------------------------------------------------------------------------------
CREATE VIRTUAL TABLE events_fts USING fts5(
  content,
  name,
  content = 'events',
  content_rowid = 'id',
  tokenize = 'porter unicode61'
);
-- Deleting a row (redaction) removes its tokens from the index at once, instead of
-- leaving them in old segments until a merge (SPEC §11.2).
INSERT INTO events_fts (events_fts, rank) VALUES ('secure-delete', 1);

CREATE TRIGGER events_fts_ai AFTER INSERT ON events
BEGIN
  INSERT INTO events_fts (rowid, content, name) VALUES (NEW.id, NEW.content, NEW.name);
END;

CREATE TRIGGER events_fts_redact AFTER UPDATE OF redacted ON events
WHEN OLD.redacted = 0 AND NEW.redacted = 1
BEGIN
  INSERT INTO events_fts (events_fts, rowid, content, name) VALUES ('delete', OLD.id, OLD.content, OLD.name);
END;

------------------------------------------------------------------------------
-- Deterministic projection maintained in the append transaction (SPEC §9.2)
-- Rebuild:
--   DELETE FROM sessions;
--   INSERT INTO sessions SELECT session_id, ... GROUP BY session_id;  -- see store code
------------------------------------------------------------------------------
CREATE TABLE sessions (
  session_id     TEXT PRIMARY KEY,
  first_event_id TEXT NOT NULL,
  last_event_id  TEXT NOT NULL,
  started_at     TEXT NOT NULL,
  last_event_at  TEXT NOT NULL,
  event_count    INTEGER NOT NULL,
  client         TEXT,
  model          TEXT,
  project        TEXT
);

CREATE TRIGGER sessions_ai AFTER INSERT ON events
BEGIN
  INSERT INTO sessions (session_id, first_event_id, last_event_id, started_at, last_event_at,
                        event_count, client, model, project)
  VALUES (NEW.session_id, NEW.event_id, NEW.event_id, NEW.ts, NEW.ts, 1,
          NEW.source_client, NEW.source_model,
          CASE WHEN NEW.kind = 'session_start' THEN json_extract(NEW.payload, '$.project') END)
  ON CONFLICT (session_id) DO UPDATE SET
    last_event_id = excluded.last_event_id,
    last_event_at = max(sessions.last_event_at, excluded.last_event_at),
    started_at    = min(sessions.started_at, excluded.started_at),
    event_count   = sessions.event_count + 1,
    client        = coalesce(sessions.client, excluded.client),
    model         = coalesce(excluded.model, sessions.model),
    project       = coalesce(sessions.project, excluded.project);
END;

------------------------------------------------------------------------------
-- Projector metadata (SPEC §9)
------------------------------------------------------------------------------
CREATE TABLE projection_state (
  projection          TEXT PRIMARY KEY,
  version             TEXT NOT NULL,
  active_generation   INTEGER NOT NULL DEFAULT 0,
  watermark           INTEGER NOT NULL DEFAULT 0,   -- last events.id processed (active generation)
  building_generation INTEGER,
  building_version    TEXT,
  building_watermark  INTEGER,
  status              TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active','building','failed')),
  updated_at          TEXT NOT NULL
);

CREATE TABLE provenance (
  projection  TEXT NOT NULL,
  generation  INTEGER NOT NULL,
  derived_key TEXT NOT NULL,
  event_id    TEXT NOT NULL,
  PRIMARY KEY (projection, generation, derived_key, event_id)
) WITHOUT ROWID;
CREATE INDEX provenance_event ON provenance (event_id);

-- Content-addressed cache of model-derived outputs (SPEC §9.4)
CREATE TABLE llm_cache (
  input_hash TEXT PRIMARY KEY,
  projection TEXT NOT NULL,
  model      TEXT NOT NULL,
  output     TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE TABLE llm_cache_sources (            -- lets redaction delete outputs derived from redacted events
  input_hash TEXT NOT NULL REFERENCES llm_cache(input_hash) ON DELETE CASCADE,
  event_id   TEXT NOT NULL,
  PRIMARY KEY (input_hash, event_id)
) WITHOUT ROWID;
CREATE INDEX llm_cache_sources_event ON llm_cache_sources (event_id);

------------------------------------------------------------------------------
-- L1 and L0 projections (generation-scoped; SPEC §9.3)
------------------------------------------------------------------------------
CREATE TABLE l1_entities (
  generation  INTEGER NOT NULL,
  entity_type TEXT NOT NULL,      -- path | url | error | git_ref | tool | command
  value       TEXT NOT NULL,
  event_id    TEXT NOT NULL,
  session_id  TEXT NOT NULL,
  ts          TEXT NOT NULL,
  PRIMARY KEY (generation, entity_type, value, event_id)
) WITHOUT ROWID;
CREATE INDEX l1_entities_value ON l1_entities (generation, value);

CREATE TABLE l1_session_summaries (
  generation     INTEGER NOT NULL,
  session_id     TEXT NOT NULL,
  title          TEXT,
  summary        TEXT,
  topics         TEXT CHECK (topics IS NULL OR json_valid(topics)),
  input_hash     TEXT NOT NULL,
  as_of_event_id TEXT NOT NULL,
  stale          INTEGER NOT NULL DEFAULT 0 CHECK (stale IN (0,1)),
  created_at     TEXT NOT NULL,
  PRIMARY KEY (generation, session_id)
);

CREATE TABLE l1_session_titles (  -- rule-based titles (SPEC §9.1.3)
  generation      INTEGER NOT NULL,
  session_id      TEXT NOT NULL,
  title           TEXT,            -- NULL while invalidated by a redaction
  source_event_id TEXT NOT NULL,
  stale           INTEGER NOT NULL DEFAULT 0 CHECK (stale IN (0,1)),
  updated_at      TEXT NOT NULL,
  PRIMARY KEY (generation, session_id)
);

CREATE TABLE l0_facts (
  generation       INTEGER NOT NULL,
  key              TEXT NOT NULL,   -- e.g. 'note:<event_id>', 'project.current'
  value            TEXT NOT NULL,
  source_event_ids TEXT NOT NULL CHECK (json_valid(source_event_ids)),
  as_of_event_id   TEXT NOT NULL,
  stale            INTEGER NOT NULL DEFAULT 0 CHECK (stale IN (0,1)),
  updated_at       TEXT NOT NULL,
  PRIMARY KEY (generation, key)
);

-- strftime's %f gives SS.SSS; the appended 000 makes the six fractional digits SPEC §3.3 requires.
INSERT INTO projection_state (projection, version, updated_at) VALUES
  ('l1_entities',          '1', strftime('%Y-%m-%dT%H:%M:%f000Z', 'now')),
  ('l1_session_summaries', '1', strftime('%Y-%m-%dT%H:%M:%f000Z', 'now')),
  ('l0_facts',             '1', strftime('%Y-%m-%dT%H:%M:%f000Z', 'now')),
  ('l1_session_titles',    '1', strftime('%Y-%m-%dT%H:%M:%f000Z', 'now'));

------------------------------------------------------------------------------
-- Proxy session chains (reference implementation detail; rebuildable from the log)
-- hash_k = sha256(hash_{k-1} || normalize(message_k)); because each hash covers the
-- whole prefix, the longest matching prefix is one indexed lookup:
--   SELECT session_id, pos FROM proxy_chains WHERE hash IN (...) ORDER BY pos DESC LIMIT 1;
------------------------------------------------------------------------------
CREATE TABLE proxy_chains (
  session_id TEXT NOT NULL,
  pos        INTEGER NOT NULL,
  hash       TEXT NOT NULL,
  PRIMARY KEY (session_id, pos)
) WITHOUT ROWID;
CREATE INDEX proxy_chains_hash ON proxy_chains (hash);

------------------------------------------------------------------------------
-- Query surface: the public, versioned views (SPEC §5)
------------------------------------------------------------------------------
CREATE VIEW v_events AS
SELECT e.event_id,
       e.session_id,
       e.seq,
       e.ts,
       e.actor,
       e.kind,
       e.name,
       e.content,                                      -- NULL when redacted
       e.content_truncated,
       e.parent_id,
       json_extract(e.payload, '$.tool_call_id') AS tool_call_id,
       json_extract(e.payload, '$.is_error')     AS is_error,
       e.source_model                            AS model
FROM events e
WHERE e.internal = 0;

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

CREATE VIEW v_feedback AS
SELECT e.event_id,
       e.session_id,
       e.ts,
       json_extract(e.payload, '$.signal')          AS signal,
       json_extract(e.payload, '$.score')           AS score,
       json_extract(e.payload, '$.target_event_id') AS target_event_id,
       e.content
FROM events e
WHERE e.kind = 'feedback' AND e.internal = 0;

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

CREATE VIEW v_entities AS
SELECT n.entity_type,
       n.value,
       n.event_id,
       n.session_id,
       n.ts
FROM l1_entities n
WHERE n.generation = (SELECT active_generation FROM projection_state WHERE projection = 'l1_entities');
