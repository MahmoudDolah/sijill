package proxy

import (
	"context"
	"encoding/json"
	"testing"
)

func TestZZProbeTools(t *testing.T) {
	e := newEnv(t, defaultOpts())
	e.up.push(answer(t, "prc_v2."))
	e.chat(req(sys, user1))
	ctx := context.Background()
	for _, c := range []struct{ name, in string }{
		{"memory_query", `{"sql":"SELECT ?","params":[{"a":1}]}`},
		{"memory_query", `{"sql":"SELECT ?","params":[[1]]}`},
		{"memory_query", `{"sql":"SELECT ?","params":[1.5]}`},
		{"memory_query", `{"sql":"SELECT ?","params":[12345678901234567890]}`},
		{"memory_query", `{"sql":"SELECT ?","params":[1e400]}`},
		{"memory_query", `{"sql":"SELECT ?","params":[true]}`},
		{"memory_query", `{"sql":"SELECT ?","params":[null]}`},
		{"memory_query", `{"sql":"SELECT 1\u0000; DROP"}`},
		{"memory_query", `{"sql":"SELECT 'a\u0000b'"}`},
		{"memory_query", `{"sql":"SELECT x'00ff'"}`},
		{"memory_query", `{"sql":"SELECT 1e999"}`},
		{"memory_query", `{"sql":"SELECT 9223372036854775807 + 1"}`},
		{"memory_query", `{"sql":"SELECT json('{')"}`},
		{"memory_query", `{"sql":"SELECT * FROM v_events WHERE ts > :since","params":["x"]}`},
		{"memory_query", `{"sql":"SELECT ?1, ?1","params":[1]}`},
		{"memory_query", `{"sql":"SELECT ?5","params":[1]}`},
		{"memory_query", `{"sql":"SELECT 1","params":[1]}`},
		{"memory_query", `{"sql":"SELECT abs(-9223372036854775808)"}`},
		{"memory_query", `{"sql":"SELECT printf('%.*c', 100000000, 'x')"}`},
		{"memory_query", `{"sql":"SELECT zeroblob(10)"}`},
		{"memory_query", `{"sql":"WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c) SELECT count(*) FROM c"}`},
		{"memory_query", `{"sql":"SELECT strftime('%s','now')"}`},
		{"memory_query", `{"sql":"SELECT date('now','+1000000 years')"}`},
		{"memory_query", `{"sql":"select 1 -- ;"}`},
		{"memory_query", `{"sql":"SELECT 1 /* ; */"}`},
		{"memory_query", `{"sql":"SELECT [a"}`},
		{"memory_query", `{"sql":"VALUES (1)"}`},
		{"memory_query", `{"sql":"SELECT sqlite_version()"}`},
		{"memory_read", `{"event_ids":["x\u0000y"]}`},
		{"memory_read", `{"session_id":"nope"}`},
		{"memory_read", `{"session_id":"x","from_seq":5,"to_seq":1}`},
		{"memory_read", `{"session_id":"x","from_seq":-5,"to_seq":100000000000}`},
		{"memory_search", `{"query":"x","since":"2026-13-01T00:00:00Z"}`},
		{"memory_search", `{"query":"x","offset":1000,"limit":50}`},
		{"memory_search", `{"query":"\u0001\u0002"}`},
		{"memory_describe", `{"x":1}`},
	} {
		out := e.tl.Call(ctx, c.name, json.RawMessage(c.in), nil)
		s := string(out)
		if len(s) > 200 {
			s = s[:200]
		}
		t.Logf("%s %s -> %s", c.name, c.in, s)
	}
}
