package projector

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/MahmoudDolah/sijill/internal/llm"
)

// Session summaries are the model-derived projection of SPEC §9.4. Unlike the
// deterministic projections they work per session, not per event: a session
// is summarized once it has been idle for a while or has ended, and the
// model is called outside any write transaction so recording never waits on it.
const (
	summariesName = "l1_session_summaries"
	// summariesCode versions the transcript rules and output handling below;
	// summaryPrompt versions summaryInstructions. Bump either to rebuild.
	summariesCode = "1"
	summaryPrompt = "1"

	transcriptChars  = 24000 // about 6–8k tokens: fits a small model's context with room to answer
	eventChars       = 2000  // per message in the transcript
	toolArgChars     = 200   // per tool call's arguments
	summaryChars     = 1200
	maxTopics        = 8
	topicChars       = 40
	summaryMaxTokens = 400
)

const summaryInstructions = `You write index entries for a memory of past conversations. Read the conversation and reply with one JSON object and nothing else:
{"title": "...", "summary": "...", "topics": ["..."]}
- title: what the conversation was about, at most 10 words.
- summary: 2 to 4 sentences. Say what the user asked for or talked about, what was done or decided, and the specific details someone might ask about later: names, numbers, dates, places, preferences, file names, errors.
- topics: up to 5 short keywords.
Write in the language of the conversation. Do not add details that are not in it.`

// Chatter is a chat completion endpoint; *llm.Client implements it.
type Chatter interface {
	Chat(ctx context.Context, r llm.Request) (string, error)
}

// SummaryOptions configures a Summarizer.
type SummaryOptions struct {
	Model  string        // model id sent to the endpoint; part of the projection version
	Idle   time.Duration // a session this long without events is summarized; 15 min when 0
	Retry  time.Duration // wait before retrying a session whose summary failed; 10 min when 0
	Now    func() time.Time
	Logger *slog.Logger
}

// Summarizer maintains l1_session_summaries. Run is not safe for concurrent
// use; two Summarizers on one store are (each write re-checks the state).
type Summarizer struct {
	p      *Projector // shared transaction and generation bookkeeping
	model  Chatter
	opts   SummaryOptions
	failed map[string]time.Time // session id → do not retry before
}

