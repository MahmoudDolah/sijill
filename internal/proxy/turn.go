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

	held []job // the turn's recording, queued by commit as one job when the turn ends (§8.1.3)
	slot *slot // the turn's place in its session's recording order (chains.claim)
}

// hold keeps a recording job until the turn ends. Memory tools run during
// the turn must not see the turn's own events (§8.1.3, turn isolation), so
// nothing from the turn reaches the log before commit.
func (t *turn) hold(j job) { t.held = append(t.held, j) }

// commit queues the turn's held recording as one job, so it is written in
// one transaction, in order: request, internal memory calls, response. It
// runs once, however the turn ends (answered, failed open, upstream error
// or client gone), so the request is always recorded. A turn that
// overlapped an earlier, still running turn of its session is queued after
// that one (chains.commit).
func (t *turn) commit() {
	var all job
	for _, j := range t.held {
		all.events = append(all.events, j.events...)
		all.chains = append(all.chains, j.chains...)
	}
	t.held = nil
	t.s.chains.commit(t.session, t.slot, all, func(j job) bool {
		if len(j.events) == 0 && len(j.chains) == 0 {
			return true // nothing to record
		}
		return t.s.rec.enqueue(j)
	})
}

// identify finds or creates the session (§8.1.2).
func (t *turn) identify() {
	t.hashes = chainHashes("", t.msgs)
	header := strings.TrimSpace(t.r.Header.Get(SessionHeader))
	if header != "" && !validSession.MatchString(header) {
		t.s.log.Warn("ignoring invalid session header", "header", SessionHeader)
		header = ""
	}
	fresh := "proxy:" + ulid.Make().String() // ulid.Make is safe for concurrent use and monotonic per process
	m, sl := t.s.chains.claim(t.hashes, header, minMatch(t.msgs), fresh)
	t.slot = sl
	t.session = m.session
	switch {
	case header != "" && !m.known: // a session the proxy has not seen may still exist in the store (imported, say)
		_, err := t.s.st.GetSession(t.r.Context(), header)
		t.isNew = errors.Is(err, store.ErrNotFound)
	case header == "" && m.session == fresh:
		t.isNew = true
	}
	t.matched, t.stored = m.matched, m.stored
	t.diverged = m.known && m.matched < m.stored
	if t.diverged {
		// Counted, so a client that rewrites its history every turn (and
		// makes the log grow quadratically) shows in health. No content.
		n := t.s.diverged.Add(1)
		t.s.log.Info("request history diverged from its session; replaying", "session", t.session,
			"kept", t.matched, "dropped", t.stored-t.matched, "divergences_total", n)
	}
}

