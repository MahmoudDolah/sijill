package proxy

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MahmoudDolah/sijill/internal/sqlguard"
	"github.com/MahmoudDolah/sijill/internal/store"
	"github.com/MahmoudDolah/sijill/internal/tools"
)

// upstream is a fake model server. It answers from a script, in order,
// and keeps every request it got.
type upstream struct {
	t      *testing.T
	mu     sync.Mutex
	script []func() (int, string)
	reqs   []recorded
	srv    *httptest.Server
}

type recorded struct {
	path   string
	header http.Header
	body   []byte
}

func newUpstream(t *testing.T) *upstream {
	u := &upstream{t: t}
	u.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		u.mu.Lock()
		u.reqs = append(u.reqs, recorded{path: r.URL.Path, header: r.Header.Clone(), body: body})
		var next func() (int, string)
		if len(u.script) > 0 {
			next, u.script = u.script[0], u.script[1:]
		}
		u.mu.Unlock()
		if next == nil {
			http.Error(w, "fake upstream: script exhausted", http.StatusTeapot)
			return
		}
		status, out := next()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasPrefix(out, "data:") {
			w.Header().Set("Content-Type", "text/event-stream")
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, out)
	}))
	t.Cleanup(u.srv.Close)
	return u
}

func (u *upstream) push(fs ...func() (int, string)) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.script = append(u.script, fs...)
}

func (u *upstream) requests() []recorded {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]recorded(nil), u.reqs...)
}

