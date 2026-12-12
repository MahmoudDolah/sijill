package proxy

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/MahmoudDolah/sijill/internal/store"
	"github.com/MahmoudDolah/sijill/internal/tools"
)

var validSession = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)

// turn is one chat request on its way through the proxy.
type turn struct {
	s        *Server
	r        *http.Request
	req      map[string]json.RawMessage
	body     []byte
	msgs     []message
	received time.Time

	session  string
	hashes   []string
	matched  int
	stored   int
	diverged bool
	isNew    bool

	held []job // the turn's recording, queued by commit when the turn ends (§8.1.3)
}

// hold keeps a recording job until the turn ends. Memory tools run during
// the turn must not see the turn's own events (§8.1.3, turn isolation), so
// nothing from the turn reaches the log before commit.
func (t *turn) hold(j job) { t.held = append(t.held, j) }

// commit queues the turn's held recording in order: request, internal
// memory calls, response. It runs once, however the turn ends (answered,
// failed open, upstream error or client gone), so the request is always
// recorded.
func (t *turn) commit() {
	for _, j := range t.held {
		t.s.rec.enqueue(j)
	}
	t.held = nil
}

// identify finds or creates the session (§8.1.2).
func (t *turn) identify() {
	t.hashes = chainHashes("", t.msgs)
	header := strings.TrimSpace(t.r.Header.Get(SessionHeader))
	if header != "" && !validSession.MatchString(header) {
		t.s.log.Warn("ignoring invalid session header", "header", SessionHeader)
		header = ""
	}
	m := t.s.chains.find(t.hashes, header, minMatch(t.msgs))
	switch {
	case header != "":
		t.session = header
		if !m.known { // a session the proxy has not seen may still exist in the store (imported, say)
			_, err := t.s.st.GetSession(t.r.Context(), header)
			t.isNew = errors.Is(err, store.ErrNotFound)
		}
	case m.session != "":
		t.session = m.session
	default:
		t.session = "proxy:" + ulid.Make().String() // ulid.Make is safe for concurrent use and monotonic per process
		t.isNew = true
	}
	t.matched, t.stored = m.matched, m.stored
	t.diverged = m.known && m.matched < m.stored
}

// recordRequest holds the request's new messages (§8.1.3): everything
// after the matched prefix, behind a compaction marker on divergence.
func (t *turn) recordRequest() {
	var evs []pendingEvent
	if t.isNew {
		evs = append(evs, sessionStartEvent(t.session, t.received))
	}
	o := eventOpts{session: t.session, ts: t.received}
	if t.diverged {
		evs = append(evs, compactionEvent(t.session, t.received, t.matched, t.stored-t.matched))
		o.attrs = map[string]any{"sijill.replayed": true}
	}
	for _, m := range t.msgs[t.matched:] {
		evs = append(evs, messageEvents(m, o)...)
	}
	newHashes := t.hashes[t.matched:]
	t.s.chains.set(t.session, t.matched, newHashes)
	t.hold(job{events: evs, chain: &chainWrite{session: t.session, from: t.matched, hashes: newHashes}})
}

// prepare decides on tool injection (§8.1.4) and returns the messages to
// send, with the L0 block added (§8.1.5). An error means the facts could
// not be read, and the turn fails open.
func (t *turn) prepare() ([]json.RawMessage, bool, error) {
	s := t.s
	inject, collision := false, ""
	if s.opts.InjectTools {
		inject, collision = injectDecision(t.req, s.memory)
		if collision != "" {
			s.log.Warn("client tool shadows a memory tool; memory tools not injected", "tool", collision)
		}
	}
	var rawMsgs []json.RawMessage
	_ = json.Unmarshal(t.req["messages"], &rawMsgs) // parsed once already
	if s.opts.InjectL0 {
		facts, err := s.st.Facts(t.r.Context(), 100)
		if err != nil {
			return nil, false, err
		}
		if block := l0Block(facts, s.opts.L0MaxTokens, inject); block != "" {
			rawMsgs = withSystemBlock(rawMsgs, t.msgs, block)
		}
	}
	return rawMsgs, inject, nil
}

