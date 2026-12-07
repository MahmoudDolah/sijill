import json, re, sqlite3, sys
from jsonschema import Draft202012Validator
from referencing import Registry, Resource

root = sys.argv[1]
spec = open(f"{root}/spec/SPEC.md").read()
ev = json.load(open(f"{root}/spec/schemas/event.schema.json"))
tl = json.load(open(f"{root}/spec/schemas/tools.schema.json"))
ddl = open(f"{root}/spec/schemas/sqlite.sql").read()
fails = []
def check(cond, msg):
    print(("  ok  " if cond else "  FAIL ") + msg)
    if not cond: fails.append(msg)

print("metaschema")
Draft202012Validator.check_schema(ev); print("  ok  event.schema.json valid 2020-12")
Draft202012Validator.check_schema(tl); print("  ok  tools.schema.json valid 2020-12")

print("event samples")
V = Draft202012Validator(ev, format_checker=Draft202012Validator.FORMAT_CHECKER)
good = [
  {"session_id": "s1", "ts": "2026-12-01T10:00:00Z", "actor": "user", "kind": "message", "content": "hi", "payload": {"role": "user"}, "source": {"adapter": "proxy"}},
  {"session_id": "s1", "ts": "2026-12-01T10:00:00Z", "actor": "assistant", "kind": "tool_call", "name": "bash", "payload": {"tool_call_id": "t1", "arguments": {"cmd": "ls"}}, "source": {"adapter": "proxy"}},
  {"session_id": "s1", "ts": "2026-12-01T10:00:00Z", "actor": "tool", "kind": "tool_result", "name": "bash", "content": "a\nb", "payload": {"tool_call_id": "t1", "is_error": False}, "parent_id": "01JEQ5Z8G3K7N9P2R4T6V8W0XY", "source": {"adapter": "proxy"}},
  {"session_id": "s1", "ts": "2026-12-01T10:00:00Z", "actor": "user", "kind": "note", "content": "tabs", "source": {"adapter": "proxy", "ref": "x"}, "attrs": {"gen_ai.conversation.id": "s1", "sijill.replayed": True}},
]
bad = [
  ({"session_id": "s1", "ts": "2026-12-01T10:00:00Z", "actor": "robot", "kind": "message", "source": {"adapter": "p"}}, "bad actor"),
  ({"session_id": "s1", "ts": "2026-12-01T10:00:00Z", "actor": "assistant", "kind": "tool_call", "source": {"adapter": "p"}}, "tool_call without name/payload"),
  ({"session_id": "s1", "ts": "2026-12-01T10:00:00Z", "actor": "user", "kind": "note", "source": {"adapter": "p"}}, "note without content"),
  ({"session_id": "s 1", "ts": "2026-12-01T10:00:00Z", "actor": "user", "kind": "message", "source": {"adapter": "p"}}, "bad session id"),
  ({"session_id": "s1", "ts": "yesterday", "actor": "user", "kind": "message", "source": {"adapter": "p"}}, "bad ts"),
  ({"session_id": "s1", "ts": "2026-12-01T10:00:00Z", "actor": "user", "kind": "message", "source": {"adapter": "p"}, "attrs": {"Bad Key": 1}}, "bad attr key"),
  ({"session_id": "s1", "ts": "2026-12-01T10:00:00Z", "actor": "user", "kind": "feedback", "payload": {"signal": "meh"}, "source": {"adapter": "p"}}, "bad feedback signal"),
]
for g in good:
    errs = list(V.iter_errors(g)); check(not errs, f"accepts {g['kind']}" + (f": {errs[0].message}" if errs else ""))
has_dt = "date-time" in Draft202012Validator.FORMAT_CHECKER.checkers
for b, why in bad:
    if why == "bad ts" and not has_dt:
        print("  skip rejects bad ts (pip install rfc3339-validator to assert date-time)")
        continue
    check(bool(list(V.iter_errors(b))), f"rejects {why}")
# parent_id pattern: the sample above uses a non-ULID-ish string? verify ULID charset
check(re.fullmatch(ev["properties"]["parent_id"]["pattern"], "01JEQ5Z8G3K7N9P2R4T6V8W0XY") is not None, "sample parent_id matches ULID pattern")

print("tool contract")
reg = Registry().with_resource(tl["$id"], Resource.from_contents(tl))
def sub(ref):
    return Draft202012Validator({"$ref": tl["$id"] + ref}, registry=reg, format_checker=Draft202012Validator.FORMAT_CHECKER)
names = [t["name"] for t in tl["x-sijill-tools"]]
check(names == ["memory_describe", "memory_search", "memory_read", "memory_query"], f"tool names {names}")
for t in tl["x-sijill-tools"]:
    key = t["input"]["$ref"].split("/")[-1]
    s = tl["$defs"][key]
    check(s.get("type") == "object" and not any(k in s for k in ("oneOf", "anyOf", "allOf")), f"{t['name']} input is a flat object")
    check(re.fullmatch(r"[a-zA-Z0-9_-]{1,64}", t["name"]) is not None, f"{t['name']} valid function name")
    check(t["description"] in spec, f"{t['name']} description matches SPEC §6.1")