// NewSummarizer returns a Summarizer writing through w and calling model.
func NewSummarizer(w Writer, model Chatter, opts SummaryOptions) *Summarizer {
	if opts.Idle <= 0 {
		opts.Idle = 15 * time.Minute
	}
	if opts.Retry <= 0 {
		opts.Retry = 10 * time.Minute
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	p := New(w, Options{Now: opts.Now, Logger: opts.Logger})
	return &Summarizer{p: p, model: model, opts: opts, failed: map[string]time.Time{}}
}

type summaries struct{}

func (summaries) name() string     { return summariesName }
func (summaries) tables() []string { return []string{"l1_session_summaries"} }

// Name is the projection's name.
func (s *Summarizer) Name() string { return summariesName }

// Version is the projection version: code, prompt and model (§9.3), so a
// new model or prompt rebuilds the projection.
func (s *Summarizer) Version() string {
	return summariesCode + "/p" + summaryPrompt + "/" + s.opts.Model
}

// SummaryResult reports one Run.
type SummaryResult struct {
	Result
	Summarized int `json:"summarized"`  // summary rows written
	ModelCalls int `json:"model_calls"` // the rest came from llm_cache
	Failed     int `json:"failed"`      // sessions left for a later run
}

// Run summarizes every session that is due, starting or finishing a rebuild
// first when the version changed or rebuild is set. When nothing is left to
// do it advances the watermark (or switches a finished build in), so health
// shows lag 0 once every idle session has a current summary.
func (s *Summarizer) Run(ctx context.Context, rebuild bool) (SummaryResult, error) {
	ver := s.Version()
	res := SummaryResult{Result: Result{Name: summariesName, Version: ver}}
	var st state
	if err := s.p.tx(ctx, func(ctx context.Context, w *txn) (err error) {
		st, err = readState(ctx, w.tx, summariesName)
		return err
	}); err != nil {
		return res, err
	}
	building := st.status == "building" && st.buildingVersion.String == ver
	if rebuild || (!building && st.version != ver) || (st.status == "building" && !building) {
		if err := s.p.startBuild(ctx, summaries{}, ver); err != nil {
			return res, err
		}
		res.Rebuilt = true
	}

	var (
		gen, maxID int64
		due        []dueSession
	)
	if err := s.p.tx(ctx, func(ctx context.Context, w *txn) (err error) {
		if st, err = readState(ctx, w.tx, summariesName); err != nil {
			return err
		}
		building = st.status == "building"
		gen = st.active
		if building {
			gen = st.building.Int64
		}
		if err := w.tx.QueryRowContext(ctx, `SELECT coalesce(max(id), 0) FROM events`).Scan(&maxID); err != nil {
			return err
		}
		due, err = s.dueSessions(ctx, w.tx, gen)
		return err
	}); err != nil {
		return res, err
	}
	if !building && st.version != ver {
		return res, nil // another process runs a different version: not ours to update
	}

	now := s.opts.Now()
	left := 0
	for _, d := range due {
		if ctx.Err() != nil {
			return res, ctx.Err()
		}
		if now.Before(s.failed[d.sessionID]) {
			left++
			continue
		}
		wrote, called, err := s.summarize(ctx, gen, d)
		if called {
			res.ModelCalls++
		}
		var mf modelFailure
		if errors.As(err, &mf) { // errors.As finds a modelFailure anywhere in the wrapped chain
			s.opts.Logger.WarnContext(ctx, "session summary failed; will retry", "session", d.sessionID, "err", mf.err)
			s.failed[d.sessionID] = now.Add(s.opts.Retry)
			res.Failed++
			left++
			continue
		}
		if err != nil {
			return res, err
		}
		delete(s.failed, d.sessionID)
		if wrote {
			res.Summarized++
		}
	}

	err := s.p.tx(ctx, func(ctx context.Context, w *txn) error {
		cur, err := readState(ctx, w.tx, summariesName)
		if err != nil {
			return err
		}
		res.Generation, res.Watermark = cur.active, cur.watermark
		if left > 0 {
			return nil
		}
		switch {
		case building && cur.status == "building" && cur.building.Int64 == gen:
			s.opts.Logger.InfoContext(ctx, "projection rebuild switched in", "projection", summariesName, "generation", gen)
			res.Generation, res.Watermark = gen, maxID
			return w.exec(ctx, `UPDATE projection_state SET active_generation = building_generation,
				version = building_version, watermark = ?, building_generation = NULL, building_version = NULL,
				building_watermark = NULL, status = 'active', updated_at = ? WHERE projection = ?`, maxID, w.now, summariesName)
		case !building && cur.status == "active" && cur.active == gen && cur.version == ver && maxID > cur.watermark:
			res.Watermark = maxID
			return w.exec(ctx, `UPDATE projection_state SET watermark = ?, updated_at = ? WHERE projection = ?`,
				maxID, w.now, summariesName)
		}
		return nil
	})
	if err != nil {
		return res, err
	}
	if building && left == 0 {
		err = s.p.dropOldGenerations(ctx, summaries{})
	}
	return res, err
}

type dueSession struct {
	sessionID, lastEventID, startedAt string
}

// dueSessions lists sessions that need a summary in gen: idle (or ended),
// with at least one public message, and with no current summary.
func (s *Summarizer) dueSessions(ctx context.Context, tx *sql.Tx, gen int64) ([]dueSession, error) {
	cutoff := s.opts.Now().Add(-s.opts.Idle).UTC().Format("2006-01-02T15:04:05.000000Z")
	rows, err := tx.QueryContext(ctx, `SELECT s.session_id, s.last_event_id, s.started_at FROM sessions s
		LEFT JOIN l1_session_summaries ss ON ss.generation = ? AND ss.session_id = s.session_id
		WHERE (ss.session_id IS NULL OR ss.stale = 1 OR ss.as_of_event_id < s.last_event_id)
		  AND (s.last_event_at <= ? OR EXISTS (SELECT 1 FROM events e
		        WHERE e.session_id = s.session_id AND e.kind = 'session_end'))
		  AND EXISTS (SELECT 1 FROM events e WHERE e.session_id = s.session_id
		        AND e.kind = 'message' AND e.internal = 0 AND e.redacted = 0)
		ORDER BY s.last_event_at, s.session_id`, gen, cutoff)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []dueSession
	for rows.Next() {
		var d dueSession
		if err := rows.Scan(&d.sessionID, &d.lastEventID, &d.startedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// modelFailure marks an error from the model or its reply, as opposed to
// the store: the session is retried later and the run goes on.
type modelFailure struct{ err error }

func (m modelFailure) Error() string { return m.err.Error() }

// summaryOut is a summary as cached in llm_cache.output.
type summaryOut struct {
	Title   string   `json:"title"`
	Summary string   `json:"summary"`
	Topics  []string `json:"topics"`
}

// summarize writes one session's summary into gen, from llm_cache when the
// input is unchanged, else from the model.
func (s *Summarizer) summarize(ctx context.Context, gen int64, d dueSession) (wrote, called bool, err error) {
	var (
		in  transcript
		out summaryOut
		hit bool
	)
	err = s.p.tx(ctx, func(ctx context.Context, w *txn) error {
		var terr error
		if in, terr = s.transcript(ctx, w.tx, d); terr != nil {
			return terr
		}
		var cached sql.NullString
		terr = w.tx.QueryRowContext(ctx, `SELECT output FROM llm_cache WHERE input_hash = ?`, in.hash).Scan(&cached)
		if terr != nil && !errors.Is(terr, sql.ErrNoRows) {
			return terr
		}
		// A miss, or an unreadable entry (then summarized afresh and overwritten).
		if !cached.Valid || json.Unmarshal([]byte(cached.String), &out) != nil {
			return nil //nolint:nilerr // a bad cache entry is not an error: the model is asked again
		}
		hit = true
		wrote, terr = s.write(ctx, w, gen, d, in, out, "")
		return terr
	})
	if err != nil || hit {
		return wrote, false, err
	}

	reply, err := s.model.Chat(ctx, llm.Request{
		Model: s.opts.Model, MaxTokens: summaryMaxTokens, JSON: true,
		Messages: []llm.Message{
			{Role: "system", Content: summaryInstructions},
			{Role: "user", Content: in.text},
		},
	})
	if err != nil {
		if ctx.Err() != nil {
			return false, true, ctx.Err()
		}
		return false, true, modelFailure{err}
	}
	if out, err = parseSummary(reply); err != nil {
		return false, true, modelFailure{err}
	}
	cached, _ := json.Marshal(out)
	err = s.p.tx(ctx, func(ctx context.Context, w *txn) error {
		wrote, err = s.write(ctx, w, gen, d, in, out, string(cached))
		return err
	})
	return wrote, true, err
}

// write stores a summary row, its provenance and (when cache is set) the
// llm_cache entry. It writes nothing if gen is no longer in use or a source
// event was redacted after the transcript was read: a summary of redacted
// content must never be served (§9.5).
func (s *Summarizer) write(ctx context.Context, w *txn, gen int64, d dueSession, in transcript, out summaryOut, cache string) (bool, error) {
	var live int
	if err := w.tx.QueryRowContext(ctx, `SELECT count(*) FROM projection_state WHERE projection = ?
		AND (active_generation = ? OR building_generation = ?)`, summariesName, gen, gen).Scan(&live); err != nil {
		return false, err
	}
	if live == 0 {
		return false, nil
	}
	ids, _ := json.Marshal(in.sources)
	var redacted int
	if err := w.tx.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE redacted = 1
		AND event_id IN (SELECT value FROM json_each(?))`, string(ids)).Scan(&redacted); err != nil {
		return false, err
	}
	if redacted > 0 {
		return false, nil
	}
	if cache != "" {
		if err := w.exec(ctx, `INSERT INTO llm_cache (input_hash, projection, model, output, created_at) VALUES (?, ?, ?, ?, ?)
			ON CONFLICT (input_hash) DO UPDATE SET output = excluded.output, created_at = excluded.created_at`,
			in.hash, summariesName, s.opts.Model, cache, w.now); err != nil {
			return false, err
		}
		if err := w.exec(ctx, `INSERT OR IGNORE INTO llm_cache_sources (input_hash, event_id)
			SELECT ?, value FROM json_each(?)`, in.hash, string(ids)); err != nil {
			return false, err
		}
	}
	var title, topics any // nil writes NULL
	if out.Title != "" {
		title = out.Title
	}
	if len(out.Topics) > 0 {
		b, _ := json.Marshal(out.Topics)
		topics = string(b)
	}
	if err := w.exec(ctx, `INSERT INTO l1_session_summaries (generation, session_id, title, summary, topics, input_hash,
			as_of_event_id, stale, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, 0, ?)
		ON CONFLICT (generation, session_id) DO UPDATE SET title = excluded.title, summary = excluded.summary,
			topics = excluded.topics, input_hash = excluded.input_hash, as_of_event_id = excluded.as_of_event_id,
			stale = 0, created_at = excluded.created_at`,
		gen, d.sessionID, title, out.Summary, topics, in.hash, d.lastEventID, w.now); err != nil {
		return false, err
	}
	if err := w.exec(ctx, `DELETE FROM provenance WHERE projection = ? AND generation = ? AND derived_key = ?`,
		summariesName, gen, d.sessionID); err != nil {
		return false, err
	}
	return true, w.exec(ctx, `INSERT INTO provenance (projection, generation, derived_key, event_id)
		SELECT ?, ?, ?, value FROM json_each(?)`, summariesName, gen, d.sessionID, string(ids))
}

// transcript is what the model reads for one session.
type transcript struct {
	text    string
	sources []string // event ids in the text, in order
	hash    string   // llm_cache key (§9.4)
}

// transcript renders a session's public messages and tool calls, one line
// each, cut to eventChars. When the whole does not fit transcriptChars it
// keeps the first third and as much of the end as fits, and says how many
// events it left out.
func (s *Summarizer) transcript(ctx context.Context, tx *sql.Tx, d dueSession) (transcript, error) {
	rows, err := tx.QueryContext(ctx, `SELECT event_id, actor, kind, name, content, payload FROM events
		WHERE session_id = ? AND kind IN ('message', 'tool_call') AND internal = 0 AND redacted = 0
		ORDER BY seq`, d.sessionID)
	if err != nil {
		return transcript{}, err
	}
	defer func() { _ = rows.Close() }()
	type line struct{ id, text string }
	var lines []line
	total := 0
	for rows.Next() {
		var (
			id, actor, kind        string
			name, content, payload sql.NullString
		)
		if err := rows.Scan(&id, &actor, &kind, &name, &content, &payload); err != nil {
			return transcript{}, err
		}
		var text string
		if kind == "message" {
			if c := shorten(content.String, eventChars); c != "" {
				text = "[" + actor + "] " + c
			}
		} else {
			text = "[tool call] " + name.String
			if args := argsOf(payload); args != nil {
				b, _ := json.Marshal(args)
				text += " " + shorten(string(b), toolArgChars)
			}
		}
		if text != "" {
			lines = append(lines, line{id, text})
			total += len(text) + 2
		}
	}
	if err := rows.Err(); err != nil {
		return transcript{}, err
	}

	keep := lines
	omitted := 0
	if total > transcriptChars {
		var head, tail []line
		size := 0
		for _, l := range lines {
			if size+len(l.text)+2 > transcriptChars/3 {
				break
			}
			head = append(head, l)
			size += len(l.text) + 2
		}
		for i := len(lines) - 1; i >= len(head); i-- {
			if size+len(lines[i].text)+2 > transcriptChars-100 {
				break
			}
			tail = append(tail, lines[i])
			size += len(lines[i].text) + 2
		}
		for i, j := 0, len(tail)-1; i < j; i, j = i+1, j-1 {
			tail[i], tail[j] = tail[j], tail[i]
		}
		omitted = len(lines) - len(head) - len(tail)
		keep = append(make([]line, 0, len(head)+len(tail)+1), head...)
		if omitted > 0 {
			keep = append(keep, line{text: fmt.Sprintf("[… %d events left out …]", omitted)})
		}
		keep = append(keep, tail...)
	}

	var b strings.Builder
	header := "Conversation started " + d.startedAt
	b.WriteString(header)
	h := sha256.New()
	for _, part := range []string{summariesName, s.Version(), header} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	var sources []string
	for _, l := range keep {
		b.WriteString("\n\n")
		b.WriteString(l.text)
		if l.id == "" {
			continue // the omission marker
		}
		sources = append(sources, l.id)
		sum := sha256.Sum256([]byte(l.text))
		h.Write([]byte(l.id))
		h.Write([]byte{0})
		h.Write([]byte(hex.EncodeToString(sum[:])))
		h.Write([]byte{0})
	}
	return transcript{text: b.String(), sources: sources, hash: hex.EncodeToString(h.Sum(nil))}, nil
}

// parseSummary reads the model's reply: the first JSON object in it, after
// any <think> block or code fence.
func parseSummary(reply string) (summaryOut, error) {
	if i := strings.LastIndex(reply, "</think>"); i >= 0 {
		reply = reply[i+len("</think>"):]
	}
	start, end := strings.Index(reply, "{"), strings.LastIndex(reply, "}")
	if start < 0 || end < start {
		return summaryOut{}, fmt.Errorf("no JSON object in the reply: %.200q", reply)
	}
	var raw struct {
		Title   string          `json:"title"`
		Summary string          `json:"summary"`
		Topics  json.RawMessage `json:"topics"`
	}
	if err := json.Unmarshal([]byte(reply[start:end+1]), &raw); err != nil {
		return summaryOut{}, fmt.Errorf("reply is not the expected JSON: %w", err)
	}
	out := summaryOut{Title: cleanTitle(raw.Title), Summary: shorten(raw.Summary, summaryChars)}
	if out.Summary == "" {
		return summaryOut{}, errors.New("reply has no summary")
	}
	var topics []string
	_ = json.Unmarshal(raw.Topics, &topics) // topics are optional; a malformed list is dropped
	for _, t := range topics {
		if t = shorten(t, topicChars); t != "" && len(out.Topics) < maxTopics {
			out.Topics = append(out.Topics, t)
		}
	}
	return out, nil
}
