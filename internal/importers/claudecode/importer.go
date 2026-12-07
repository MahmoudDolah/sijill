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
	Append(ctx context.Context, events []store.Event) ([]store.AppendResult, error)
}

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
		warned: map[string]bool{},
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
			return nil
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

	evs := make([]store.Event, len(res.events))
	for i, p := range res.events {
		evs[i] = p.Event
		if p.ParentToolUseID != "" {
			evs[i].ParentID = im.callIDs[p.ParentToolUseID] // empty when the call was never seen
		}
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

	results, err := im.store.Append(ctx, evs)
	if errors.Is(err, store.ErrInvalidArgument) {
		im.report.Invalid++
		im.report.warn(im.opts.Logger, fmt.Sprintf("%s:%d: record %s rejected: %v", filepath.Base(path), lineNo, rec.UUID, err))
		if res.events[0].Event.Kind == "session_start" {
			im.mapper.started[res.events[0].Event.SessionID] = false // let the next record carry it
		}
		return nil
	}
	if err != nil {
		return err
	}
	im.count(res.events)
	for i, ar := range results {
		if ar.Duplicate {
			im.report.Duplicates++
		} else {
			im.report.Written++
		}
		if id := res.events[i].ToolUseID; id != "" {
			im.callIDs[id] = ar.EventID // the original id on a re-import, so parents still resolve
		}
	}
	return nil
}

func (im *Importer) count(evs []pending) {
	for _, p := range evs {
		im.report.Events[p.Event.Kind]++
		im.sessions[p.Event.SessionID] = true
	}
}
