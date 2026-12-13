package proxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MahmoudDolah/sijill/internal/tools"
)

// sseFile replays a recorded stream from testdata.
func sseFile(t *testing.T, runtime, name string) func() (int, string) {
	return func() (int, string) {
		b, err := os.ReadFile(filepath.Join("../../testdata/proxy", runtime, name))
		if err != nil {
			t.Fatal(err)
		}
		return 200, string(b)
	}
}

// sse builds a stream from chunk bodies, each a JSON choices delta wrapped in
// the usual envelope, ending with [DONE].
func sse(id string, deltas ...string) func() (int, string) {
	return func() (int, string) {
		var b strings.Builder
		for _, d := range deltas {
			b.WriteString(`data: {"id":"` + id + `","object":"chat.completion.chunk","created":7,"model":"m","choices":[` + d + "]}\n\n")
		}
		b.WriteString("data: [DONE]\n\n")
		return 200, b.String()
	}
}

// streamed is what the client received.
type streamed struct {
	chunks []map[string]any
	errors []map[string]any
	dones  int
	after  int // events after the first [DONE]
}

func parseStream(t *testing.T, body string) streamed {
	t.Helper()
	var out streamed
	r := newSSEReader(strings.NewReader(body))
	for {
		data, err := r.next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if out.dones > 0 {
			out.after++
		}
		if string(data) == "[DONE]" {
			out.dones++
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatalf("client got a non-JSON event %q", data)
		}
		if e, ok := m["error"].(map[string]any); ok {
			out.errors = append(out.errors, e)
			continue
		}
		out.chunks = append(out.chunks, m)
	}
	return out
}

func (s streamed) ids() map[string]bool {
	ids := map[string]bool{}
	for _, c := range s.chunks {
		ids[c["id"].(string)] = true
	}
	return ids
}

func (s streamed) deltas() []map[string]any {
	var out []map[string]any
	for _, c := range s.chunks {
		for _, ch := range c["choices"].([]any) {
			if d, ok := ch.(map[string]any)["delta"].(map[string]any); ok {
				out = append(out, d)
			}
		}
	}
	return out
}

func (s streamed) text() string {
	var b strings.Builder
	for _, d := range s.deltas() {
		if c, ok := d["content"].(string); ok {
			b.WriteString(c)
		}
	}
	return b.String()
}

func (s streamed) finishes() []string {
	var out []string
	for _, c := range s.chunks {
		for _, ch := range c["choices"].([]any) {
			if f, ok := ch.(map[string]any)["finish_reason"].(string); ok {
				out = append(out, f)
			}
		}
	}
	return out
}

func (s streamed) toolCalls() []any {
	var out []any
	for _, d := range s.deltas() {
		if tc, ok := d["tool_calls"].([]any); ok {
			out = append(out, tc...)
		}
	}
	return out
}

func (s streamed) usages() []map[string]any {
	var out []map[string]any
	for _, c := range s.chunks {
		if u, ok := c["usage"].(map[string]any); ok {
			out = append(out, u)
		}
	}
	return out
}

// wellFormed checks the shape every client stream must have (§8.1.7).
func (s streamed) wellFormed(t *testing.T) {
	t.Helper()
	if s.dones != 1 || s.after != 0 {
		t.Errorf("[DONE] seen %d times, %d events after it", s.dones, s.after)
	}
	if ids := s.ids(); len(ids) != 1 {
		t.Errorf("completion ids %v, want one", ids)
	}
	if f := s.finishes(); len(f) != 1 {
		t.Errorf("finish reasons %v, want one", f)
	}
}

// upstreamUsage sums the usage of recorded streams.
func upstreamUsage(t *testing.T, fs ...func() (int, string)) map[string]float64 {
	sum := map[string]float64{}
	for _, f := range fs {
		_, body := f()
		for _, u := range parseStream(t, body).usages() {
			for _, k := range usageKeys {
				sum[k] += u[k].(float64)
			}
		}
	}
	return sum
}

