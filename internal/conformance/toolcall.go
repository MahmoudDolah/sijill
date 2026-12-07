package conformance

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/MahmoudDolah/sijill"
	"github.com/MahmoudDolah/sijill/internal/store"
	"github.com/MahmoudDolah/sijill/internal/tools"
)

// outputSchemas compiles each tool's output schema from tools.schema.json
// once per test binary.
var outputSchemas = sync.OnceValues(func() (map[string]*jsonschema.Schema, error) {
	raw, err := sijill.Schemas.ReadFile(sijill.ToolsSchemaPath)
	if err != nil {
		return nil, err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	const id = "urn:sijill:schema:0.1:tools"
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	if err := c.AddResource(id, doc); err != nil {
		return nil, err
	}
	out := map[string]*jsonschema.Schema{}
	for name, def := range map[string]string{
		tools.Describe: "describe_output", tools.Search: "search_output",
		tools.Read: "read_output", tools.Query: "query_output",
	} {
		if out[name], err = c.Compile(id + "#/$defs/" + def); err != nil {
			return nil, err
		}
	}
	return out, nil
})

// rawCall runs a tool, checks the result against the tool's output schema,
// and returns it decoded with numbers as json.Number.
func rawCall(t *testing.T, b Backend, name, input string, budget tools.Budget) map[string]any {
	t.Helper()
	out := b.Tools.Call(context.Background(), name, json.RawMessage(input), budget)
	schemas, err := outputSchemas()
	if err != nil {
		t.Fatal(err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(out))
	if err != nil {
		t.Fatalf("%s(%s): result is not JSON: %v\n%s", name, input, err, out)
	}
	if sch := schemas[name]; sch != nil {
		if err := sch.Validate(inst); err != nil {
			t.Fatalf("%s(%s): result does not match the output schema: %v\n%s", name, input, err, out)
		}
	}
	d := json.NewDecoder(bytes.NewReader(out))
	d.UseNumber()
	var m map[string]any
	if err := d.Decode(&m); err != nil {
		t.Fatal(err)
	}
	return m
}

// call expects a successful result.
func call(t *testing.T, b Backend, name, input string) map[string]any {
	t.Helper()
	m := rawCall(t, b, name, input, nil)
	if e, ok := m["error"]; ok {
		t.Fatalf("%s(%s): error %v", name, input, e)
	}
	return m
}

// callErr expects an error result and returns its code.
func callErr(t *testing.T, b Backend, name, input string) string {
	t.Helper()
	m := rawCall(t, b, name, input, nil)
	e, ok := m["error"].(map[string]any)
	if !ok {
		t.Fatalf("%s(%s): got %v, want an error result", name, input, m)
	}
	return e["code"].(string)
}

func wantCode(t *testing.T, b Backend, name, input, code string) {
	t.Helper()
	if got := callErr(t, b, name, input); got != code {
		t.Errorf("%s(%s): code %s, want %s", name, input, got, code)
	}
}

func list(m map[string]any, key string) []map[string]any {
	raw, _ := m[key].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, x := range raw {
		out = append(out, x.(map[string]any))
	}
	return out
}

// hitIDs returns the event ids of a search result, in order.
func hitIDs(m map[string]any) []string {
	var ids []string
	for _, h := range list(m, "hits") {
		ids = append(ids, h["event_id"].(string))
	}
	return ids
}

func num(v any) int64 {
	n, _ := v.(json.Number).Int64()
	return n
}

func jsonString(v any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// corpus is the fixture for the M2 areas.
type corpus struct {
	start, question, call, result, internalCall, internalResult, answer, feedback string // session s1
	deploy, deployed, long                                                        string // session s2, older
}

// seedCorpus writes two sessions. s1 (2026-12-01) asks about a price
// column and includes an internal memory-tool exchange; s2 (2026-11-20)
// talks about a deploy and holds one event over 32 KiB.
func seedCorpus(t *testing.T, b Backend) corpus {
	t.Helper()
	src := store.Source{Adapter: "conformance"}
	ev := func(sid, ts, actor, kind, name string, content *string, payload string) store.Event {
		e := store.Event{SessionID: sid, TS: ts, Actor: actor, Kind: kind, Name: name, Content: content, Source: src}
		if payload != "" {
			e.Payload = json.RawMessage(payload)
		}
		return e
	}
	r := mustAppend(t, b.Store,
		ev("s1", "2026-12-01T10:00:00Z", "harness", "session_start", "", nil, `{"project":"sijill"}`),
		ev("s1", "2026-12-01T10:00:01Z", "user", "message", "", str("after the migration which price column is right: prc_usd or prc_v2?"), `{"role":"user"}`),
		ev("s1", "2026-12-01T10:00:02Z", "assistant", "tool_call", "bash", nil, `{"tool_call_id":"t1","arguments":{"cmd":"psql -c '\\d items'"}}`),
	)
	c := corpus{start: r[0].EventID, question: r[1].EventID, call: r[2].EventID}

	result := ev("s1", "2026-12-01T10:00:03Z", "tool", "tool_result", "bash", str("column prc_v2 numeric added by migration 0042"), `{"tool_call_id":"t1","is_error":false}`)
	result.ParentID = c.call
	ic := ev("s1", "2026-12-01T10:00:04Z", "assistant", "tool_call", "memory_search", nil, `{"tool_call_id":"t2","arguments":{"query":"price"}}`)
	ic.Internal = true
	ir := ev("s1", "2026-12-01T10:00:05Z", "tool", "tool_result", "memory_search", str("internal lookup: zanzibar price notes"), `{"tool_call_id":"t2"}`)
	ir.Internal = true
	r = mustAppend(t, b.Store, result, ic, ir,
		ev("s1", "2026-12-01T10:00:06Z", "assistant", "message", "", str("use prc_v2; prc_usd is deprecated"), `{"role":"assistant"}`))
	c.result, c.internalCall, c.internalResult, c.answer = r[0].EventID, r[1].EventID, r[2].EventID, r[3].EventID

	fb := ev("s1", "2026-12-01T10:00:07Z", "user", "feedback", "", str("exactly right"), `{"signal":"positive","score":1,"target_event_id":"`+c.answer+`"}`)
	long := "needleword opens this " + bigText(40000) + " closingword"
	r = mustAppend(t, b.Store, fb,
		ev("s2", "2026-11-20T09:00:00Z", "user", "message", "", str("deploy the release to staging"), `{"role":"user"}`),
		ev("s2", "2026-11-20T09:00:01Z", "assistant", "message", "", str("release deployed to the staging cluster"), `{"role":"assistant"}`),
		ev("s2", "2026-11-20T09:00:02Z", "user", "message", "", str(long), `{"role":"user"}`),
	)
	c.feedback, c.deploy, c.deployed, c.long = r[0].EventID, r[1].EventID, r[2].EventID, r[3].EventID
	return c
}

func bigText(n int) string {
	b := make([]byte, 0, n)
	for len(b) < n {
		b = append(b, "filler "...)
	}
	return string(b[:n])
}
