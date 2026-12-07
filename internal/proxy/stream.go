package proxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"sort"
	"strings"

	"github.com/MahmoudDolah/sijill/internal/tools"
)

var doneEvent = []byte("[DONE]")

// sseReader reads the data of server-sent events: data lines joined by
// newlines up to a blank line. Other fields (event:, id:, comments) are
// ignored; the chat API only uses data.
type sseReader struct{ r *bufio.Reader }

func newSSEReader(r io.Reader) *sseReader {
	return &sseReader{r: bufio.NewReaderSize(io.LimitReader(r, maxBody), 64<<10)}
}

// next returns the next event's data, or io.EOF at the end of the stream.
func (s *sseReader) next() ([]byte, error) {
	var data [][]byte
	for {
		line, err := s.r.ReadBytes('\n')
		line = bytes.TrimRight(line, "\r\n")
		if len(line) == 0 && len(data) > 0 {
			return bytes.Join(data, []byte("\n")), nil // a blank line ends the event
		}
		if v, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			data = append(data, bytes.TrimPrefix(v, []byte(" ")))
		}
		if err != nil {
			if len(data) > 0 { // the stream ended without the closing blank line
				return bytes.Join(data, []byte("\n")), nil
			}
			return nil, err
		}
	}
}

// callBuf collects the fragments of one streamed tool call (§8.1.7 rule 2).
type callBuf struct {
	index          int
	id, typ, name  string
	args           strings.Builder
	argsWasObject  bool
	objectArgument json.RawMessage
}

func (c *callBuf) toolCall() toolCall {
	tc := toolCall{ID: c.id, Type: c.typ}
	if tc.Type == "" {
		tc.Type = "function"
	}
	tc.Function.Name = c.name
	if c.argsWasObject {
		tc.Function.Arguments = c.objectArgument
	} else {
		tc.Function.Arguments = mustJSON(c.args.String())
	}
	return tc
}

// roundResult is what one upstream stream left behind once it ended.
type roundResult struct {
	calls  []toolCall
	finish json.RawMessage // the held finish_reason, or nil
	text   string          // the content delivered this round
	err    error           // reading upstream failed
}

// clientStream is the one SSE stream the client sees across all rounds.
type clientStream struct {
	w       http.ResponseWriter
	rc      *http.ResponseController
	started bool
	broken  bool // a write to the client failed

	id, created json.RawMessage // from the first upstream chunk
	model       json.RawMessage // the latest upstream chunk's

	sawUsage  bool
	usage     map[string]json.RawMessage // the last round's
	usageSums [3]int64                   // prompt, completion, total, over all rounds

	text strings.Builder // every content delta sent
}

var usageKeys = [3]string{"prompt_tokens", "completion_tokens", "total_tokens"}

func newClientStream(w http.ResponseWriter) *clientStream {
	return &clientStream{w: w, rc: http.NewResponseController(w)} // a ResponseController reaches Flush through wrappers
}

func (c *clientStream) send(data []byte) {
	if c.broken {
		return
	}
	if !c.started {
		c.started = true
		h := c.w.Header()
		h.Set("Content-Type", "text/event-stream")
		h.Set("Cache-Control", "no-cache")
		c.w.WriteHeader(http.StatusOK)
	}
	if _, err := fmt.Fprintf(c.w, "data: %s\n\n", data); err != nil {
		c.broken = true
		return
	}
	if err := c.rc.Flush(); err != nil {
		c.broken = true
	}
}

// chunk builds a chunk of our own, under the stream's id.
func (c *clientStream) chunk(choices any, usage any) []byte {
	m := map[string]any{"id": c.id, "object": "chat.completion.chunk", "created": c.created, "model": c.model, "choices": choices}
	if c.id == nil {
		m["id"] = "chatcmpl-sijill"
	}
	if c.created == nil {
		m["created"] = 0
	}
	if usage != nil {
		m["usage"] = usage
	}
	return mustJSON(m)
}

func (c *clientStream) modelName() string {
	var s string
	_ = json.Unmarshal(c.model, &s)
	return s
}

func (c *clientStream) absorbUsage(raw json.RawMessage) {
	var u map[string]json.RawMessage
	if json.Unmarshal(raw, &u) != nil || u == nil {
		return
	}
	c.sawUsage, c.usage = true, u
	for i, k := range usageKeys {
		var n int64
		if json.Unmarshal(u[k], &n) == nil {
			c.usageSums[i] += n
		}
	}
}