samples = {
  "#/$defs/search_input": ([{"query": "prc_v2 OR prc_usd", "limit": 5}], [{}, {"query": ""}, {"query": "x", "limit": 99}]),
  "#/$defs/read_input": ([{"event_ids": ["01JEQ5Z8G3K7N9P2R4T6V8W0XY"]}, {"session_id": "s1", "before": 3}], [{"event_ids": []}, {"bogus": 1}]),
  "#/$defs/query_input": ([{"sql": "SELECT count(*) FROM v_events", "params": [1, "a", None]}], [{"sql": ""}, {}]),
  "#/$defs/describe_input": ([{}, {"include": ["facts"]}], [{"include": ["nope"]}]),
  "#/$defs/search_output": ([{"hits": [{"event_id": "01JEQ5Z8G3K7N9P2R4T6V8W0XY", "session_id": "s1", "seq": 2, "ts": "2026-12-01T10:00:01.000000Z", "actor": "user", "kind": "message", "snippet": "«migration»", "score": 1.2, "session_title": None}], "query_used": "migration", "hint": None},
                             {"error": {"code": "syntax_error", "message": "x", "hint": "quote it"}}],
                            [{"error": {"code": "oops", "message": "x"}}, {"hits": []}]),
  "#/$defs/query_output": ([{"columns": ["n"], "rows": [[3]], "row_count": 1, "truncated": False, "elapsed_ms": 1.5}], [{"columns": ["n"]}]),
  "#/$defs/read_output": ([{"events": [{"event_id": "01JEQ5Z8G3K7N9P2R4T6V8W0XY", "session_id": "s1", "seq": 4, "ts": "2026-12-01T10:00:03.000000Z", "actor": "tool", "kind": "tool_result", "content": None, "content_truncated": False, "has_blob": False, "redacted": True}], "session": None}], [{"events": [{"event_id": "x"}]}]),
}
for ref, (oks, nos) in samples.items():
    v = sub(ref)
    for o in oks:
        errs = list(v.iter_errors(o)); check(not errs, f"{ref.split('/')[-1]} accepts sample" + (f": {errs[0].message}" if errs else ""))
    for n in nos:
        check(bool(list(v.iter_errors(n))), f"{ref.split('/')[-1]} rejects {json.dumps(n)[:60]}")

print("cross-file consistency")
c = sqlite3.connect(":memory:"); c.executescript(ddl)
# views & columns in SPEC §5 table vs DDL
sec5 = spec.split("## 5. Query surface")[1].split("### 5.1")[0]
for m in re.finditer(r"\| `(v_\w+)` \| (.+?) \|\n", sec5):
    view, colstr = m.group(1), m.group(2)
    speccols = re.findall(r"`?(\w+)`?", colstr.split(" — ")[0])
    dbcols = [d[0] for d in c.execute(f"SELECT * FROM {view} LIMIT 0").description]
    check(speccols == dbcols, f"{view} columns match SPEC ({len(dbcols)})" + ("" if speccols == dbcols else f" spec={speccols} db={dbcols}"))
# kinds
schema_kinds = ev["properties"]["kind"]["enum"]
sql_kinds = re.findall(r"'(\w+)'", re.search(r"kind\s+TEXT NOT NULL CHECK \(kind IN \((.*?)\)\)", ddl, re.S).group(1))
spec_kinds = re.findall(r"^\| `(\w+)` \| (?:user|assistant|tool|harness)", spec.split("### 3.2")[1].split("### 3.3")[0], re.M)
check(schema_kinds == sql_kinds == spec_kinds, f"kinds agree across schema/sql/spec: {schema_kinds}")
# error codes
spec_codes = [x for x in re.findall(r"^\| `(\w+)` \| ", spec.split("### 6.6 Errors")[1].split("### 6.7")[0], re.M) if x != "code"]
schema_codes = tl["$defs"]["error_result"]["properties"]["error"]["properties"]["code"]["enum"]
check(spec_codes == schema_codes, f"error codes agree: {schema_codes}")
# actors
check(ev["properties"]["actor"]["enum"] == re.findall(r"'(\w+)'", re.search(r"actor IN \((.*?)\)", ddl).group(1)), "actors agree")
# numeric limits mentioned in spec vs schema
check(tl["$defs"]["search_input"]["properties"]["limit"]["maximum"] == 50 and "max 50)" in spec, "search limit 50")
check(tl["$defs"]["query_input"]["properties"]["limit"]["maximum"] == 500 and "max 500" in spec, "query limit 500")
check(tl["$defs"]["read_input"]["properties"]["event_ids"]["maxItems"] == 20 and "(1–20 ids)" in spec, "read ids 20")
check(tl["$defs"]["read_input"]["properties"]["max_chars_per_event"]["maximum"] == 32768 and "max 32,768" in spec, "max chars 32768")
print("FAILURES:", len(fails))
sys.exit(1 if fails else 0)
