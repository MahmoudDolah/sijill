// Package claudecode imports Claude Code transcripts (~/.claude/projects/**/*.jsonl)
// into the event log (SPEC §7.4). The format is not a published standard, so
// the importer is best-effort: it maps the records it knows, and skips and
// counts everything else instead of failing.
//
// Mapping, one transcript record at a time:
//
//	user, string content          message (actor user; harness when isMeta or isCompactSummary)
//	user, text block              message
//	user, tool_result block       tool_result (actor tool), parent_id = its tool_call
//	user, image/document block    skipped, counted
//	assistant, text block         message (actor assistant)
//	assistant, tool_use block     tool_call, payload {tool_call_id, arguments}
//	assistant, thinking block     skipped, counted
//	system, compact_boundary      compaction_marker
//	system, other subtypes        skipped, counted
//	attachment, queued_command    message (actor user): a prompt typed while the model worked
//	attachment, other types       skipped, counted (reminders, tool lists, snapshots)
//	summary, file-history-snapshot and other known bookkeeping records: skipped, counted
//	anything else                 skipped with a warning
//
// Each session gets a synthesized session_start from its first record (cwd,
// project, client version). Sessions are named cc:<sessionId>; a subagent
// run (isSidechain with an agentId) gets its own session
// cc:<sessionId>:agent:<agentId>. source.ref is cc:<record uuid>:<block>, so
// re-importing a file writes nothing new (SPEC §7.3).
package claudecode

import (
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/MahmoudDolah/sijill/internal/store"
)

// Adapter and client names written to source.
const (
	Adapter = "claude-code-import"
	Client  = "claude-code"
)

// record is the subset of a transcript line the importer reads. Unknown
// fields are ignored.
type record struct {
	Type             string          `json:"type"`
	Subtype          string          `json:"subtype"`
	UUID             string          `json:"uuid"`
	SessionID        string          `json:"sessionId"`
	Timestamp        string          `json:"timestamp"`
	CWD              string          `json:"cwd"`
	Version          string          `json:"version"`
	GitBranch        string          `json:"gitBranch"`
	IsSidechain      bool            `json:"isSidechain"`
	AgentID          string          `json:"agentId"`
	IsMeta           bool            `json:"isMeta"`
	IsCompactSummary bool            `json:"isCompactSummary"`
	Message          *message        `json:"message"`
	Attachment       *attachment     `json:"attachment"`
	Content          json.RawMessage `json:"content"` // system records
	CompactMetadata  *struct {
		Trigger   string `json:"trigger"`
		PreTokens int64  `json:"preTokens"`
	} `json:"compactMetadata"`
}

// attachment is context Claude Code adds to a turn: reminders, tool lists,
// environment snapshots, and prompts the user queued while the model worked.
type attachment struct {
	Type   string `json:"type"`
	Prompt string `json:"prompt"` // queued_command
}