const streamUser = `{"role":"user","content":"Which price column did we pick?"}`

func streamReq(extra string, msgs ...string) string {
	return `{"model":"m","stream":true,"stream_options":{"include_usage":true},` + extra + `"messages":[` + strings.Join(msgs, ",") + `]}`
}

func TestStreamPlain(t *testing.T) {
	for _, tt := range []struct{ runtime, file string }{
		{"ollama", "stream-reasoning.sse"},
		{"llamacpp", "stream-plain.sse"},
	} {
		t.Run(tt.runtime, func(t *testing.T) {
			e := newEnv(t, defaultOpts())
			up := sseFile(t, tt.runtime, tt.file)
			e.up.push(up)
			code, body := e.chat(streamReq("", streamUser))
			if code != 200 {
				t.Fatalf("status %d: %s", code, body)
			}
			got := parseStream(t, body)
			got.wellFormed(t)
			_, raw := up()
			want := parseStream(t, raw)
			if got.text() != want.text() || got.text() == "" {
				t.Errorf("text %q, upstream sent %q", got.text(), want.text())
			}
			if u := got.usages(); len(u) != 1 || u[0]["total_tokens"] != want.usages()[0]["total_tokens"] {
				t.Errorf("usage %v", u)
			}
			if tt.runtime == "ollama" && !strings.Contains(body, `"reasoning":"Thinking"`) {
				t.Error("reasoning deltas not forwarded")
			}
			evs := e.events()
			last := evs[len(evs)-1]
			if last.kind != "message" || last.actor != "assistant" || last.content != want.text() {
				t.Errorf("recorded %s %q", kinds(evs), last.content)
			}
		})
	}
}

func TestStreamMemoryLoop(t *testing.T) {
	for _, tt := range []struct{ runtime, query string }{
		{"ollama", "price column"},
		{"llamacpp", "price"},
	} {
		t.Run(tt.runtime, func(t *testing.T) {
			e := newEnv(t, defaultOpts())
			e.up.push(answer(t, "We picked prc_v2."))
			e.chat(req(`{"role":"user","content":"Use the prc_v2 price column."}`)) // something to find

			tool, followup := sseFile(t, tt.runtime, "stream-tool.sse"), sseFile(t, tt.runtime, "stream-followup.sse")
			e.up.push(tool, followup)
			code, body := e.chat(streamReq("", streamUser))
			if code != 200 {
				t.Fatalf("status %d: %s", code, body)
			}
			got := parseStream(t, body)
			got.wellFormed(t)
			if tc := got.toolCalls(); len(tc) != 0 {
				t.Errorf("client saw tool calls %v", tc)
			}
			if f := got.finishes(); len(f) == 1 && f[0] != "stop" {
				t.Errorf("finish %q", f[0])
			}
			_, raw := followup()
			if got.text() != parseStream(t, raw).text() {
				t.Errorf("text %q", got.text())
			}
			roles := 0
			for _, d := range got.deltas() {
				if _, ok := d["role"]; ok {
					roles++
				}
			}
			if roles == 0 {
				t.Error("the opening role delta was dropped")
			}
			if wantSum := upstreamUsage(t, tool, followup); len(got.usages()) != 1 ||
				got.usages()[0]["total_tokens"] != wantSum["total_tokens"] || got.usages()[0]["prompt_tokens"] != wantSum["prompt_tokens"] {
				t.Errorf("usage %v, want sums %v", got.usages(), wantSum)
			}

			// The follow-up request carries the merged call and its result.
			sent := e.up.requests()
			msgs := sentMessages(t, sent[2])
			a, res := msgs[len(msgs)-2], msgs[len(msgs)-1]
			call := a["tool_calls"].([]any)[0].(map[string]any)
			var args map[string]string
			if err := json.Unmarshal([]byte(call["function"].(map[string]any)["arguments"].(string)), &args); err != nil ||
				!strings.HasPrefix(args["query"], tt.query) {
				t.Errorf("merged arguments %v (%v)", call["function"], err)
			}
			if res["role"] != "tool" || res["tool_call_id"] != call["id"] {
				t.Errorf("tool message %v", res)
			}
			var stream bool
			var body2 map[string]json.RawMessage
			_ = json.Unmarshal(sent[2].body, &body2)
			if err := json.Unmarshal(body2["stream"], &stream); err != nil || !stream {
				t.Error("follow-up request not streamed")
			}

			evs := e.events()
			tail := evs[len(evs)-4:]
			if k := kinds(tail); k != "user/message assistant/tool_call* tool/tool_result* assistant/message" {
				t.Fatalf("events: %s", k)
			}
			if tail[3].content != got.text() {
				t.Errorf("recorded %q, client got %q", tail[3].content, got.text())
			}
		})
	}
}