// fixture loads a recorded Ollama response from testdata.
func fixture(t *testing.T, name string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("../../testdata/proxy/ollama", name))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// answer replies with text, in the shape of the recorded plain response.
func answer(t *testing.T, content string) func() (int, string) {
	return func() (int, string) {
		m := fixture(t, "plain.json")
		m["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["content"] = content
		return 200, string(mustJSON(m))
	}
}

type call struct{ id, name, args string }

// calls answers with tool calls, in the shape of the recorded tool response.
func calls(t *testing.T, cs ...call) func() (int, string) {
	return func() (int, string) {
		m := fixture(t, "tool.json")
		var list []any
		for i, c := range cs {
			list = append(list, map[string]any{"id": c.id, "index": i, "type": "function",
				"function": map[string]any{"name": c.name, "arguments": c.args}})
		}
		m["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["tool_calls"] = list
		return 200, string(mustJSON(m))
	}
}

type env struct {
	t      *testing.T
	up     *upstream
	st     *store.Store
	tl     *tools.Tools
	srv    *Server
	front  *httptest.Server
	path   string
	logBuf *syncBuffer
	header http.Header // the last chat response's headers
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func defaultOpts() Options {
	return Options{InjectTools: true, InjectL0: true, L0MaxTokens: 800, Budget: tools.DefaultLimits(), QueueSize: 64}
}

func newEnv(t *testing.T, opts Options) *env {
	t.Helper()
	e := &env{t: t, up: newUpstream(t), path: filepath.Join(t.TempDir(), "sijill.db"), logBuf: &syncBuffer{}}
	e.start(opts)
	return e
}

func (e *env) start(opts Options) {
	t := e.t
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(e.logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	st, err := store.Open(ctx, e.path, store.Options{Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	g, err := sqlguard.Open(ctx, e.path, sqlguard.Options{})
	if err != nil {
		t.Fatal(err)
	}
	tl, err := tools.New(st, g, tools.Options{Logger: log})
	if err != nil {
		t.Fatal(err)
	}
	opts.Upstream, opts.Logger = e.up.srv.URL+"/v1", log
	srv, err := New(ctx, st, tl, opts)
	if err != nil {
		t.Fatal(err)
	}
	e.st, e.tl, e.srv = st, tl, srv
	e.front = httptest.NewServer(srv.Handler())
	t.Cleanup(func() { e.stop() })
}

func (e *env) stop() {
	if e.front == nil {
		return
	}
	e.front.Close()
	_ = e.srv.Close(context.Background())
	_ = e.st.Close()
	e.front = nil
}

// chat posts a chat request and returns status and body.
func (e *env) chat(body string, headers ...string) (int, string) {
	e.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.front.URL+"/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	e.header = resp.Header
	if err := e.srv.Flush(context.Background()); err != nil {
		e.t.Fatal(err)
	}
	return resp.StatusCode, string(out)
}

type row struct {
	session, actor, kind, name, content string
	internal                            bool
	attrs                               map[string]any
	parent                              string
	id                                  string
}

// events returns every stored event in log order.
func (e *env) events() []row {
	e.t.Helper()
	var out []row
	// The raw table, since the store's readers hide internal events.
	db := openRaw(e.t, e.path)
	rows, err := db.Query(`SELECT event_id, session_id, actor, kind, coalesce(name,''), coalesce(content,''), internal,
		coalesce(attrs,'{}'), coalesce(parent_id,'') FROM events ORDER BY id`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var r row
		var attrs string
		if err := rows.Scan(&r.id, &r.session, &r.actor, &r.kind, &r.name, &r.content, &r.internal, &attrs, &r.parent); err != nil {
			e.t.Fatal(err)
		}
		_ = json.Unmarshal([]byte(attrs), &r.attrs)
		out = append(out, r)
	}
	return out
}

func kinds(rows []row) string {
	var out []string
	for _, r := range rows {
		s := r.actor + "/" + r.kind
		if r.internal {
			s += "*"
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

// sentTools returns the tool names in an upstream request.
func sentTools(t *testing.T, r recorded) []string {
	t.Helper()
	var body map[string]json.RawMessage
	if err := json.Unmarshal(r.body, &body); err != nil {
		t.Fatal(err)
	}
	return toolNames(body["tools"])
}

func sentMessages(t *testing.T, r recorded) []map[string]any {
	t.Helper()
	var body struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(r.body, &body); err != nil {
		t.Fatal(err)
	}
	return body.Messages
}

const (
	sys   = `{"role":"system","content":"You are terse."}`
	user1 = `{"role":"user","content":"Which price column is current?"}`
	ansA  = `{"role":"assistant","content":"prc_v2."}`
	user2 = `{"role":"user","content":"And the old one?"}`
	ansB  = `{"role":"assistant","content":"prc_usd."}`
)

func req(msgs ...string) string {
	return `{"model":"qwen3.5:latest","messages":[` + strings.Join(msgs, ",") + `]}`
}

func TestMultiTurnSession(t *testing.T) {
	e := newEnv(t, defaultOpts())
	e.up.push(answer(t, "prc_v2."), answer(t, "prc_usd."))

	if code, body := e.chat(req(sys, user1)); code != 200 || !strings.Contains(body, "prc_v2.") {
		t.Fatalf("turn 1: %d %s", code, body)
	}
	if code, _ := e.chat(req(sys, user1, ansA, user2)); code != 200 {
		t.Fatalf("turn 2: %d", code)
	}
	evs := e.events()
	if got := kinds(evs); got != "harness/session_start system/message user/message assistant/message user/message assistant/message" {
		t.Fatalf("events: %s", got)
	}
	for _, r := range evs[1:] {
		if r.session != evs[0].session {
			t.Errorf("event in session %s, want %s", r.session, evs[0].session)
		}
	}
	if !strings.HasPrefix(evs[0].session, "proxy:") {
		t.Errorf("session id %q", evs[0].session)
	}

	// Memory tools and the L0 note went upstream, appended to the client's system message.
	sent := e.up.requests()
	if got := strings.Join(sentTools(t, sent[0]), ","); got != "memory_describe,memory_search,memory_read,memory_query" {
		t.Errorf("tools sent: %s", got)
	}
	msgs := sentMessages(t, sent[0])
	if c := msgs[0]["content"].(string); len(msgs) != 2 || !strings.HasPrefix(c, "You are terse.\n\n<sijill_memory>") ||
		!strings.HasSuffix(c, "</sijill_memory>") {
		t.Errorf("system message sent: %q", c)
	}

	// After a restart the chain is reloaded: turn 3 continues the same session.
	e.stop()
	e.start(defaultOpts())
	e.up.push(answer(t, "Yes."))
	e.chat(req(sys, user1, ansA, user2, ansB, `{"role":"user","content":"Sure?"}`))
	evs = e.events()
	if len(evs) != 8 || evs[7].session != evs[0].session || evs[6].content != "Sure?" {
		t.Errorf("after restart: %s (sessions %s / %s)", kinds(evs), evs[0].session, evs[len(evs)-1].session)
	}
}

func TestDivergence(t *testing.T) {
	e := newEnv(t, defaultOpts())
	e.up.push(answer(t, "prc_v2."), answer(t, "prc_usd."), answer(t, "Edited."))
	e.chat(req(sys, user1))
	e.chat(req(sys, user1, ansA, user2))
	// The client edits its last question: the chain matches 3 messages of the 5 stored.
	e.chat(req(sys, user1, ansA, `{"role":"user","content":"Edited question"}`))
	evs := e.events()
	tail := evs[6:]
	if got := kinds(tail); got != "harness/compaction_marker user/message assistant/message" {
		t.Fatalf("after divergence: %s", got)
	}
	if tail[1].attrs["sijill.replayed"] != true || tail[1].content != "Edited question" {
		t.Errorf("replayed message %+v", tail[1])
	}
	var payload string
	db := openRaw(t, e.path)
	if err := db.QueryRow(`SELECT payload FROM events WHERE kind = 'compaction_marker'`).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if payload != `{"dropped_count":2,"kept_prefix_len":3}` {
		t.Errorf("marker payload %s", payload)
	}
	if n := e.srv.Stats().Divergences; n != 1 {
		t.Errorf("divergences = %d, want 1", n)
	}
}

func TestSessionHeaderAndNewConversations(t *testing.T) {
	e := newEnv(t, defaultOpts())
	e.up.push(answer(t, "a"), answer(t, "b"), answer(t, "c"))
	e.chat(req(user1), SessionHeader, "my-session")
	e.chat(req(`{"role":"user","content":"Unrelated"}`))
	e.chat(req(user1, `{"role":"assistant","content":"a"}`, user2), SessionHeader, "my-session")
	evs := e.events()
	sessions := map[string]int{}
	for _, r := range evs {
		sessions[r.session]++
	}
	if sessions["my-session"] != 5 || len(sessions) != 2 {
		t.Errorf("sessions %v: %s", sessions, kinds(evs))
	}
	for _, r := range e.up.requests() {
		if r.header.Get(SessionHeader) != "" {
			t.Error("session header forwarded upstream")
		}
	}
}

func TestClientToolResultsLinked(t *testing.T) {
	e := newEnv(t, defaultOpts())
	weather := `{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}`
	e.up.push(calls(t, call{"c1", "get_weather", `{"city":"Oslo"}`}), answer(t, "Cold."))
	code, body := e.chat(`{"model":"m","tools":[` + weather + `],"messages":[` + user1 + `]}`)
	if code != 200 || !strings.Contains(body, "get_weather") {
		t.Fatalf("client call not returned: %d %s", code, body)
	}
	assistant := `{"role":"assistant","content":"","tool_calls":[{"id":"c1","index":0,"type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"Oslo\"}"}}]}`
	e.chat(`{"model":"m","tools":[` + weather + `],"messages":[` + user1 + `,` + assistant + `,{"role":"tool","tool_call_id":"c1","content":"-3C"}]}`)
	evs := e.events()
	if got := kinds(evs); got != "harness/session_start user/message assistant/tool_call tool/tool_result assistant/message" {
		t.Fatalf("events: %s", got)
	}
	if evs[3].parent != evs[2].id || evs[3].name != "get_weather" || evs[3].content != "-3C" {
		t.Errorf("tool result %+v, call id %s", evs[3], evs[2].id)
	}
}

// A client that parses the tool arguments it got and re-serializes them
// (other key order, spacing, number form) still continues its session
// without a divergence (§8.1.2). Before, every turn of such a client
// replayed its history, so the log grew quadratically (review M2).
func TestReencodedToolArguments(t *testing.T) {
	e := newEnv(t, defaultOpts())
	weather := `{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}`
	e.up.push(calls(t, call{"c1", "get_weather", `{"city":"Oslo","days":2.0}`}), answer(t, "Cold."))
	e.chat(`{"model":"m","tools":[` + weather + `],"messages":[` + user1 + `]}`)
	reencoded := `{"role":"assistant","content":"","tool_calls":[{"id":"c1","type":"function","function":{"name":"get_weather","arguments":"{ \"days\": 2, \"city\": \"Oslo\" }"}}]}`
	e.chat(`{"model":"m","tools":[` + weather + `],"messages":[` + user1 + `,` + reencoded + `,{"role":"tool","tool_call_id":"c1","content":"-3C"}]}`)
	if got := kinds(e.events()); got != "harness/session_start user/message assistant/tool_call tool/tool_result assistant/message" {
		t.Errorf("events: %s", got)
	}
	if n := e.srv.Stats().Divergences; n != 0 {
		t.Errorf("divergences = %d, want 0", n)
	}
}

func TestCanonicalArgs(t *testing.T) {
	tests := []struct{ a, b string }{
		{`{"a":1,"b":"x"}`, ` { "b" : "x", "a" : 1.0 } `},
		{`{"q":"caf\u00e9"}`, `{"q":"café"}`},
		{`[1, {"z":null,"y":true}]`, `[1,{"y":true,"z":null}]`},
		{`not json `, `not json`},
	}
	for _, tt := range tests {
		if ca, cb := canonicalArgs(tt.a), canonicalArgs(tt.b); ca != cb {
			t.Errorf("canonicalArgs(%q) = %q, canonicalArgs(%q) = %q; want equal", tt.a, ca, tt.b, cb)
		}
	}
	if canonicalArgs(`{"a":1}`) == canonicalArgs(`{"a":2}`) {
		t.Error("different arguments canonicalize alike")
	}
}

func TestToolInjectionRules(t *testing.T) {
	tests := []struct {
		name, extra string
		want        string
	}{
		{"tool_choice none", `"tool_choice":"none",`, ""},
		{"forced function", `"tools":[{"type":"function","function":{"name":"f"}}],"tool_choice":{"type":"function","function":{"name":"f"}},`, "f"},
		{"collision", `"tools":[{"type":"function","function":{"name":"memory_search"}}],`, "memory_search"},
		{"auto", `"tool_choice":"auto",`, "memory_describe,memory_search,memory_read,memory_query"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, defaultOpts())
			e.up.push(answer(t, "ok"))
			e.chat(`{"model":"m",` + tt.extra + `"messages":[` + user1 + `]}`)
			r := e.up.requests()[0]
			if got := strings.Join(sentTools(t, r), ","); got != tt.want {
				t.Errorf("tools sent %q, want %q", got, tt.want)
			}
			// No tools and no facts: no L0 block at all.
			if tt.want != "memory_describe,memory_search,memory_read,memory_query" && strings.Contains(string(r.body), "sijill_memory") {
				t.Errorf("L0 note sent without memory tools")
			}
		})
	}
	t.Run("collision is logged", func(t *testing.T) {
		e := newEnv(t, defaultOpts())
		e.up.push(answer(t, "ok"))
		e.chat(`{"model":"m","tools":[{"type":"function","function":{"name":"memory_query"}}],"messages":[` + user1 + `]}`)
		if !strings.Contains(e.logBuf.String(), "client tool shadows a memory tool") {
			t.Error("no warning logged")
		}
	})
}

func TestL0Facts(t *testing.T) {
	e := newEnv(t, defaultOpts())
	db := openRaw(t, e.path)
	if _, err := db.Exec(`INSERT INTO l0_facts (generation, key, value, source_event_ids, as_of_event_id, stale, updated_at) VALUES
		((SELECT active_generation FROM projection_state WHERE projection = 'l0_facts'), 'project.current', 'sijill', '[]', 'x', 0, 't'),
		((SELECT active_generation FROM projection_state WHERE projection = 'l0_facts'), 'a.old', 'stale value', '[]', 'x', 1, 't')`); err != nil {
		t.Fatal(err)
	}
	e.up.push(answer(t, "ok"))
	e.chat(req(user1)) // no system message: one is inserted
	msgs := sentMessages(t, e.up.requests()[0])
	c, _ := msgs[0]["content"].(string)
	if msgs[0]["role"] != "system" || !strings.Contains(c, "- project.current: sijill\n- a.old: stale value (may be outdated)") {
		t.Errorf("first message %v", msgs[0])
	}
	if !strings.Contains(c, "memory_") {
		t.Error("tools note missing")
	}
}

func TestMemoryLoop(t *testing.T) {
	e := newEnv(t, defaultOpts())
	e.up.push(answer(t, "prc_v2."))
	e.chat(req(sys, user1)) // something to find
	if got := e.header.Get("X-Sijill-Memory-Calls"); got != "0" {
		t.Errorf("memory calls header %q on a turn without calls", got)
	}

	e.up.push(
		calls(t, call{"m1", "memory_search", `{"query":"price column"}`}),
		answer(t, "Earlier we chose prc_v2."),
	)
	code, body := e.chat(req(`{"role":"user","content":"What did we decide about prices?"}`))
	if code != 200 || !strings.Contains(body, "Earlier we chose prc_v2.") || strings.Contains(body, "memory_search") {
		t.Fatalf("client got %d %s", code, body)
	}
	// Usage is summed over both rounds (tool.json 316 + plain.json 19 tokens),
	// and the headers report the call and the result tokens it was charged.
	var got struct {
		Usage struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			TotalTokens      int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if u := got.Usage; u.PromptTokens != 286+17 || u.CompletionTokens != 30+2 || u.TotalTokens != 316+19 {
		t.Errorf("usage %+v, want sums over both rounds", u)
	}
	if c := e.header.Get("X-Sijill-Memory-Calls"); c != "1" {
		t.Errorf("memory calls header %q, want 1", c)
	}
	if n, err := strconv.Atoi(e.header.Get("X-Sijill-Memory-Result-Tokens")); err != nil || n <= 0 {
		t.Errorf("memory result tokens header %q", e.header.Get("X-Sijill-Memory-Result-Tokens"))
	}
	sent := e.up.requests()
	second := sentMessages(t, sent[2])
	if n := len(second); n < 3 || second[n-2]["role"] != "assistant" || second[n-1]["role"] != "tool" ||
		!strings.Contains(second[n-1]["content"].(string), "«price»") {
		t.Fatalf("loop request messages: %v", second[max(0, len(second)-2):])
	}
	evs := e.events()
	tail := evs[len(evs)-4:]
	if got := kinds(tail); got != "user/message assistant/tool_call* tool/tool_result* assistant/message" {
		t.Fatalf("events: %s", got)
	}
	if tail[2].parent != tail[1].id || tail[2].name != "memory_search" {
		t.Errorf("internal result %+v", tail[2])
	}
	// Internal events stay out of the public view.
	g, _ := sqlguard.Open(context.Background(), e.path, sqlguard.Options{})
	defer g.Close()
	res, err := g.Query(context.Background(), `SELECT count(*) FROM v_events WHERE kind IN ('tool_call','tool_result')`, nil, 0)
	if err != nil || res.Rows[0][0] != int64(0) {
		t.Errorf("v_events shows internal events: %v %v", res.Rows, err)
	}
}

func TestMixedCallsAndBudget(t *testing.T) {
	opts := defaultOpts()
	opts.Budget = tools.Limits{Calls: 2, ResultTokens: 12000, Wall: 10 * time.Second}
	e := newEnv(t, opts)
	weather := `{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}`
	e.up.push(
		calls(t, call{"m1", "memory_describe", `{}`}, call{"c1", "get_weather", `{"city":"Oslo"}`}),
		calls(t, call{"m2", "memory_search", `{"query":"x"}`}),
		calls(t, call{"m3", "memory_search", `{"query":"y"}`}), // over budget
		calls(t, call{"c2", "get_weather", `{"city":"Oslo"}`}),
	)
	code, body := e.chat(`{"model":"m","tools":[` + weather + `],"messages":[` + user1 + `]}`)
	if code != 200 || !strings.Contains(body, `"c2"`) {
		t.Fatalf("client got %d %s", code, body)
	}
	sent := e.up.requests()
	if len(sent) != 4 {
		t.Fatalf("%d upstream requests, want 4", len(sent))
	}
	// The mixed response's client call is not sent back; only the memory call is.
	afterMixed := sentMessages(t, sent[1])
	a := afterMixed[len(afterMixed)-2]
	if tc := a["tool_calls"].([]any); len(tc) != 1 || tc[0].(map[string]any)["id"] != "m1" {
		t.Errorf("assistant turn sent back: %v", a)
	}
	// The third call hit the budget; the last request has no memory tools.
	last := sentMessages(t, sent[3])
	if c := last[len(last)-1]["content"].(string); !strings.Contains(c, "budget_exhausted") {
		t.Errorf("third result %q", c)
	}
	if got := strings.Join(sentTools(t, sent[3]), ","); got != "get_weather" {
		t.Errorf("tools in the final request: %s", got)
	}
}

func TestFailOpen(t *testing.T) {
	e := newEnv(t, defaultOpts())
	_ = e.st.Close() // the store goes away under a running proxy
	e.up.push(answer(t, "still here"))
	clientBody := req(sys, user1)
	code, body := e.chat(clientBody)
	if code != 200 || !strings.Contains(body, "still here") {
		t.Fatalf("client got %d %s", code, body)
	}
	if sent := e.up.requests(); string(sent[0].body) != clientBody {
		t.Errorf("upstream got a modified request: %s", sent[0].body)
	}
}

func TestPassThrough(t *testing.T) {
	e := newEnv(t, defaultOpts())
	e.up.push(func() (int, string) { return 200, `{"object":"list","data":[{"id":"qwen3.5:latest"}]}` })
	resp, err := http.Get(e.front.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), "qwen3.5") || e.up.requests()[0].path != "/v1/models" {
		t.Errorf("models: %d %s", resp.StatusCode, b)
	}

	// Several streamed choices pass through byte for byte, unrecorded.
	e.up.push(func() (int, string) { return 200, "data: [DONE]\n\n" })
	streamed := `{"model":"m","stream":true,"n":2,"messages":[` + user1 + `]}`
	e.chat(streamed)
	if got := string(e.up.requests()[1].body); got != streamed {
		t.Errorf("stream request changed: %s", got)
	}

	// Upstream errors reach the client unchanged.
	e.up.push(func() (int, string) { return 400, `{"error":{"message":"bad model"}}` })
	if code, body := e.chat(req(user1)); code != 400 || body != `{"error":{"message":"bad model"}}` {
		t.Errorf("upstream error: %d %s", code, body)
	}
	if n := len(e.events()); n != 2 { // the failed turn's request is recorded; streaming is not
		t.Errorf("%d events: %s", n, kinds(e.events()))
	}
}

func TestAuthorizationNeverRecorded(t *testing.T) {
	e := newEnv(t, defaultOpts())
	const token = "Bearer sk-test-0123456789abcdefABCDEF"
	e.up.push(calls(t, call{"m1", "memory_describe", `{}`}), answer(t, "ok"))
	e.chat(req(user1), "Authorization", token)
	for _, r := range e.up.requests() {
		if r.header.Get("Authorization") != token {
			t.Errorf("upstream got Authorization %q", r.header.Get("Authorization"))
		}
	}
	e.stop()
	for _, f := range []string{e.path, e.path + "-wal"} {
		if b, err := os.ReadFile(f); err == nil && bytes.Contains(b, []byte("sk-test-0123456789")) {
			t.Errorf("%s contains the token", filepath.Base(f))
		}
	}
	if strings.Contains(e.logBuf.String(), "sk-test") {
		t.Error("log contains the token")
	}
}

// openRaw opens the store file directly, bypassing the store's views.
func openRaw(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// flushed writes everything queued so far before answering, so a memory
// tool run on the answer sees all the recording the proxy has released.
func flushed(e *env, f func() (int, string)) func() (int, string) {
	return func() (int, string) {
		if err := e.srv.Flush(context.Background()); err != nil {
			e.t.Error(err)
		}
		return f()
	}
}

// toolResults returns the memory tool results sent upstream in a request.
func toolResults(t *testing.T, r recorded) string {
	t.Helper()
	var out []string
	for _, m := range sentMessages(t, r) {
		if m["role"] == "tool" {
			out = append(out, m["content"].(string))
		}
	}
	return strings.Join(out, "\n")
}

// TestTurnIsolation checks that memory tools never return the turn being
// answered (§8.1.3): not its user message, not its system prompt, not its
// own memory calls. The same events are visible to the next turn.
func TestTurnIsolation(t *testing.T) {
	const (
		sysQ  = `{"role":"system","content":"Answer about the ferry schedule. Persona marker quokka."}`
		turn1 = `{"role":"user","content":"When does the zanzibar ferry leave?"}`
		ans1  = `{"role":"assistant","content":"At nine."}`
		turn2 = `{"role":"user","content":"And the zanzibar ticket price?"}`
	)
	for _, tt := range []struct {
		name, tool, args string
	}{
		{"search", tools.Search, `{"query":"zanzibar OR quokka"}`},
		{"search session", tools.Search, `{"query":"zanzibar","session_id":"iso"}`},
		{"query v_events", tools.Query, `{"sql":"SELECT actor, content FROM v_events WHERE content LIKE '%zanzibar%' OR content LIKE '%quokka%'"}`},
		{"query v_sessions", tools.Query, `{"sql":"SELECT session_id, event_count, last_event_at FROM v_sessions WHERE session_id = 'iso'"}`},
		{"read window", tools.Read, `{"session_id":"iso"}`},
		{"describe", tools.Describe, `{"include":["store","sessions"]}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newEnv(t, defaultOpts())
			hdr := []string{SessionHeader, "iso"}

			// Turn 1: the session is new, so nothing of it may be seen.
			e.up.push(flushed(e, calls(t, call{"c1", tt.tool, tt.args})), answer(t, "At nine."))
			if code, body := e.chat(req(sysQ, turn1), hdr...); code != 200 {
				t.Fatalf("turn 1: %d %s", code, body)
			}
			got := toolResults(t, e.up.requests()[1])
			for _, leak := range []string{"ferry leave", "marker quokka"} {
				if strings.Contains(got, leak) {
					t.Errorf("turn 1 result shows the current turn (%q): %s", leak, got)
				}
			}
			if tt.name == "query v_sessions" && !strings.Contains(got, `"rows":[]`) {
				t.Errorf("turn 1 sees its own session: %s", got)
			}
			if tt.name == "describe" && !strings.Contains(got, `"event_count":0`) {
				t.Errorf("turn 1 store stats count its own events: %s", got)
			}
			if tt.name == "search session" && !strings.Contains(got, `"not_found"`) {
				t.Errorf("turn 1 session should not exist yet: %s", got)
			}

			// Turn 2: turn 1 is in the past and visible; turn 2's own message is not.
			e.up.push(flushed(e, calls(t, call{"c2", tt.tool, tt.args})), answer(t, "Ten shillings."))
			if code, body := e.chat(req(sysQ, turn1, ans1, turn2), hdr...); code != 200 {
				t.Fatalf("turn 2: %d %s", code, body)
			}
			got = toolResults(t, e.up.requests()[3])
			if strings.Contains(got, "ticket price") {
				t.Errorf("turn 2 result shows its own question: %s", got)
			}
			want := map[string]string{
				"search": "ferry", "search session": "ferry", "query v_events": "ferry leave",
				"query v_sessions": `"iso",`, "read window": "ferry leave", "describe": "iso",
			}[tt.name]
			if !strings.Contains(got, want) {
				t.Errorf("turn 2 result misses turn 1 (%q): %s", want, got)
			}

			// Everything was recorded, in order, once the turns ended.
			if k := kinds(e.events()); k != "harness/session_start system/message user/message assistant/tool_call* tool/tool_result* assistant/message "+
				"user/message assistant/tool_call* tool/tool_result* assistant/message" {
				t.Errorf("events: %s", k)
			}
		})
	}
}

// llama.cpp answers HTTP 500 when it cannot parse the model's tool-call
// JSON. In a follow-up round that error reaches the client unchanged
// (§8.1.8), the turn records its request and internal calls but no
// response, and the client's retry records nothing twice.
func TestUpstreamErrorInFollowUpRound(t *testing.T) {
	e := newEnv(t, defaultOpts())
	parseErr := `{"error":{"code":500,"message":"Failed to parse tool call arguments as JSON","type":"server_error"}}`
	e.up.push(
		calls(t, call{"m1", "memory_search", `{"query":"price"}`}),
		func() (int, string) { return 500, parseErr },
	)
	code, body := e.chat(req(sys, user1))
	if code != 500 || body != parseErr {
		t.Fatalf("client got %d %s, want the upstream 500 unchanged", code, body)
	}
	if got := kinds(e.events()); got != "harness/session_start system/message user/message assistant/tool_call* tool/tool_result*" {
		t.Fatalf("events after the failed turn: %s", got)
	}

	e.up.push(answer(t, "prc_v2."))
	if code, _ := e.chat(req(sys, user1)); code != 200 {
		t.Fatalf("retry: %d", code)
	}
	if got := kinds(e.events()); got != "harness/session_start system/message user/message assistant/tool_call* tool/tool_result* assistant/message" {
		t.Errorf("events after the retry: %s", got)
	}
}

// publicMemoryCalls lists memory tool calls recorded as public events: a
// memory call must never be recorded as the client's (§8.1.6 rule 5).
func publicMemoryCalls(rows []row) []string {
	var out []string
	for _, r := range rows {
		if r.kind == "tool_call" && !r.internal && strings.HasPrefix(r.name, "memory_") {
			out = append(out, r.name)
		}
	}
	return out
}

func TestLateMemoryCalls(t *testing.T) {
	weather := `{"type":"function","function":{"name":"get_weather","parameters":{"type":"object"}}}`
	tests := []struct {
		name       string
		tools      string // the client's own tools
		last       []func(*testing.T) func() (int, string)
		wantBody   []string // in the client's body
		notBody    []string
		wantFinish string
		wantCalls  string // X-Sijill-Memory-Calls
		wantReqs   int
	}{
		{
			name: "answered after one refusal",
			last: []func(*testing.T) func() (int, string){
				func(t *testing.T) func() (int, string) {
					return calls(t, call{"m3", "memory_read", `{"event_ids":["x"]}`})
				},
				func(t *testing.T) func() (int, string) { return answer(t, "I could not find it.") },
			},
			wantBody: []string{"I could not find it."}, notBody: []string{"memory_read"},
			wantFinish: "stop", wantCalls: "3", wantReqs: 4,
		},
		{
			name: "dropped when the model keeps calling",
			last: []func(*testing.T) func() (int, string){
				func(t *testing.T) func() (int, string) {
					return calls(t, call{"m3", "memory_read", `{"event_ids":["x"]}`})
				},
				func(t *testing.T) func() (int, string) { return calls(t, call{"m4", "memory_describe", `{}`}) },
			},
			notBody:    []string{"memory_", "tool_calls\":"},
			wantFinish: "stop", wantCalls: "3", wantReqs: 4,
		},
		{
			name:  "dropped from a mixed response, client call kept",
			tools: weather,
			last: []func(*testing.T) func() (int, string){
				func(t *testing.T) func() (int, string) {
					return calls(t, call{"m3", "memory_read", `{"event_ids":["x"]}`})
				},
				func(t *testing.T) func() (int, string) {
					return calls(t, call{"m4", "memory_query", `{"sql":"SELECT 1"}`}, call{"c1", "get_weather", `{}`})
				},
			},
			wantBody: []string{`"c1"`, "get_weather"}, notBody: []string{"memory_"},
			wantFinish: "tool_calls", wantCalls: "3", wantReqs: 4,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := defaultOpts()
			opts.Budget = tools.Limits{Calls: 1, ResultTokens: 12000, Wall: 10 * time.Second}
			e := newEnv(t, opts)
			e.up.push(
				calls(t, call{"m1", "memory_search", `{"query":"price"}`}),
				calls(t, call{"m2", "memory_search", `{"query":"column"}`}), // budget_exhausted: tools withdrawn
			)
			for _, f := range tt.last {
				e.up.push(f(t))
			}
			extra := ""
			if tt.tools != "" {
				extra = `"tools":[` + tt.tools + `],`
			}
			code, body := e.chat(`{"model":"m",` + extra + `"messages":[` + user1 + `]}`)
			if code != 200 {
				t.Fatalf("status %d: %s", code, body)
			}
			for _, s := range tt.wantBody {
				if !strings.Contains(body, s) {
					t.Errorf("body lacks %s: %s", s, body)
				}
			}
			for _, s := range tt.notBody {
				if strings.Contains(body, s) {
					t.Errorf("body has %s: %s", s, body)
				}
			}
			var resp chatResponse
			if err := json.Unmarshal([]byte(body), &resp); err != nil || len(resp.Choices) != 1 ||
				resp.Choices[0].FinishReason == nil || *resp.Choices[0].FinishReason != tt.wantFinish {
				t.Errorf("finish_reason in %s, want %s", body, tt.wantFinish)
			}
			if got := e.header.Get("X-Sijill-Memory-Calls"); got != tt.wantCalls {
				t.Errorf("X-Sijill-Memory-Calls %s, want %s", got, tt.wantCalls)
			}
			sent := e.up.requests()
			if len(sent) != tt.wantReqs {
				t.Fatalf("%d upstream requests, want %d", len(sent), tt.wantReqs)
			}
			// The late call is refused without running, and the re-query has no memory tools.
			msgs := sentMessages(t, sent[3])
			if c, _ := msgs[len(msgs)-1]["content"].(string); !strings.Contains(c, "off for the rest of this turn") {
				t.Errorf("late call answered %q", c)
			}
			for _, name := range sentTools(t, sent[3]) {
				if strings.HasPrefix(name, "memory_") {
					t.Errorf("memory tool %s offered after withdrawal", name)
				}
			}
			if pub := publicMemoryCalls(e.events()); len(pub) != 0 {
				t.Errorf("memory calls recorded as public: %v", pub)
			}
		})
	}

	t.Run("client's own memory_search passes through", func(t *testing.T) {
		e := newEnv(t, defaultOpts())
		e.up.push(calls(t, call{"c1", "memory_search", `{"q":"x"}`}))
		_, body := e.chat(`{"model":"m","tools":[{"type":"function","function":{"name":"memory_search"}}],"messages":[` + user1 + `]}`)
		if !strings.Contains(body, `"c1"`) {
			t.Errorf("client's own call not returned: %s", body)
		}
	})
}
