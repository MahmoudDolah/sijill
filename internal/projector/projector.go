// Package projector maintains the deterministic projections of SPEC §9:
// l1_entities, l1_session_titles and l0_facts. Each projection follows the
// log through a watermark, writes into a generation, and is rebuilt into a
// fresh generation when its version changes or on request.
package projector

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// DefaultBatch is the reference batch size (§9.2).
const DefaultBatch = 500

// Writer runs a write transaction; *store.Store implements it.
type Writer interface {
	WriteTx(ctx context.Context, fn func(ctx context.Context, tx *sql.Tx) error) error
}

// event is one log row as the projections read it.
type event struct {
	id                     int64
	eventID, sessionID     string
	seq                    int64
	ts, actor, kind        string
	name, content, payload sql.NullString
	internal, redacted     bool
}

// public reports whether projections may read the event (§9.1).
func (e event) public() bool { return !e.internal && !e.redacted }

// named is what generation bookkeeping needs to know about a projection.
type named interface {
	name() string
	tables() []string // tables with a generation column
}

// projection is one deterministic projection.
type projection interface {
	named
	version() string
	// apply processes events, in log order, into generation gen.
	apply(ctx context.Context, w *txn, gen int64, evs []event) error
	// repair recomputes rows a redaction invalidated, from events up to watermark (§9.5).
	repair(ctx context.Context, w *txn, gen, watermark int64) error
}

// txn is a transaction plus what the projections share.
type txn struct {
	tx  *sql.Tx
	now string
}

func (w *txn) exec(ctx context.Context, q string, args ...any) error {
	_, err := w.tx.ExecContext(ctx, q, args...)
	return err
}

// Options configures a Projector.
type Options struct {
	Batch  int              // events per transaction; DefaultBatch when 0
	Now    func() time.Time // for updated_at; time.Now when nil
	Logger *slog.Logger
	// Versions overrides projection versions, by name. Tests use it to
	// simulate a code change; production leaves it nil.
	Versions map[string]string
}

// Projector runs the projections over one store.
type Projector struct {
	w     Writer
	opts  Options
	projs []projection
	log   *slog.Logger
}