func TestStreamTextAndClientCalls(t *testing.T) {
	e := newEnv(t, defaultOpts())
	weather := `{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}`
	e.up.push(
		sse("r1",
			`{"index":0,"delta":{"role":"assistant","content":"Let me check. "},"finish_reason":null}`,
			`{"index":0,"delta":{"tool_calls":[{"index":0,"id":"m1","type":"function","function":{"name":"memory_search","arguments":"{\"query\":"}}]},"finish_reason":null}`,
			`{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"x\"}"}}]},"finish_reason":null}`,
			`{"index":0,"delta":{"tool_calls":[{"index":1,"id":"dropped","type":"function","function":{"name":"get_weather","arguments":"{}"}}]},"finish_reason":null}`,
			`{"index":0,"delta":{},"finish_reason":"tool_calls"}`),
		sse("r2",
			`{"index":0,"delta":{"role":"assistant","content":"Now the weather."},"finish_reason":null}`,
			`{"index":0,"delta":{"tool_calls":[{"index":3,"id":"c1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":"}}]},"finish_reason":null}`,
			`{"index":0,"delta":{"tool_calls":[{"index":3,"function":{"arguments":"\"Oslo\"}"}}]},"finish_reason":null}`,
			`{"index":0,"delta":{},"finish_reason":"tool_calls"}`),
	)
	code, body := e.chat(streamReq(`"tools":[`+weather+`],`, streamUser))
	if code != 200 {
		t.Fatalf("status %d", code)
	}
	got := parseStream(t, body)
	got.wellFormed(t)
	if got.ids()["r2"] || !got.ids()["r1"] {
		t.Errorf("ids %v", got.ids())
	}
	if got.text() != "Let me check. Now the weather." {
		t.Errorf("text %q", got.text())
	}
	tc := got.toolCalls()
	if len(tc) != 1 {
		t.Fatalf("tool calls %v", tc)
	}
	c := tc[0].(map[string]any)
	if c["index"] != float64(0) || c["id"] != "c1" || c["function"].(map[string]any)["arguments"] != `{"city":"Oslo"}` {
		t.Errorf("client call %v", c)
	}
	if f := got.finishes(); f[0] != "tool_calls" {
		t.Errorf("finish %v", f)
	}
	if len(got.usages()) != 0 {
		t.Error("usage sent though upstream sent none")
	}

	// The round-1 text reaches upstream with the memory call.
	msgs := sentMessages(t, e.up.requests()[1])
	if a := msgs[len(msgs)-2]; a["content"] != "Let me check. " || len(a["tool_calls"].([]any)) != 1 {
		t.Errorf("assistant turn sent back %v", a)
	}

	// The client's next request repeats what it received; it must match the chain.
	assistant := `{"role":"assistant","content":"Let me check. Now the weather.","tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Oslo\"}"}}]}`
	e.up.push(sse("r3", `{"index":0,"delta":{"role":"assistant","content":"Cold."},"finish_reason":null}`))
	e.chat(streamReq(`"tools":[`+weather+`],`, streamUser, assistant, `{"role":"tool","tool_call_id":"c1","content":"-3C"}`))
	evs := e.events()
	want := "harness/session_start user/message assistant/tool_call* tool/tool_result* assistant/message assistant/tool_call tool/tool_result assistant/message"
	if k := kinds(evs); k != want {
		t.Errorf("events:\n got %s\nwant %s", k, want)
	}
	if evs[4].content != "Let me check. Now the weather." || evs[2].content != `memory_search {"query":"x"}` {
		t.Errorf("recorded %q / %q", evs[4].content, evs[2].content)
	}
}

