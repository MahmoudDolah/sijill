import sqlite3, sys, json

ddl = open(sys.argv[1]).read()
c = sqlite3.connect(":memory:")
c.execute("PRAGMA foreign_keys=ON")
c.execute("PRAGMA secure_delete=ON")
c.executescript(ddl)

def ins(i, sid, seq, ts, actor, kind, content, name=None, payload=None, internal=0, ref=None, model="m1", parent=None):
    c.execute("""INSERT INTO events(event_id,session_id,seq,ts,ingested_at,actor,kind,name,content,payload,
                 source_adapter,source_model,source_ref,internal,parent_id) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)""",
              (i, sid, seq, ts, ts, actor, kind, name, content,
               json.dumps(payload) if payload is not None else None, "proxy", model, ref, internal, parent))

ins("01A", "s1", 1, "2026-12-01T10:00:00.000000Z", "harness", "session_start", None, payload={"project": "sijill"})
ins("01B", "s1", 2, "2026-12-01T10:00:01.000000Z", "user", "message", "after the migration which price column is right: prc_usd or prc_v2?", payload={"role": "user"})
ins("01C", "s1", 3, "2026-12-01T10:00:02.000000Z", "assistant", "tool_call", None, name="bash", payload={"tool_call_id": "t1", "arguments": {"cmd": "psql -c '\\d items'"}})
ins("01D", "s1", 4, "2026-12-01T10:00:03.000000Z", "tool", "tool_result", "column prc_v2 numeric added by migration 0042", name="bash", payload={"tool_call_id": "t1", "is_error": False}, parent="01C")
ins("01E", "s1", 5, "2026-12-01T10:00:04.000000Z", "assistant", "tool_call", None, name="memory_search", payload={"tool_call_id": "t2", "arguments": {"query": "x"}}, internal=1)
ins("01F", "s2", 1, "2026-12-02T09:00:00.000000Z", "user", "note", "I prefer tabs over spaces", ref="r1")
ins("01G", "s2", 2, "2026-12-02T09:00:05.000000Z", "user", "feedback", "that was wrong", payload={"signal": "correction", "target_event_id": "01D"})

def expect_fail(sql, args=(), why=""):
    try:
        c.execute(sql, args)
    except sqlite3.Error as e:
        print("  ok (rejected):", why, "->", e)
        return
    raise SystemExit("FAIL: expected rejection: " + why)

print("immutability")
expect_fail("UPDATE events SET content='x' WHERE event_id='01B'", why="content edit")
expect_fail("UPDATE events SET redacted=1, content=NULL, payload=NULL, attrs=NULL, ts='2020' WHERE event_id='01B'", why="redaction that also changes ts")
expect_fail("DELETE FROM events WHERE event_id='01B'", why="delete")
expect_fail("INSERT INTO events(event_id,session_id,seq,ts,ingested_at,actor,kind,source_adapter,source_ref) VALUES('01Z','s9',1,'t','t','user','message','x','r1')", why="duplicate source_ref")
expect_fail("INSERT INTO events(event_id,session_id,seq,ts,ingested_at,actor,kind,source_adapter) VALUES('01Y','s1',2,'t','t','user','message','x')", why="duplicate seq")
expect_fail("INSERT INTO events(event_id,session_id,seq,ts,ingested_at,actor,kind,source_adapter) VALUES('01X','s9',1,'t','t','robot','message','x')", why="bad actor")

def search(q, internal=False):
    sql = """SELECT e.event_id, snippet(events_fts, 0, '«', '»', '…', 8)
             FROM events_fts JOIN events e ON e.id = events_fts.rowid
             WHERE events_fts MATCH ? AND (? OR e.internal = 0)
             ORDER BY bm25(events_fts, 1.0, 2.0), e.ts DESC"""
    return c.execute(sql, (q, int(internal))).fetchall()

print("search")
print("  migration:", search("migration"))
print("  prc_v2 phrase:", search('"prc_v2"'))
print("  migrat* :", search("migrat*"))
print("  memory_search excluded:", search("memory_search"), "| included:", search("memory_search", True))
assert len(search("migration")) == 2
assert search("memory_search") == [] and len(search("memory_search", True)) == 1

