package claudecode

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/MahmoudDolah/sijill/internal/store"
)

// Appender is the store method the importer needs.
type Appender interface {
	AppendLinked(ctx context.Context, events []store.LinkedEvent) ([]store.AppendResult, error)
}

// batchRecords is how many transcript records the importer writes per
// transaction. One transaction per record made an import of a large
// history spend most of its time committing (review M4).
const batchRecords = 500

// Options configures an import.
type Options struct {
	// DryRun maps everything and reports counts without writing.
	DryRun bool
	Logger *slog.Logger // defaults to slog.Default()
}

// maxWarnings caps the warnings kept in a Report; WarningCount has the total.
const maxWarnings = 50

// Report says what an import did, or would do in a dry run.
type Report struct {
	Files        int            `json:"files"`
	Records      int            `json:"records"`
	Sessions     int            `json:"sessions"`
	Events       map[string]int `json:"events"`     // mapped events by kind
	Written      int            `json:"written"`    // newly stored (0 in a dry run)
	Duplicates   int            `json:"duplicates"` // already in the store
	Skipped      map[string]int `json:"skipped"`    // records and blocks not imported, by reason
	Malformed    int            `json:"malformed"`  // lines that are not JSON
	Invalid      int            `json:"invalid"`    // records whose events the store rejected
	Warnings     []string       `json:"warnings"`
	WarningCount int            `json:"warning_count"`
	DryRun       bool           `json:"dry_run"`
}

func (r *Report) warn(log *slog.Logger, msg string) {
	r.WarningCount++
	if len(r.Warnings) < maxWarnings {
		r.Warnings = append(r.Warnings, msg)
	}
	log.Warn("claude-code import", "warning", msg)
}

// Importer reads transcripts and appends events. Source files are only
// ever opened for reading (CLAUDE.md invariant 7).
type Importer struct {
	store    Appender
	opts     Options
	mapper   *mapper
	callIDs  map[string]string // tool_use id -> tool_call event id, for parent_id
	batch    []batched         // mapped records not written yet
	queued   map[string]string // tool_use id -> session, for calls in batch
	sessions map[string]bool
	warned   map[string]bool // warnings already given, so each kind is reported once
	report   Report
}

// New returns an importer. st may be nil for a dry run.
func New(st Appender, opts Options) *Importer {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Importer{
		store: st, opts: opts, mapper: newMapper(), callIDs: map[string]string{}, sessions: map[string]bool{},
		queued: map[string]string{}, warned: map[string]bool{},
		report: Report{Events: map[string]int{}, Skipped: map[string]int{}, Warnings: []string{}, DryRun: opts.DryRun},
	}
}

// Files returns the transcript files under paths: each path is a .jsonl
// file or a directory searched recursively, in lexical order.
func Files(paths []string) ([]string, error) {
	var files []string
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			files = append(files, p)
			continue
		}
		err = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() && strings.HasSuffix(d.Name(), ".jsonl") {
				files = append(files, path)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	slices.Sort(files)
	return slices.Compact(files), nil // Compact drops adjacent duplicates, so overlapping paths count once
}

// ImportFiles imports each file in order and returns the report.
func (im *Importer) ImportFiles(ctx context.Context, files []string) (Report, error) {
	for _, f := range files {
		if err := im.importFile(ctx, f); err != nil {
			return im.report, fmt.Errorf("%s: %w", f, err)
		}
	}
	im.report.Sessions = len(im.sessions)
	return im.report, nil
}