func TestStreamErrors(t *testing.T) {
	t.Run("first response", func(t *testing.T) {
		e := newEnv(t, defaultOpts())
		e.up.push(func() (int, string) { return 404, `{"error":{"message":"no such model"}}` })
		code, body := e.chat(streamReq("", streamUser))
		if code != 404 || body != `{"error":{"message":"no such model"}}` {
			t.Errorf("client got %d %s", code, body)
		}
	})
	t.Run("follow-up", func(t *testing.T) {
		e := newEnv(t, defaultOpts())
		e.up.push(
			sse("r1",
				`{"index":0,"delta":{"role":"assistant","content":"Checking."},"finish_reason":null}`,
				`{"index":0,"delta":{"tool_calls":[{"index":0,"id":"m1","type":"function","function":{"name":"memory_describe","arguments":"{}"}}]},"finish_reason":"tool_calls"}`),
			func() (int, string) { return 500, `{"error":{"message":"boom"}}` },
		)
		code, body := e.chat(streamReq("", streamUser))
		got := parseStream(t, body)
		if code != 200 || len(got.errors) != 1 || got.errors[0]["type"] != "upstream_error" || got.dones != 1 || got.text() != "Checking." {
			t.Errorf("client got %d %+v", code, got)
		}
		if k := kinds(e.events()); strings.HasSuffix(k, "assistant/message") {
			t.Errorf("a failed stream was recorded as a response: %s", k)
		}
	})
}

func TestStreamFailOpen(t *testing.T) {
	opts := defaultOpts()
	opts.InjectL0 = false // so the first round reaches the model
	e := newEnv(t, opts)
	e.up.push(
		sse("r1",
			`{"index":0,"delta":{"role":"assistant","content":"Let me look. "},"finish_reason":null}`,
			`{"index":0,"delta":{"tool_calls":[{"index":0,"id":"m1","type":"function","function":{"name":"memory_describe","arguments":"{}"}}]},"finish_reason":"tool_calls"}`),
		sse("r2", `{"index":0,"delta":{"role":"assistant","content":"Answer without memory."},"finish_reason":"stop"}`),
	)
	_ = e.st.Close() // the tools now fail with unavailable
	clientBody := streamReq("", streamUser)
	code, body := e.chat(clientBody)
	got := parseStream(t, body)
	got.wellFormed(t)
	if code != 200 || got.text() != "Let me look. Answer without memory." {
		t.Errorf("client got %d %q", code, got.text())
	}
	if sent := e.up.requests(); len(sent) != 2 || string(sent[1].body) != clientBody {
		t.Errorf("fail-open request: %d sent, last %s", len(sent), sent[len(sent)-1].body)
	}
}

// TestStreamTurnIsolation: a streamed turn's memory calls do not see its
// own question either (§8.1.3), and the next turn does.
func TestStreamTurnIsolation(t *testing.T) {
	e := newEnv(t, defaultOpts())
	tool, followup := sseFile(t, "ollama", "stream-tool.sse"), sseFile(t, "ollama", "stream-followup.sse")
	e.up.push(flushed(e, tool), followup)
	if code, body := e.chat(streamReq("", streamUser), SessionHeader, "iso"); code != 200 {
		t.Fatalf("status %d: %s", code, body)
	}
	if got := toolResults(t, e.up.requests()[1]); strings.Contains(got, "did we pick") || !strings.Contains(got, `"hits":[]`) {
		t.Errorf("streamed turn sees its own question: %s", got)
	}
	e.up.push(flushed(e, tool), followup)
	if code, _ := e.chat(streamReq("", `{"role":"user","content":"Another price column question."}`), SessionHeader, "other"); code != 200 {
		t.Fatal(code)
	}
	if got := toolResults(t, e.up.requests()[3]); !strings.Contains(got, "did we pick") || strings.Contains(got, "Another") {
		t.Errorf("next turn: %s", got)
	}
}