print("sessions projection:", c.execute("SELECT session_id, event_count, project, started_at, last_event_at FROM sessions ORDER BY 1").fetchall())
assert c.execute("SELECT event_count, project FROM sessions WHERE session_id='s1'").fetchone() == (5, "sijill")

print("redaction")
c.execute("UPDATE events SET redacted=1, content=NULL, payload=NULL, attrs=NULL, blob_sha256=NULL WHERE event_id='01D'")
print("  after redact, search migration:", search("migration"))
assert [r[0] for r in search("migration")] == ["01B"]
c.execute("INSERT INTO events_fts(events_fts) VALUES('integrity-check')")
print("  fts integrity ok")
expect_fail("UPDATE events SET redacted=1, content=NULL, payload=NULL, attrs=NULL WHERE event_id='01D'", why="re-redaction (already redacted)")

print("views")
for v in ["v_events", "v_sessions", "v_tool_calls", "v_feedback", "v_facts", "v_entities"]:
    rows = c.execute(f"SELECT * FROM {v}").fetchall()
    cols = [d[0] for d in c.execute(f"SELECT * FROM {v} LIMIT 0").description]
    print(f"  {v}: {len(rows)} rows, cols={cols}")
print("  v_tool_calls:", c.execute("SELECT call_event_id,result_event_id,name,arguments,is_error FROM v_tool_calls").fetchall())
assert c.execute("SELECT count(*) FROM v_events WHERE kind='tool_call'").fetchone()[0] == 1  # internal excluded
assert c.execute("SELECT result_event_id FROM v_tool_calls").fetchone()[0] == "01D"  # link survives redaction
assert c.execute("SELECT content FROM v_events WHERE event_id='01D'").fetchone()[0] is None

print("read-only connection + query_only")
import tempfile, os
p = os.path.join(tempfile.mkdtemp(), "t.db")
d = sqlite3.connect(p); d.executescript(ddl); d.commit(); d.close()
ro = sqlite3.connect(f"file:{p}?mode=ro", uri=True); ro.execute("PRAGMA query_only=ON")
for bad in ["DELETE FROM meta", "CREATE TABLE x(a)", "INSERT INTO meta VALUES('a','b')"]:
    try:
        ro.execute(bad); raise SystemExit("FAIL ro allowed " + bad)
    except sqlite3.Error as e:
        print("  ok (rejected):", bad, "->", e)

# authorizer: allow reads only through v_* views
ro2 = sqlite3.connect(f"file:{p}?mode=ro", uri=True)
VIEWS = {"v_events", "v_sessions", "v_tool_calls", "v_feedback", "v_facts", "v_entities"}
def auth(action, a1, a2, dbname, source):  # SPEC §5.1: exact view names, not a v_ prefix
    if action in (sqlite3.SQLITE_SELECT, sqlite3.SQLITE_RECURSIVE): return sqlite3.SQLITE_OK
    if action == sqlite3.SQLITE_READ:
        if a1 in VIEWS or source in VIEWS: return sqlite3.SQLITE_OK
        if not dbname: return sqlite3.SQLITE_OK  # recursive CTE reading itself
        return sqlite3.SQLITE_DENY
    if action == sqlite3.SQLITE_FUNCTION: return sqlite3.SQLITE_OK
    return sqlite3.SQLITE_DENY
ro2.set_authorizer(auth)
print("  authorizer, view read:", ro2.execute("SELECT count(*) FROM v_events").fetchone())
print("  authorizer, view with subquery:", ro2.execute("SELECT count(*) FROM v_sessions").fetchone())
print("  authorizer, recursive CTE:", ro2.execute("WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<3) SELECT count(*) FROM n").fetchone())
# A CTE named exactly like a view still passes the authorizer (SQLite reports CTE names as the view);
# §5.1 requires a separate statement check for that case, so it is not tested here.
for bad in ["SELECT * FROM events", "SELECT * FROM meta", "WITH v_x AS (SELECT * FROM events) SELECT * FROM v_x",
            "PRAGMA table_info(events)", "ATTACH 'x.db' AS x"]:
    try:
        ro2.execute(bad).fetchall(); raise SystemExit("FAIL authorizer allowed " + bad)
    except sqlite3.Error as e:
        print("  ok (rejected):", bad, "->", e)
print("ALL DDL CHECKS PASSED")