func (im *Importer) importFile(ctx context.Context, path string) error {
	f, err := os.Open(path) //nolint:gosec // G304: reading the files the user named is the point; read-only
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	im.report.Files++

	// bufio.Reader rather than Scanner: a transcript line holding a large
	// tool result can exceed any fixed Scanner buffer.
	r := bufio.NewReader(f)
	for lineNo := 1; ; lineNo++ {
		line, err := r.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			if ierr := im.importLine(ctx, path, lineNo, line); ierr != nil {
				return ierr
			}
		}
		if errors.Is(err, io.EOF) {
			return im.flush(ctx) // each file ends its batch, so an error names the file it came from
		}
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

func (im *Importer) importLine(ctx context.Context, path string, lineNo int, line []byte) error {
	im.report.Records++
	var rec record
	if err := json.Unmarshal(line, &rec); err != nil {
		im.report.Malformed++
		im.report.warn(im.opts.Logger, fmt.Sprintf("%s:%d: not a JSON record: %v", filepath.Base(path), lineNo, err))
		return nil
	}
	res := im.mapper.mapRecord(rec)
	for _, s := range res.skipped {
		im.report.Skipped[s]++
	}
	if res.warning != "" && !im.warned[res.warning] { // once per kind; Skipped has the counts
		im.warned[res.warning] = true
		im.report.warn(im.opts.Logger, fmt.Sprintf("%s:%d: %s (further ones are counted, not listed)", filepath.Base(path), lineNo, res.warning))
	}
	if len(res.events) == 0 {
		return nil
	}

	if im.opts.DryRun {
		im.count(res.events)
		for _, p := range res.events {
			if p.ToolUseID != "" {
				im.callIDs[p.ToolUseID] = "dry-run"
			}
		}
		return nil
	}

	// A result whose call waits in the batch under another session cannot
	// be resolved inside the transaction (that lookup is per session):
	// write the batch first, so the call has an id.
	for _, p := range res.events {
		if sid, ok := im.queued[p.ParentToolUseID]; ok && p.ParentToolUseID != "" && sid != p.Event.SessionID {
			if err := im.flush(ctx); err != nil {
				return err
			}
			break
		}
	}
	im.batch = append(im.batch, batched{path: path, lineNo: lineNo, rec: rec, events: res.events})
	for _, p := range res.events {
		if p.ToolUseID != "" {
			im.queued[p.ToolUseID] = p.Event.SessionID
		}
	}
	if len(im.batch) >= batchRecords {
		return im.flush(ctx)
	}
	return nil
}

// batched is one mapped record waiting to be written.
type batched struct {
	path   string
	lineNo int
	rec    record
	events []pending
}

// flush writes the batched records in one transaction. If the store
// rejects any event, nothing of the batch is written, and the records are
// written one by one instead, so only the invalid ones are skipped.
func (im *Importer) flush(ctx context.Context) error {
	if len(im.batch) == 0 {
		return nil
	}
	batch := im.batch
	im.batch = nil
	clear(im.queued)
	results, err := im.store.AppendLinked(ctx, im.linked(batch))
	if errors.Is(err, store.ErrInvalidArgument) {
		return im.writeEach(ctx, batch)
	}
	if err != nil {
		return err
	}
	im.done(batch, results)
	return nil
}

// writeEach writes records one transaction each and skips invalid ones.
// When an invalid record carried its session's session_start, the
// session's next record gets one built from that record instead, as the
// mapper would have done.
func (im *Importer) writeEach(ctx context.Context, batch []batched) error {
	unstarted := map[string]bool{} // sessions whose session_start was in a rejected record
	for _, b := range batch {
		sid := b.events[0].Event.SessionID
		if unstarted[sid] && b.events[0].Event.Kind != "session_start" {
			b.events = append([]pending{sessionStart(b.rec, sid)}, b.events...)
		}
		delete(unstarted, sid)
		results, err := im.store.AppendLinked(ctx, im.linked([]batched{b}))
		if errors.Is(err, store.ErrInvalidArgument) {
			im.report.Invalid++
			im.report.warn(im.opts.Logger, fmt.Sprintf("%s:%d: record %s rejected: %v", filepath.Base(b.path), b.lineNo, b.rec.UUID, err))
			if b.events[0].Event.Kind == "session_start" {
				unstarted[sid] = true
			}
			continue
		}
		if err != nil {
			return err
		}
		im.done([]batched{b}, results)
	}
	for sid := range unstarted {
		im.mapper.started[sid] = false // no later record in the batch took it: let the next one carry it
	}
	return nil
}

// linked turns batched records into store events. A result's parent is
// the id of its call when that is already written; when the call is in
// the same batch, the store resolves it in the transaction.
func (im *Importer) linked(batch []batched) []store.LinkedEvent {
	var out []store.LinkedEvent
	inBatch := map[string]bool{}
	for _, b := range batch {
		for _, p := range b.events {
			ev := store.LinkedEvent{Event: p.Event}
			if id := p.ParentToolUseID; id != "" {
				if callID, ok := im.callIDs[id]; ok {
					ev.ParentID = callID
				} else if inBatch[id] {
					ev.ParentToolCallID = id
				} // else the call was never seen: no parent
			}
			if p.ToolUseID != "" {
				inBatch[p.ToolUseID] = true
			}
			out = append(out, ev)
		}
	}
	return out
}

// done counts written records and remembers their calls' event ids.
// results are in the order of the batch's events.
func (im *Importer) done(batch []batched, results []store.AppendResult) {
	i := 0
	for _, b := range batch {
		im.count(b.events)
		for _, p := range b.events {
			ar := results[i]
			i++
			if ar.Duplicate {
				im.report.Duplicates++
			} else {
				im.report.Written++
			}
			if p.ToolUseID != "" {
				im.callIDs[p.ToolUseID] = ar.EventID // the original id on a re-import, so parents still resolve
			}
		}
	}
}

func (im *Importer) count(evs []pending) {
	for _, p := range evs {
		im.report.Events[p.Event.Kind]++
		im.sessions[p.Event.SessionID] = true
	}
}