// pump forwards one upstream stream to the client (§8.1.7 rules 1, 2 and
// 4) and returns what it held back.
func (c *clientStream) pump(round int, body io.Reader) roundResult {
	var (
		res   roundResult
		calls = map[int]*callBuf{}
		text  strings.Builder
	)
	r := newSSEReader(body)
	for {
		data, err := r.next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			res.err = err
			break
		}
		if bytes.Equal(bytes.TrimSpace(data), doneEvent) {
			break
		}
		var chunk map[string]json.RawMessage
		if json.Unmarshal(data, &chunk) != nil {
			c.send(data) // not JSON: not ours to judge
			continue
		}
		out, changed, keep := c.rewrite(round, chunk, calls, &text, &res)
		switch {
		case !keep:
		case changed:
			c.send(mustJSON(out))
		default:
			c.send(data)
		}
		if c.broken {
			break
		}
	}
	res.text = text.String()
	c.text.WriteString(res.text)
	idx := make([]int, 0, len(calls))
	for i := range calls {
		idx = append(idx, i)
	}
	sort.Ints(idx)
	for _, i := range idx {
		res.calls = append(res.calls, calls[i].toolCall())
	}
	return res
}

// rewrite applies rule 1 to one chunk. It reports the chunk to send, whether
// it differs from upstream's bytes, and whether to send it at all.
func (c *clientStream) rewrite(round int, chunk map[string]json.RawMessage, calls map[int]*callBuf,
	text *strings.Builder, res *roundResult) (map[string]json.RawMessage, bool, bool) {
	if c.id == nil {
		c.id, c.created = chunk["id"], chunk["created"]
	}
	if m, ok := chunk["model"]; ok {
		c.model = m
	}
	changed := round > 0
	if changed {
		chunk["id"], chunk["created"] = c.id, c.created
	}
	if u, ok := chunk["usage"]; ok {
		if !isNull(u) {
			c.absorbUsage(u)
		}
		delete(chunk, "usage")
		changed = true
	}
	var choices []map[string]json.RawMessage
	if json.Unmarshal(chunk["choices"], &choices) != nil {
		return chunk, changed, true
	}
	deliver := false
	for _, ch := range choices {
		var index int
		_ = json.Unmarshal(ch["index"], &index)
		if index != 0 {
			deliver = true
			continue
		}
		var delta map[string]json.RawMessage
		_ = json.Unmarshal(ch["delta"], &delta)
		if tc, ok := delta["tool_calls"]; ok {
			mergeCalls(calls, tc)
			delete(delta, "tool_calls")
			changed = true
		}
		var s string
		if json.Unmarshal(delta["content"], &s) == nil {
			text.WriteString(s)
		}
		if round > 0 {
			if _, ok := delta["role"]; ok {
				delete(delta, "role")
				changed = true
			}
		}
		if f, ok := ch["finish_reason"]; ok && !isNull(f) {
			res.finish = f
			ch["finish_reason"] = json.RawMessage("null")
			changed = true
		}
		if changed {
			ch["delta"] = mustJSON(delta)
		}
		if !emptyDelta(delta) {
			deliver = true
		}
	}
	if changed {
		chunk["choices"] = mustJSON(choices)
	}
	return chunk, changed, deliver
}