// New returns a Projector over w.
func New(w Writer, opts Options) *Projector {
	if opts.Batch <= 0 {
		opts.Batch = DefaultBatch
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	return &Projector{w: w, opts: opts, log: opts.Logger,
		projs: []projection{entities{}, titles{}, facts{}}}
}

// Names lists the projections this package maintains.
func (p *Projector) Names() []string {
	out := make([]string, len(p.projs))
	for i, pr := range p.projs {
		out[i] = pr.name()
	}
	return out
}

func (p *Projector) version(pr projection) string {
	if v, ok := p.opts.Versions[pr.name()]; ok {
		return v
	}
	return pr.version()
}

// Result reports one projection's run.
type Result struct {
	Name       string `json:"name"`
	Version    string `json:"version"`
	Generation int64  `json:"generation"`
	Watermark  int64  `json:"watermark"`
	Processed  int    `json:"processed"` // events read, including skipped internal or redacted ones
	Rebuilt    bool   `json:"rebuilt"`
}

// Run brings every projection up to date: it finishes or starts a rebuild
// where the version changed (or rebuild names it), then repairs invalidated
// rows and catches up with the log.
func (p *Projector) Run(ctx context.Context, rebuild ...string) ([]Result, error) {
	force := map[string]bool{}
	for _, n := range rebuild {
		force[n] = true
	}
	var out []Result
	for _, pr := range p.projs {
		r, err := p.runOne(ctx, pr, force[pr.name()])
		if err != nil {
			return out, fmt.Errorf("projection %s: %w", pr.name(), err)
		}
		out = append(out, r)
	}
	return out, nil
}

// state is a projection_state row.
type state struct {
	version                     string
	active, watermark           int64
	building, buildingWatermark sql.NullInt64
	buildingVersion             sql.NullString
	status                      string
}

func readState(ctx context.Context, tx *sql.Tx, name string) (state, error) {
	var s state
	err := tx.QueryRowContext(ctx, `SELECT version, active_generation, watermark, building_generation,
		building_version, building_watermark, status FROM projection_state WHERE projection = ?`, name).
		Scan(&s.version, &s.active, &s.watermark, &s.building, &s.buildingVersion, &s.buildingWatermark, &s.status)
	if errors.Is(err, sql.ErrNoRows) {
		return s, fmt.Errorf("no projection_state row for %s", name)
	}
	return s, err
}

func (p *Projector) runOne(ctx context.Context, pr projection, force bool) (Result, error) {
	res := Result{Name: pr.name(), Version: p.version(pr)}
	var st state
	if err := p.tx(ctx, func(ctx context.Context, w *txn) (err error) {
		st, err = readState(ctx, w.tx, pr.name())
		return err
	}); err != nil {
		return res, err
	}
	building := st.status == "building" && st.buildingVersion.String == res.Version
	if force || (!building && st.version != res.Version) || (st.status == "building" && !building) {
		if err := p.startBuild(ctx, pr, res.Version); err != nil {
			return res, err
		}
		building = true
	}
	if building {
		n, err := p.build(ctx, pr)
		res.Processed += n
		if err != nil {
			return res, err
		}
		res.Rebuilt = true
		if err := p.dropOldGenerations(ctx, pr); err != nil {
			return res, err
		}
	}
	n, gen, wm, err := p.catchUp(ctx, pr)
	res.Processed += n
	res.Generation, res.Watermark = gen, wm
	return res, err
}

func (p *Projector) tx(ctx context.Context, fn func(ctx context.Context, w *txn) error) error {
	now := p.opts.Now().UTC().Format("2006-01-02T15:04:05.000000Z")
	return p.w.WriteTx(ctx, func(ctx context.Context, tx *sql.Tx) error {
		return fn(ctx, &txn{tx: tx, now: now})
	})
}

// startBuild opens a new building generation (§9.3).
func (p *Projector) startBuild(ctx context.Context, pr named, version string) error {
	return p.tx(ctx, func(ctx context.Context, w *txn) error {
		var top int64
		q := `SELECT max(coalesce(active_generation, 0), coalesce(building_generation, 0)) FROM projection_state WHERE projection = ?`
		if err := w.tx.QueryRowContext(ctx, q, pr.name()).Scan(&top); err != nil {
			return err
		}
		for _, t := range pr.tables() {
			var g sql.NullInt64
			if err := w.tx.QueryRowContext(ctx, `SELECT max(generation) FROM `+t).Scan(&g); err != nil { //nolint:gosec // table names are constants
				return err
			}
			top = max(top, g.Int64)
		}
		gen := top + 1
		p.log.InfoContext(ctx, "projection rebuild started", "projection", pr.name(), "version", version, "generation", gen)
		return w.exec(ctx, `UPDATE projection_state SET building_generation = ?, building_version = ?,
			building_watermark = 0, status = 'building', updated_at = ? WHERE projection = ?`, gen, version, w.now, pr.name())
	})
}

// build processes the whole log into the building generation, then
// switches it in, in the same transaction as the last batch (§9.3).
func (p *Projector) build(ctx context.Context, pr projection) (int, error) {
	total := 0
	for {
		done := false
		err := p.tx(ctx, func(ctx context.Context, w *txn) error {
			st, err := readState(ctx, w.tx, pr.name())
			if err != nil {
				return err
			}
			if st.status != "building" {
				done = true // another process finished it
				return nil
			}
			gen, from := st.building.Int64, st.buildingWatermark.Int64
			evs, err := fetch(ctx, w.tx, from, p.opts.Batch)
			if err != nil {
				return err
			}
			if err := pr.apply(ctx, w, gen, evs); err != nil {
				return err
			}
			total += len(evs)
			last := from
			if len(evs) > 0 {
				last = evs[len(evs)-1].id
			}
			if len(evs) == p.opts.Batch {
				return w.exec(ctx, `UPDATE projection_state SET building_watermark = ?, updated_at = ? WHERE projection = ?`,
					last, w.now, pr.name())
			}
			// Caught up: switch generations atomically. Readers see the old
			// generation until this commits, and the whole new one after.
			done = true
			p.log.InfoContext(ctx, "projection rebuild switched in", "projection", pr.name(), "generation", gen)
			return w.exec(ctx, `UPDATE projection_state SET active_generation = building_generation,
				version = building_version, watermark = ?, building_generation = NULL, building_version = NULL,
				building_watermark = NULL, status = 'active', updated_at = ? WHERE projection = ?`, last, w.now, pr.name())
		})
		if err != nil || done {
			return total, err
		}
	}
}

// dropOldGenerations deletes rows of every generation but the active one.
func (p *Projector) dropOldGenerations(ctx context.Context, pr named) error {
	return p.tx(ctx, func(ctx context.Context, w *txn) error {
		st, err := readState(ctx, w.tx, pr.name())
		if err != nil || st.status == "building" {
			return err // a new build started meanwhile: leave its rows alone
		}
		for _, t := range pr.tables() {
			if err := w.exec(ctx, `DELETE FROM `+t+` WHERE generation <> ?`, st.active); err != nil { //nolint:gosec // constant table names
				return err
			}
		}
		return w.exec(ctx, `DELETE FROM provenance WHERE projection = ? AND generation <> ?`, pr.name(), st.active)
	})
}

// catchUp repairs invalidated rows and processes new events into the
// active generation. A projection that is being rebuilt by another process
// is left alone.
func (p *Projector) catchUp(ctx context.Context, pr projection) (int, int64, int64, error) {
	total := 0
	var gen, wm int64
	repaired := false
	for {
		more := false
		err := p.tx(ctx, func(ctx context.Context, w *txn) error {
			st, err := readState(ctx, w.tx, pr.name())
			if err != nil {
				return err
			}
			gen, wm = st.active, st.watermark
			if st.status != "active" || st.version != p.version(pr) {
				return nil // not ours to update: an older version, or a build in progress
			}
			if !repaired {
				if err := pr.repair(ctx, w, st.active, st.watermark); err != nil {
					return err
				}
				repaired = true
			}
			evs, err := fetch(ctx, w.tx, st.watermark, p.opts.Batch)
			if err != nil || len(evs) == 0 {
				return err
			}
			if err := pr.apply(ctx, w, st.active, evs); err != nil {
				return err
			}
			total += len(evs)
			wm = evs[len(evs)-1].id
			more = len(evs) == p.opts.Batch
			// Re-read above and advanced here, in one transaction (§9.2).
			return w.exec(ctx, `UPDATE projection_state SET watermark = ?, updated_at = ? WHERE projection = ?`, wm, w.now, pr.name())
		})
		if err != nil || !more {
			return total, gen, wm, err
		}
	}
}

// fetch reads up to n events after log position from.
func fetch(ctx context.Context, tx *sql.Tx, from int64, n int) ([]event, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, event_id, session_id, seq, ts, actor, kind, name, content, payload,
		internal, redacted FROM events WHERE id > ? ORDER BY id LIMIT ?`, from, n)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []event
	for rows.Next() {
		var e event
		if err := rows.Scan(&e.id, &e.eventID, &e.sessionID, &e.seq, &e.ts, &e.actor, &e.kind, &e.name, &e.content,
			&e.payload, &e.internal, &e.redacted); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// argsOf decodes a tool call's arguments when they are a JSON object.
func argsOf(payload sql.NullString) map[string]any {
	if !payload.Valid {
		return nil
	}
	var p struct {
		Arguments map[string]any `json:"arguments"`
	}
	if json.Unmarshal([]byte(payload.String), &p) != nil {
		return nil
	}
	return p.Arguments
}