// recordRequest holds the request's new messages (§8.1.3): everything
// after the matched prefix, behind a compaction marker on divergence.
// identify has already claimed them in the in-memory chain.
func (t *turn) recordRequest() {
	var evs []pendingEvent
	dropped := 0
	if t.isNew {
		evs = append(evs, sessionStartEvent(t.session, t.received))
	}
	o := eventOpts{session: t.session, ts: t.received}
	if t.diverged {
		dropped = t.stored - t.matched
		evs = append(evs, compactionEvent(t.session, t.received, t.matched, dropped))
		o.attrs = map[string]any{"sijill.replayed": true}
	}
	for _, m := range t.msgs[t.matched:] {
		evs = append(evs, messageEvents(m, o)...)
	}
	t.hold(job{events: evs, chains: []chainWrite{{session: t.session, from: t.matched, hashes: t.hashes[t.matched:], dropped: dropped}}})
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
	toolsOn, lateLeft := inject, lateRounds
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

		memCalls, clientCalls := t.splitCalls(am.ToolCalls, inject)
		late := len(memCalls) > 0 && !toolsOn
		if late && lateLeft == 0 {
			// The model still calls memory after its late calls were refused:
			// drop them, so the client never sees a tool it did not declare.
			t.holdDropped(memCalls, cr.Model)
			am.ToolCalls = clientCalls
			rep.body = withoutMemoryCalls(rep.body, s.memory)
			memCalls = nil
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
		if late {
			lateLeft--
		}

		next, exhausted, err := t.runMemoryCalls(am, memCalls, cr.Model, budget, true, late)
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

// lateRounds is how many times a turn answers memory calls the model makes
// after the memory tools were withdrawn, before it drops them (§8.1.6 rule 4).
const lateRounds = 1

// lateResult answers a memory call made after the memory tools were
// withdrawn. The call is not run.
const lateResult = `{"error":{"code":"` + tools.CodeBudgetExhausted + `","message":"memory tools are off for the rest of this turn","hint":"Answer with what you have."}}`

// splitCalls separates a response's memory calls from the client's. A call
// is a memory call only when the memory tools were injected for this
// request; otherwise a memory_* name is the client's own tool (§8.1.4).
func (t *turn) splitCalls(calls []toolCall, inject bool) (memory, client []toolCall) {
	for _, c := range calls {
		if inject && t.s.memory[c.Function.Name] {
			memory = append(memory, c)
		} else {
			client = append(client, c)
		}
	}
	return memory, client
}

// holdDropped records memory calls removed from a final response as
// internal tool calls without results (§8.1.6 rules 4 and 5).
func (t *turn) holdDropped(calls []toolCall, model string) {
	t.s.log.Warn("model called memory tools after they were withdrawn; dropping the calls", "calls", len(calls))
	o := eventOpts{session: t.session, ts: t.s.opts.Now(), model: model, internal: true}
	t.hold(job{events: messageEvents(message{Role: "assistant", ToolCalls: calls}, o)})
}

// withoutMemoryCalls removes memory calls from a non-streamed response. If
// no call is left, a "tool_calls" finish reason becomes "stop" and null
// content "".
// The body is returned unchanged if it cannot be re-encoded.
func withoutMemoryCalls(body []byte, memory map[string]bool) []byte {
	var resp map[string]json.RawMessage
	var choices []map[string]json.RawMessage
	if json.Unmarshal(body, &resp) != nil || json.Unmarshal(resp["choices"], &choices) != nil || len(choices) == 0 {
		return body
	}
	var msg map[string]json.RawMessage
	var calls []json.RawMessage
	if json.Unmarshal(choices[0]["message"], &msg) != nil {
		return body
	}
	_ = json.Unmarshal(msg["tool_calls"], &calls)
	kept := []json.RawMessage{}
	for _, c := range calls {
		var tc toolCall
		if json.Unmarshal(c, &tc) == nil && memory[tc.Function.Name] {
			continue
		}
		kept = append(kept, c)
	}
	if len(kept) > 0 {
		msg["tool_calls"] = mustJSON(kept)
	} else {
		delete(msg, "tool_calls")
		if isNull(msg["content"]) {
			msg["content"] = mustJSON("")
		}
		if isToolCallsFinish(choices[0]["finish_reason"]) {
			choices[0]["finish_reason"] = mustJSON("stop")
		}
	}
	choices[0]["message"] = mustJSON(msg)
	resp["choices"] = mustJSON(choices)
	out, err := json.Marshal(resp)
	if err != nil {
		return body
	}
	return out
}

// runMemoryCalls executes the memory calls of one response (§8.1.6) and
// returns the assistant and tool messages to append. The assistant message
// carries only the memory calls; client calls in a mixed response are
// dropped, and the model asks for them again after the re-query.
// recordText is false when streaming, where the round's text is recorded
// with the final message instead (§8.1.7 rule 6). late calls came after the
// memory tools were withdrawn: they are not run, and each is answered
// budget_exhausted (§8.1.6 rule 4).
func (t *turn) runMemoryCalls(am message, calls []toolCall, model string, budget tools.Budget, recordText, late bool) ([]json.RawMessage, bool, error) {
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
		var out json.RawMessage
		if late {
			_ = budget.Begin() // counted as begun (§8.1.6 rule 6), never run
			out = json.RawMessage(lateResult)
		} else {
			out = s.tools.Call(ctx, c.Function.Name, json.RawMessage(args), budget)
		}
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
// The response is chained after this request's own messages, not after
// whatever the chain ends with now: an overlapping request may have added
// its own response meanwhile (§8.1.3).
func (t *turn) recordResponse(am message, model string) {
	o := eventOpts{session: t.session, ts: t.s.opts.Now(), model: model}
	prev := ""
	if n := len(t.hashes); n > 0 {
		prev = t.hashes[n-1]
	}
	from, hashes := t.s.chains.extend(t.session, t.slot, t.hashes, chainHashes(prev, []message{am}))
	t.hold(job{events: messageEvents(am, o), chains: []chainWrite{{session: t.session, from: from, hashes: hashes}}})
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
