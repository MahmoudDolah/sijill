package proxy

import (
	"encoding/json"
	"time"

	"github.com/MahmoudDolah/sijill/internal/store"
)

// Adapter is the source.adapter of everything the proxy records.
const Adapter = "proxy"

func tsString(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func toolCallID(ev store.Event) string {
	var p struct {
		ToolCallID string `json:"tool_call_id"`
	}
	_ = json.Unmarshal(ev.Payload, &p)
	return p.ToolCallID
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func mustJSON(v any) json.RawMessage {
	raw, err := json.Marshal(v)
	if err != nil { // only maps of strings, bools and numbers reach here
		panic(err)
	}
	return raw
}

// eventOpts are the fields shared by the events of one message.
type eventOpts struct {
	session  string
	ts       time.Time
	model    string
	internal bool
	attrs    map[string]any
}

func (o eventOpts) source() store.Source { return store.Source{Adapter: Adapter, Model: o.model} }

// messageEvents maps one chat message to events (SPEC §3.2): a message
// event for its text, a tool_call per tool call, or a tool_result.
func messageEvents(m message, o eventOpts) []pendingEvent {
	base := store.Event{SessionID: o.session, TS: tsString(o.ts), Internal: o.internal, Attrs: o.attrs, Source: o.source()}
	body := text(m.Content)

	if m.Role == "tool" {
		ev := base
		ev.Actor, ev.Kind, ev.Name, ev.Content = "tool", "tool_result", m.Name, strPtr(body)
		ev.Source.Model = ""
		ev.Payload = mustJSON(map[string]any{"tool_call_id": m.ToolCallID, "is_error": false})
		return []pendingEvent{{ev: ev, parentToolCallID: m.ToolCallID}}
	}

	actor := "system"
	switch m.Role {
	case "user":
		actor = "user"
	case "assistant":
		actor = "assistant"
	}
	var out []pendingEvent
	if body != "" {
		ev := base
		ev.Actor, ev.Kind, ev.Content = actor, "message", &body
		ev.Payload = mustJSON(map[string]any{"role": m.Role})
		if actor != "assistant" {
			ev.Source.Model = ""
		}
		out = append(out, pendingEvent{ev: ev})
	}
	for _, c := range m.ToolCalls {
		ev := base
		ev.Actor, ev.Kind, ev.Name = "assistant", "tool_call", c.Function.Name
		args := c.args()
		var parsed any
		if json.Unmarshal([]byte(args), &parsed) != nil { // §3.2: the parsed object when valid, else the raw string
			parsed = args
		}
		ev.Payload = mustJSON(map[string]any{"tool_call_id": c.ID, "arguments": parsed})
		ev.Content = strPtr(c.Function.Name + " " + args)
		out = append(out, pendingEvent{ev: ev})
	}
	return out
}

func sessionStartEvent(session string, ts time.Time) pendingEvent {
	return pendingEvent{ev: store.Event{
		SessionID: session, TS: tsString(ts), Actor: "harness", Kind: "session_start",
		Payload: json.RawMessage(`{}`), Source: store.Source{Adapter: Adapter},
	}}
}

func compactionEvent(session string, ts time.Time, kept, dropped int) pendingEvent {
	return pendingEvent{ev: store.Event{
		SessionID: session, TS: tsString(ts), Actor: "harness", Kind: "compaction_marker",
		Payload: mustJSON(map[string]any{"kept_prefix_len": kept, "dropped_count": dropped}),
		Source:  store.Source{Adapter: Adapter},
	}}
}

// toolResultEvent records a memory tool's result (internal, §8.1.6).
func toolResultEvent(o eventOpts, callID, name, result string, isError bool) pendingEvent {
	return pendingEvent{parentToolCallID: callID, ev: store.Event{
		SessionID: o.session, TS: tsString(o.ts), Actor: "tool", Kind: "tool_result", Name: name,
		Content: strPtr(result), Internal: true, Source: store.Source{Adapter: Adapter},
		Payload: mustJSON(map[string]any{"tool_call_id": callID, "is_error": isError}),
	}}
}