type message struct {
	Role       string          `json:"role"`
	Model      string          `json:"model"`
	Content    json.RawMessage `json:"content"` // a string or an array of blocks
	StopReason *string         `json:"stop_reason"`
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`          // tool_use
	Name      string          `json:"name"`        // tool_use
	Input     json.RawMessage `json:"input"`       // tool_use
	ToolUseID string          `json:"tool_use_id"` // tool_result
	IsError   bool            `json:"is_error"`    // tool_result
	Content   json.RawMessage `json:"content"`     // tool_result: a string or an array of blocks
}

// bookkeeping are record types Claude Code writes for its own use. They are
// skipped without a warning.
// The list comes from Claude Code 2.x transcripts: titles, modes, request
// logs, cost and permission state, file-history backups.
func bookkeeping(t string) bool {
	switch t {
	case "summary", "custom-title", "ai-title", "agent-name", "tag", "last-prompt", "mode", "permission-mode",
		"pr-link", "relocated", "session-owner", "tools-used", "cost-state", "denial-counts", "derived-from",
		"data-flow-records", "atis-latch", "api-request", "api-request-blob", "api-request-shape",
		"file-history-snapshot", "file-history-delta", "queue-operation":
		return true
	}
	return false
}

// pending is one mapped event plus what the importer must fill in when it
// appends it.
type pending struct {
	Event store.Event
	// ToolUseID is set on tool_call events: the importer records the
	// event id it gets back so later results can point at it.
	ToolUseID string
	// ParentToolUseID is set on tool_result events: the importer sets
	// parent_id from it before appending.
	ParentToolUseID string
}

// mapper turns records into events. It keeps per-run state: which
// sessions already have a session_start, tool names by tool_use id, and the
// event count per session for compaction markers.
type mapper struct {
	started   map[string]bool
	toolNames map[string]string
	counts    map[string]int
}

func newMapper() *mapper {
	return &mapper{started: map[string]bool{}, toolNames: map[string]string{}, counts: map[string]int{}}
}

// result is what one record produced.
type result struct {
	events  []pending
	skipped []string // reasons, such as "summary" or "assistant:thinking"
	warning string   // set for records the importer does not understand
}

var unsafeSessionChars = regexp.MustCompile(`[^A-Za-z0-9_.:-]`)

// sessionKey names the Sijill session for a record.
func sessionKey(r record) string {
	key := "cc:" + r.SessionID
	if r.IsSidechain && r.AgentID != "" {
		key += ":agent:" + r.AgentID
	}
	key = unsafeSessionChars.ReplaceAllString(key, "_")
	if len(key) > 128 {
		key = key[:128]
	}
	return key
}

func source(r record, model, suffix string) store.Source {
	return store.Source{Adapter: Adapter, Client: Client, Model: model, Ref: "cc:" + r.UUID + ":" + suffix}
}

func (m *mapper) mapRecord(r record) result {
	var res result
	switch {
	case bookkeeping(r.Type):
		res.skipped = append(res.skipped, r.Type)
		return res
	case r.Type != "user" && r.Type != "assistant" && r.Type != "system" && r.Type != "attachment":
		res.skipped = append(res.skipped, "unknown:"+r.Type)
		res.warning = fmt.Sprintf("unknown record type %q", r.Type)
		return res
	case r.SessionID == "" || r.UUID == "" || r.Timestamp == "":
		res.skipped = append(res.skipped, r.Type+":incomplete")
		res.warning = fmt.Sprintf("%s record without sessionId, uuid or timestamp", r.Type)
		return res
	}

	sid := sessionKey(r)
	var evs []pending
	switch r.Type {
	case "system":
		if r.Subtype != "compact_boundary" {
			res.skipped = append(res.skipped, "system:"+r.Subtype)
			return res
		}
		payload := map[string]any{"kept_prefix_len": 0, "dropped_count": m.counts[sid]}
		if md := r.CompactMetadata; md != nil {
			payload["trigger"], payload["pre_tokens"] = md.Trigger, md.PreTokens
		}
		raw, _ := json.Marshal(payload) // a map of strings and numbers always marshals
		evs = append(evs, pending{Event: store.Event{
			SessionID: sid, TS: r.Timestamp, Actor: "harness", Kind: "compaction_marker",
			Content: text(systemText(r.Content)), Payload: raw, Source: source(r, "", "0"),
		}})
	case "attachment":
		// Only a queued prompt is conversation; the rest is harness context.
		if r.Attachment == nil || r.Attachment.Type != "queued_command" || strings.TrimSpace(r.Attachment.Prompt) == "" {
			kind := "attachment"
			if r.Attachment != nil {
				kind += ":" + r.Attachment.Type
			}
			res.skipped = append(res.skipped, kind)
			return res
		}
		payload, _ := json.Marshal(map[string]any{"role": "user"})
		evs = append(evs, pending{Event: store.Event{
			SessionID: sid, TS: r.Timestamp, Actor: "user", Kind: "message", Content: text(r.Attachment.Prompt),
			Payload: payload, Attrs: map[string]any{"sijill.cc.queued": true}, Source: source(r, "", "0"),
		}})
	case "user", "assistant":
		if r.Message == nil {
			res.skipped = append(res.skipped, r.Type+":no_message")
			return res
		}
		evs, res.skipped = m.mapMessage(r, sid)
	}
	if len(evs) == 0 {
		return res
	}
	if !m.started[sid] {
		m.started[sid] = true
		res.events = append(res.events, sessionStart(r, sid))
	}
	m.counts[sid] += len(evs)
	res.events = append(res.events, evs...)
	return res
}

func sessionStart(r record, sid string) pending {
	payload := map[string]any{}
	if r.CWD != "" {
		payload["cwd"] = r.CWD
		payload["project"] = path.Base(r.CWD)
	}
	if r.Version != "" {
		payload["client_version"] = r.Version
	}
	raw, _ := json.Marshal(payload)
	attrs := map[string]any{"sijill.cc.session_id": r.SessionID}
	if r.GitBranch != "" {
		attrs["sijill.cc.git_branch"] = r.GitBranch
	}
	if r.IsSidechain && r.AgentID != "" {
		attrs["sijill.cc.parent_session"] = "cc:" + r.SessionID
		attrs["sijill.cc.agent_id"] = r.AgentID
	}
	return pending{Event: store.Event{
		SessionID: sid, TS: r.Timestamp, Actor: "harness", Kind: "session_start", Payload: raw, Attrs: attrs,
		Source: store.Source{Adapter: Adapter, Client: Client, Ref: "cc:" + sid + ":start"},
	}}
}

func (m *mapper) mapMessage(r record, sid string) ([]pending, []string) {
	msg := r.Message
	actor := r.Type // user or assistant
	var attrs map[string]any
	if r.Type == "user" && (r.IsMeta || r.IsCompactSummary) {
		actor = "harness" // Claude Code wrote it, not the person
		attrs = map[string]any{"sijill.cc.meta": r.IsMeta, "sijill.cc.compact_summary": r.IsCompactSummary}
	}
	msgPayload := func() json.RawMessage {
		p := map[string]any{"role": msg.Role}
		if msg.StopReason != nil {
			p["finish_reason"] = *msg.StopReason
		}
		raw, _ := json.Marshal(p)
		return raw
	}
	model := msg.Model
	if model == "<synthetic>" { // Claude Code's marker for messages it made up itself
		model = ""
	}

	var s string
	if json.Unmarshal(msg.Content, &s) == nil {
		if strings.TrimSpace(s) == "" {
			return nil, []string{r.Type + ":empty"}
		}
		return []pending{{Event: store.Event{
			SessionID: sid, TS: r.Timestamp, Actor: actor, Kind: "message", Content: text(s),
			Payload: msgPayload(), Attrs: attrs, Source: source(r, model, "0"),
		}}}, nil
	}
	var blocks []block
	if err := json.Unmarshal(msg.Content, &blocks); err != nil {
		return nil, []string{r.Type + ":unreadable_content"}
	}

	var (
		evs     []pending
		skipped []string
	)
	for i, b := range blocks {
		suffix := strconv.Itoa(i)
		switch b.Type {
		case "text":
			if strings.TrimSpace(b.Text) == "" {
				continue
			}
			evs = append(evs, pending{Event: store.Event{
				SessionID: sid, TS: r.Timestamp, Actor: actor, Kind: "message", Content: text(b.Text),
				Payload: msgPayload(), Attrs: attrs, Source: source(r, model, suffix),
			}})
		case "tool_use":
			m.toolNames[b.ID] = b.Name
			args := b.Input
			if len(args) == 0 {
				args = json.RawMessage(`{}`)
			}
			payload, _ := json.Marshal(map[string]any{"tool_call_id": b.ID, "arguments": args})
			evs = append(evs, pending{ToolUseID: b.ID, Event: store.Event{
				SessionID: sid, TS: r.Timestamp, Actor: "assistant", Kind: "tool_call", Name: b.Name,
				Content: text(toolCallText(b)), Payload: payload, Source: source(r, model, suffix),
			}})
		case "tool_result":
			name := m.toolNames[b.ToolUseID]
			if name == "" {
				name = "unknown"
			}
			payload, _ := json.Marshal(map[string]any{"tool_call_id": b.ToolUseID, "is_error": b.IsError})
			out, dropped := resultText(b.Content)
			skipped = append(skipped, dropped...)
			evs = append(evs, pending{ParentToolUseID: b.ToolUseID, Event: store.Event{
				SessionID: sid, TS: r.Timestamp, Actor: "tool", Kind: "tool_result", Name: name,
				Content: text(out), Payload: payload, Source: source(r, "", suffix),
			}})
		default: // thinking, redacted_thinking, image, document, and future block types
			skipped = append(skipped, r.Type+":"+b.Type)
		}
	}
	return evs, skipped
}

// toolCallText is the searchable text of a tool call: its name and the
// string values of its arguments (a command, a path, a pattern), so a search
// for a file or command finds the call.
func toolCallText(b block) string {
	var args map[string]any
	if json.Unmarshal(b.Input, &args) != nil || len(args) == 0 {
		return b.Name
	}
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(args)) { // sorted, so the text is the same on every import
		if v, ok := args[k].(string); ok && v != "" {
			parts = append(parts, k+": "+v)
		}
	}
	if len(parts) == 0 {
		return b.Name
	}
	return b.Name + "\n" + strings.Join(parts, "\n")
}

// resultText flattens a tool_result's content: a string, or text blocks
// joined by newlines. Other blocks (images) are reported as dropped.
func resultText(raw json.RawMessage) (string, []string) {
	if len(raw) == 0 {
		return "", nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, nil
	}
	var blocks []block
	if json.Unmarshal(raw, &blocks) != nil {
		return string(raw), nil
	}
	var (
		parts   []string
		dropped []string
	)
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, b.Text)
		} else {
			dropped = append(dropped, "tool_result:"+b.Type)
		}
	}
	return strings.Join(parts, "\n"), dropped
}

func systemText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

// text returns a pointer for Event.Content, or nil for an empty string.
func text(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
