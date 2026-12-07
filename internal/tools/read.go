package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/MahmoudDolah/sijill/internal/store"
)

// ReadInput is memory_read's input. Pointers tell an absent field from a
// zero one, which the mode rules need.
type ReadInput struct {
	EventIDs         []string `json:"event_ids,omitempty"`
	SessionID        string   `json:"session_id,omitempty"`
	AroundEventID    string   `json:"around_event_id,omitempty"`
	Before           *int     `json:"before,omitempty"`
	After            *int     `json:"after,omitempty"`
	FromSeq          *int64   `json:"from_seq,omitempty"`
	ToSeq            *int64   `json:"to_seq,omitempty"`
	MaxCharsPerEvent int      `json:"max_chars_per_event,omitempty"`
	FullContent      bool     `json:"full_content,omitempty"`
}

// ReadOutput is memory_read's output.
type ReadOutput struct {
	Events          []EventView       `json:"events"`
	Session         *store.SessionRef `json:"session"`
	HasMoreBefore   *bool             `json:"has_more_before,omitempty"`
	HasMoreAfter    *bool             `json:"has_more_after,omitempty"`
	MissingEventIDs []string          `json:"missing_event_ids,omitzero"`
}

// EventView is an event as memory_read returns it.
type EventView struct {
	EventID          string  `json:"event_id"`
	SessionID        string  `json:"session_id"`
	Seq              int64   `json:"seq"`
	TS               string  `json:"ts"`
	Actor            string  `json:"actor"`
	Kind             string  `json:"kind"`
	Name             *string `json:"name"`
	Content          *string `json:"content"`
	ContentTruncated bool    `json:"content_truncated"`
	HasBlob          bool    `json:"has_blob"`
	ParentID         *string `json:"parent_id"`
	ToolCallID       *string `json:"tool_call_id"`
	Redacted         bool    `json:"redacted"`
}

// Read limits (SPEC §6.4).
const (
	defaultWindow   = 5
	maxRangeEvents  = 50
	defaultMaxChars = 4000
)

func invalid(format string, args ...any) error {
	return toolErr(CodeInvalidArgument, fmt.Sprintf(format, args...),
		"Use exactly one mode: event_ids; or session_id with optional around_event_id, before, after; "+
			"or session_id with from_seq and to_seq.")
}

// Read runs memory_read (SPEC §6.4).
func (t *Tools) Read(ctx context.Context, in ReadInput) (ReadOutput, error) {
	maxChars := in.MaxCharsPerEvent
	if maxChars == 0 {
		maxChars = defaultMaxChars
	}
	windowArgs := in.AroundEventID != "" || in.Before != nil || in.After != nil
	rangeArgs := in.FromSeq != nil || in.ToSeq != nil

	var (
		out ReadOutput
		evs []store.Event
	)
	switch {
	case len(in.EventIDs) > 0:
		if in.SessionID != "" || windowArgs || rangeArgs {
			return ReadOutput{}, invalid("event_ids cannot be combined with session_id, window or range fields")
		}
		found, missing, err := t.store.GetEvents(ctx, in.EventIDs)
		if err != nil {
			return ReadOutput{}, err
		}
		if len(found) == 0 {
			return ReadOutput{}, toolErr(CodeNotFound, "none of the event ids exist: "+strings.Join(missing, ", "),
				"Use event ids from memory_search hits.")
		}
		evs, out.MissingEventIDs = found, missing
		if out.MissingEventIDs == nil {
			out.MissingEventIDs = []string{}
		}

	case in.SessionID != "" && rangeArgs:
		if windowArgs {
			return ReadOutput{}, invalid("from_seq/to_seq cannot be combined with around_event_id, before or after")
		}
		if in.FromSeq == nil || in.ToSeq == nil {
			return ReadOutput{}, invalid("range mode needs both from_seq and to_seq")
		}
		if *in.ToSeq < *in.FromSeq {
			return ReadOutput{}, invalid("to_seq (%d) is before from_seq (%d)", *in.ToSeq, *in.FromSeq)
		}
		if n := *in.ToSeq - *in.FromSeq + 1; n > maxRangeEvents {
			return ReadOutput{}, invalid("range covers %d events; at most %d per call", n, maxRangeEvents)
		}
		w, err := t.store.ReadRange(ctx, in.SessionID, *in.FromSeq, *in.ToSeq)
		if err != nil {
			return ReadOutput{}, err
		}
		evs, out.HasMoreBefore, out.HasMoreAfter = w.Events, &w.MoreBefore, &w.MoreAfter

	case in.SessionID != "":
		before, after := defaultWindow, defaultWindow
		if in.Before != nil {
			before = *in.Before
		}
		if in.After != nil {
			after = *in.After
		}
		w, err := t.store.ReadWindow(ctx, in.SessionID, in.AroundEventID, before, after)
		if err != nil {
			return ReadOutput{}, err
		}
		evs, out.HasMoreBefore, out.HasMoreAfter = w.Events, &w.MoreBefore, &w.MoreAfter

	default:
		return ReadOutput{}, invalid("give event_ids or session_id")
	}

	if in.SessionID != "" {
		sess, err := t.store.GetSession(ctx, in.SessionID)
		if err != nil {
			return ReadOutput{}, err
		}
		out.Session = &sess
	}
	out.Events = make([]EventView, 0, len(evs))
	for _, ev := range evs {
		v, err := t.view(ctx, ev, maxChars, in.FullContent)
		if err != nil {
			return ReadOutput{}, err
		}
		out.Events = append(out.Events, v)
	}
	return out, nil
}

// view shapes one event: blob substitution, the per-event character cap,
// redaction gaps and payload-derived fields.
func (t *Tools) view(ctx context.Context, ev store.Event, maxChars int, full bool) (EventView, error) {
	v := EventView{
		EventID: ev.EventID, SessionID: ev.SessionID, Seq: ev.Seq, TS: ev.TS, Actor: ev.Actor, Kind: ev.Kind,
		Name: optional(ev.Name), ParentID: optional(ev.ParentID), HasBlob: ev.BlobSHA256 != "", Redacted: ev.Redacted,
	}
	if ev.Redacted {
		return v, nil // content stays null: the model sees a gap
	}
	var p struct {
		ToolCallID string `json:"tool_call_id"`
	}
	if len(ev.Payload) > 0 && json.Unmarshal(ev.Payload, &p) == nil {
		v.ToolCallID = optional(p.ToolCallID)
	}
	if ev.Content == nil || *ev.Content == "" {
		return v, nil
	}
	content, truncated := *ev.Content, ev.ContentTruncated
	if full && ev.BlobSHA256 != "" {
		blob, err := t.store.GetBlob(ctx, ev.BlobSHA256)
		if err != nil {
			return EventView{}, err
		}
		content, truncated = string(blob), false
	}
	if utf8.RuneCountInString(content) > maxChars {
		content, truncated = cutRunes(content, maxChars-1)+"…", true
	}
	v.Content, v.ContentTruncated = &content, truncated
	return v, nil
}

// cutRunes returns the first n runes of s.
func cutRunes(s string, n int) string {
	i := 0
	for range n {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return s[:i]
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