// toolCallSSE is a stream whose one chunk holds whole tool calls.
func toolCallSSE(id string, cs ...call) func() (int, string) {
	var list []string
	for i, c := range cs {
		list = append(list, fmt.Sprintf(`{"index":%d,"id":%q,"type":"function","function":{"name":%q,"arguments":%q}}`, i, c.id, c.name, c.args))
	}
	return sse(id,
		`{"index":0,"delta":{"tool_calls":[`+strings.Join(list, ",")+`]},"finish_reason":null}`,
		`{"index":0,"delta":{},"finish_reason":"tool_calls"}`)
}

func TestStreamLateMemoryCalls(t *testing.T) {
	weather := `{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}`
	tests := []struct {
		name, tools string
		last        []func() (int, string)
		wantText    string
		wantCalls   []string // tool call ids the client receives
		wantFinish  string
	}{
		{"answered after one refusal", "",
			[]func() (int, string){toolCallSSE("r3", call{"m3", "memory_read", `{"event_ids":["x"]}`}),
				sse("r4", `{"index":0,"delta":{"content":"Not found."},"finish_reason":null}`, `{"index":0,"delta":{},"finish_reason":"stop"}`)},
			"Not found.", nil, "stop"},
		{"dropped when the model keeps calling", "",
			[]func() (int, string){toolCallSSE("r3", call{"m3", "memory_read", `{"event_ids":["x"]}`}),
				toolCallSSE("r4", call{"m4", "memory_describe", `{}`})},
			"", nil, "stop"},
		{"dropped from a mixed round, client call kept", weather,
			[]func() (int, string){toolCallSSE("r3", call{"m3", "memory_read", `{"event_ids":["x"]}`}),
				toolCallSSE("r4", call{"m4", "memory_query", `{"sql":"SELECT 1"}`}, call{"c1", "get_weather", `{}`})},
			"", []string{"c1"}, "tool_calls"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := defaultOpts()
			opts.Budget = tools.Limits{Calls: 1, ResultTokens: 12000, Wall: 10 * time.Second}
			e := newEnv(t, opts)
			e.up.push(
				toolCallSSE("r1", call{"m1", "memory_search", `{"query":"price"}`}),
				toolCallSSE("r2", call{"m2", "memory_search", `{"query":"column"}`}), // budget_exhausted
			)
			e.up.push(tt.last...)
			extra := ""
			if tt.tools != "" {
				extra = `"tools":[` + tt.tools + `],`
			}
			code, body := e.chat(streamReq(extra, streamUser))
			if code != 200 {
				t.Fatalf("status %d: %s", code, body)
			}
			got := parseStream(t, body)
			got.wellFormed(t)
			if got.text() != tt.wantText {
				t.Errorf("text %q, want %q", got.text(), tt.wantText)
			}
			var ids []string
			for _, c := range got.toolCalls() {
				ids = append(ids, c.(map[string]any)["id"].(string))
			}
			if strings.Join(ids, ",") != strings.Join(tt.wantCalls, ",") {
				t.Errorf("client got calls %v, want %v", ids, tt.wantCalls)
			}
			if f := got.finishes(); len(f) != 1 || f[0] != tt.wantFinish {
				t.Errorf("finish %v, want %s", f, tt.wantFinish)
			}
			msgs := sentMessages(t, e.up.requests()[3])
			if c, _ := msgs[len(msgs)-1]["content"].(string); !strings.Contains(c, "off for the rest of this turn") {
				t.Errorf("late call answered %q", c)
			}
			if pub := publicMemoryCalls(e.events()); len(pub) != 0 {
				t.Errorf("memory calls recorded as public: %v", pub)
			}
		})
	}
}