// mergeCalls folds tool-call fragments into calls by index (rule 2).
func mergeCalls(calls map[int]*callBuf, raw json.RawMessage) {
	var frags []struct {
		Index    *int   `json:"index"`
		ID       string `json:"id"`
		Type     string `json:"type"`
		Function struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"function"`
	}
	if json.Unmarshal(raw, &frags) != nil {
		return
	}
	for i, f := range frags {
		idx := i // a runtime that omits index sends whole calls in order
		if f.Index != nil {
			idx = *f.Index
		}
		cb := calls[idx]
		if cb == nil {
			cb = &callBuf{index: idx}
			calls[idx] = cb
		}
		if cb.id == "" {
			cb.id = f.ID
		}
		if cb.typ == "" {
			cb.typ = f.Type
		}
		if cb.name == "" {
			cb.name = f.Function.Name
		}
		var s string
		switch {
		case len(f.Function.Arguments) == 0 || isNull(f.Function.Arguments):
		case json.Unmarshal(f.Function.Arguments, &s) == nil:
			cb.args.WriteString(s)
		default: // an object instead of a string: keep it whole
			cb.argsWasObject, cb.objectArgument = true, f.Function.Arguments
		}
	}
}

func emptyDelta(d map[string]json.RawMessage) bool {
	for k, v := range d {
		if k != "content" {
			return false
		}
		var s string
		if !isNull(v) && (json.Unmarshal(v, &s) != nil || s != "") {
			return false
		}
	}
	return true
}

func isNull(v json.RawMessage) bool { return len(v) == 0 || string(bytes.TrimSpace(v)) == "null" }

// finish ends the client stream (rule 3): client calls, finish_reason,
// summed usage, one [DONE].
func (c *clientStream) finish(client []toolCall, finish json.RawMessage) {
	if len(client) > 0 {
		list := make([]map[string]any, len(client))
		for i, tc := range client {
			list[i] = map[string]any{"index": i, "id": tc.ID, "type": tc.Type,
				"function": map[string]any{"name": tc.Function.Name, "arguments": tc.args()}}
		}
		c.send(c.chunk([]any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": list}, "finish_reason": nil}}, nil))
	}
	if finish == nil {
		finish = mustJSON("stop")
		if len(client) > 0 {
			finish = mustJSON("tool_calls")
		}
	}
	c.send(c.chunk([]any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}}, nil))
	if c.sawUsage {
		u := make(map[string]json.RawMessage, len(c.usage))
		for k, v := range c.usage {
			u[k] = v
		}
		for i, k := range usageKeys {
			u[k] = mustJSON(c.usageSums[i])
		}
		c.send(c.chunk([]any{}, u))
	}
	c.send(doneEvent)
}

// fail ends a started stream with an error event (rule 7).
func (c *clientStream) fail(msg string) {
	c.send(mustJSON(map[string]any{"error": map[string]any{"message": msg, "type": "upstream_error"}}))
	c.send(doneEvent)
}

func isEventStream(resp *http.Response) bool {
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return mt == "text/event-stream"
}

// passThrough copies an upstream response to a client that has seen nothing yet.
func passThrough(w http.ResponseWriter, resp *http.Response) {
	for _, k := range []string{"Content-Type", "X-Request-Id", "Openai-Processing-Ms"} {
		if v := resp.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, maxBody))
}

// runStream is run for stream: true (§8.1.7).
func (t *turn) runStream(w http.ResponseWriter) {
	s, ctx := t.s, t.r.Context()
	rawMsgs, inject, err := t.prepare()
	if err != nil {
		s.log.Error("reading facts failed; forwarding without memory", "err", err)
		s.forwardRaw(w, t.r, t.body)
		return
	}
	out := newClientStream(w)
	budget := tools.NewTurnBudget(s.opts.Budget)
	toolsOn, failedOpen := inject, false
	maxRounds := s.opts.Budget.Calls + 2
	for round := 0; ; round++ {
		if round >= maxRounds {
			toolsOn = false
		}
		body := t.upstreamBody(rawMsgs, toolsOn)
		if failedOpen {
			body = t.body // the client's own request, without memory (rule 8)
		}
		resp, err := s.open(ctx, t.r, body)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.log.Error("upstream request failed", "err", err)
			if !out.started {
				http.Error(w, "upstream unreachable: "+err.Error(), http.StatusBadGateway)
			} else {
				out.fail("upstream unreachable")
			}
			return
		}
		if resp.StatusCode != http.StatusOK || !isEventStream(resp) {
			if !out.started {
				passThrough(w, resp) // upstream errors reach the client unchanged
			} else {
				out.fail(fmt.Sprintf("upstream returned status %d", resp.StatusCode))
			}
			_ = resp.Body.Close()
			return
		}
		res := out.pump(round, resp.Body)
		_ = resp.Body.Close()
		if ctx.Err() != nil || out.broken {
			return // the client left: nothing more to record (rule 6)
		}
		if res.err != nil {
			s.log.Error("upstream stream failed", "err", res.err)
			out.fail("upstream stream failed")
			return
		}

		var memCalls, clientCalls []toolCall
		for _, c := range res.calls {
			if toolsOn && !failedOpen && s.memory[c.Function.Name] {
				memCalls = append(memCalls, c)
			} else {
				clientCalls = append(clientCalls, c)
			}
		}
		if len(memCalls) == 0 {
			out.finish(clientCalls, res.finish)
			if !out.broken {
				am := message{Role: "assistant", Content: mustJSON(out.text.String()), ToolCalls: clientCalls}
				t.recordResponse(am, out.modelName())
			}
			return
		}

		var content json.RawMessage
		if res.text != "" {
			content = mustJSON(res.text)
		}
		next, exhausted, err := t.runMemoryCalls(message{Content: content}, memCalls, out.modelName(), budget, false)
		if errors.Is(err, errFailOpen) {
			s.log.Error("memory tool unavailable; continuing the stream without memory")
			failedOpen = true
			continue
		}
		rawMsgs = append(rawMsgs, next...)
		if exhausted {
			toolsOn = false
		}
	}
}
