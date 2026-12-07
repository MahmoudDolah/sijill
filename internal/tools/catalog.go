package tools

// View is one documented view as memory_describe presents it.
type View struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Columns     []Column `json:"columns"`
}

// Column is one view column.
type Column struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Description string `json:"description"`
}

// Catalog returns the SPEC §5 views with their columns, in view order. The
// conformance suite checks it against the live views, so it cannot drift
// from sqlite.sql.
func Catalog() []View {
	ts := "UTC timestamp, YYYY-MM-DDTHH:MM:SS.ffffffZ; string order is time order"
	return []View{
		{"v_events", "Every logged event except Sijill's own memory-tool traffic.", []Column{
			{"event_id", "TEXT", "Event id (ULID)."},
			{"session_id", "TEXT", "Session the event belongs to."},
			{"seq", "INTEGER", "Position in the session, from 1, contiguous."},
			{"ts", "TEXT", "When it happened; " + ts + "."},
			{"actor", "TEXT", "user, assistant, tool, system or harness."},
			{"kind", "TEXT", "message, tool_call, tool_result, feedback, note, session_start, session_end, compaction_marker or redaction."},
			{"name", "TEXT", "Tool name for tool_call and tool_result; otherwise usually NULL."},
			{"content", "TEXT", "Text content; NULL when redacted or empty. Truncated at 32 KiB (see content_truncated)."},
			{"content_truncated", "INTEGER", "1 if content was cut at ingest; memory_read with full_content returns the whole text."},
			{"parent_id", "TEXT", "Event this one responds to (a tool_result's tool_call)."},
			{"tool_call_id", "TEXT", "Tool call id from the payload, for tool_call and tool_result."},
			{"is_error", "INTEGER", "1 if a tool_result reported an error, 0 if not, NULL otherwise."},
			{"model", "TEXT", "Model that produced the event, when known."},
		}},
		{"v_sessions", "One row per session, with the projector's title and summary when available.", []Column{
			{"session_id", "TEXT", "Session id."},
			{"started_at", "TEXT", "Earliest event ts; " + ts + "."},
			{"last_event_at", "TEXT", "Latest event ts."},
			{"event_count", "INTEGER", "Number of events, internal ones included."},
			{"client", "TEXT", "Client that recorded the session, when known."},
			{"model", "TEXT", "Most recent model seen in the session."},
			{"project", "TEXT", "Project from the session_start event, when known."},
			{"title", "TEXT", "The summary's title, else the first user message, shortened; NULL until projected."},
			{"summary", "TEXT", "Summary from the projector; NULL until summarized."},
			{"summary_stale", "INTEGER", "1 if newer events or a redaction postdate the summary; NULL when there is none."},
			{"title_stale", "INTEGER", "1 if the title may be out of date (newer events behind a summary title, or a redaction); NULL when there is no title."},
		}},
		{"v_tool_calls", "Tool calls joined to their results.", []Column{
			{"call_event_id", "TEXT", "The tool_call event."},
			{"result_event_id", "TEXT", "The matching tool_result event; NULL if none was logged."},
			{"session_id", "TEXT", "Session id."},
			{"ts", "TEXT", "When the call was made."},
			{"name", "TEXT", "Tool name."},
			{"arguments", "TEXT", "Call arguments as JSON."},
			{"is_error", "INTEGER", "1 if the result reported an error."},
			{"result_excerpt", "TEXT", "First 500 characters of the result."},
		}},
		{"v_feedback", "Feedback events: ratings and corrections.", []Column{
			{"event_id", "TEXT", "The feedback event."},
			{"session_id", "TEXT", "Session id."},
			{"ts", "TEXT", "When it was given."},
			{"signal", "TEXT", "positive, negative, correction or task_result."},
			{"score", "REAL", "Numeric score, when given."},
			{"target_event_id", "TEXT", "Event the feedback is about."},
			{"content", "TEXT", "Feedback text."},
		}},
		{"v_facts", "Facts the projector keeps (L0): notes and the current project.", []Column{
			{"key", "TEXT", "Fact key, for example project.current or note:<event_id>."},
			{"value", "TEXT", "Fact value."},
			{"as_of_event_id", "TEXT", "Latest event the value reflects."},
			{"stale", "INTEGER", "1 if a redaction or newer events may have changed it."},
			{"source_event_ids", "TEXT", "JSON array of the events it was derived from."},
		}},
		{"v_entities", "Entities found in events (L1): paths, URLs, errors, git refs, tools, commands.", []Column{
			{"entity_type", "TEXT", "path, url, error, git_ref, tool or command."},
			{"value", "TEXT", "The entity text."},
			{"event_id", "TEXT", "Event it was found in."},
			{"session_id", "TEXT", "Session of that event."},
			{"ts", "TEXT", "Time of that event."},
		}},
	}
}