// run sends the request upstream with memory, runs the tool loop, and
// answers the client (§8.1.4 to §8.1.6).
func (t *turn) run(w http.ResponseWriter) {
	s, ctx := t.s, t.r.Context()
	rawMsgs, inject, err := t.prepare()
	if err != nil {
		s.log.Error("reading facts failed; forwarding without memory", "err", err)
		s.forwardRaw(w, t.r, t.body)
		return
	}

	budget := tools.NewTurnBudget(s.opts.Budget)
	var usage usageSum
	toolsOn := inject
	maxRounds := s.opts.Budget.Calls + 2
	for round := 0; ; round++ {
		if round >= maxRounds {
			toolsOn = false // the model keeps calling: make it answer
		}
		rep, err := s.post(ctx, t.r, t.upstreamBody(rawMsgs, toolsOn))
		if err != nil {
			if ctx.Err() == nil {
				s.log.Error("upstream request failed", "err", err)
				http.Error(w, "upstream unreachable: "+err.Error(), http.StatusBadGateway)
			}
			return
		}
		var cr chatResponse
		if rep.status != http.StatusOK || json.Unmarshal(rep.body, &cr) != nil || len(cr.Choices) == 0 {
			writeResponse(w, rep) // upstream errors reach the client unchanged
			return
		}
		usage.add(cr.Usage)
		am, err := parseMessage(cr.Choices[0].Message)
		if err != nil {
			writeResponse(w, rep)
			return
		}

		var memCalls []toolCall
		if toolsOn {
			for _, c := range am.ToolCalls {
				if s.memory[c.Function.Name] {
					memCalls = append(memCalls, c)
				}
			}
		}
		if len(memCalls) == 0 {
			if round > 0 {
				rep.body = withUsage(rep.body, usage.total())
			}
			if inject {
				calls, tokens := budget.Used()
				w.Header().Set("X-Sijill-Memory-Calls", strconv.Itoa(calls))
				w.Header().Set("X-Sijill-Memory-Result-Tokens", strconv.Itoa(tokens))
			}
			writeResponse(w, rep)
			t.recordResponse(am, cr.Model)
			return
		}

		next, exhausted, err := t.runMemoryCalls(am, memCalls, cr.Model, budget, true)
		if errors.Is(err, errFailOpen) {
			s.log.Error("memory tool unavailable; forwarding without memory")
			s.forwardRaw(w, t.r, t.body)
			return
		}
		rawMsgs = append(rawMsgs, next...)
		if exhausted {
			toolsOn = false
		}
	}
}

// upstreamBody is the client's request with our messages and, when on, the
// memory tools added to its own.
func (t *turn) upstreamBody(msgs []json.RawMessage, toolsOn bool) []byte {
	out := make(map[string]json.RawMessage, len(t.req)+1)
	for k, v := range t.req {
		out[k] = v
	}
	out["messages"] = mustJSON(msgs)
	if toolsOn {
		var all []json.RawMessage
		_ = json.Unmarshal(t.req["tools"], &all)
		out["tools"] = mustJSON(append(all, t.s.toolDefs...))
	}
	return mustJSON(out)
}

// runMemoryCalls executes the memory calls of one response (§8.1.6) and
// returns the assistant and tool messages to append. The assistant message
// carries only the memory calls; client calls in a mixed response are
// dropped, and the model asks for them again after the re-query.
// recordText is false when streaming, where the round's text is recorded
// with the final message instead (§8.1.7 rule 6).
func (t *turn) runMemoryCalls(am message, calls []toolCall, model string, budget tools.Budget, recordText bool) ([]json.RawMessage, bool, error) {
	s, ctx := t.s, t.r.Context()
	now := s.opts.Now()
	o := eventOpts{session: t.session, ts: now, model: model, internal: true}

	recorded := message{Role: "assistant", ToolCalls: calls}
	if recordText {
		recorded.Content = am.Content
	}
	evs := messageEvents(recorded, o)
	content := am.Content
	if len(content) == 0 {
		content = json.RawMessage("null")
	}
	msgs := []json.RawMessage{mustJSON(map[string]any{"role": "assistant", "content": content, "tool_calls": calls})}

	exhausted := false
	for _, c := range calls {
		args := strings.TrimSpace(c.args())
		if args == "" {
			args = "{}"
		}
		out := s.tools.Call(ctx, c.Function.Name, json.RawMessage(args), budget)
		code := errorCode(out)
		switch code {
		case tools.CodeUnavailable, tools.CodeInternal:
			t.hold(job{events: evs})
			return nil, false, errFailOpen
		case tools.CodeBudgetExhausted:
			exhausted = true
		}
		evs = append(evs, toolResultEvent(o, c.ID, c.Function.Name, string(out), code != ""))
		msgs = append(msgs, mustJSON(map[string]any{"role": "tool", "tool_call_id": c.ID, "content": string(out)}))
	}
	t.hold(job{events: evs})
	return msgs, exhausted, nil
}

// recordResponse holds the final assistant message and adds it to the
// session chain, so the client's next request, which repeats it, matches.
func (t *turn) recordResponse(am message, model string) {
	o := eventOpts{session: t.session, ts: t.s.opts.Now(), model: model}
	tail, n := t.s.chains.tail(t.session)
	h := chainHashes(tail, []message{am})
	t.s.chains.set(t.session, n, h)
	t.hold(job{events: messageEvents(am, o), chain: &chainWrite{session: t.session, from: n, hashes: h}})
}

// errorCode returns a tool result's error code, or "".
func errorCode(out json.RawMessage) string {
	var e struct {
		Error *struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(out, &e) == nil && e.Error != nil {
		return e.Error.Code
	}
	return ""
}

// withUsage replaces a response body's usage with the turn's summed usage
// (§8.1.6 rule 6). The body is returned unchanged if it cannot be re-encoded.
func withUsage(body []byte, usage map[string]json.RawMessage) []byte {
	if usage == nil {
		return body
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(body, &m) != nil {
		return body
	}
	m["usage"] = mustJSON(usage)
	out, err := json.Marshal(m)
	if err != nil {
		return body
	}
	return out
}
