// Package sqlguard runs model-written SQL against the documented views
// under the safety rules of SPEC §5.1: a read-only connection (Q1), one
// SELECT statement (Q2), an authorizer that denies writes, ATTACH, PRAGMA
// (Q3) and reads outside the views (Q6), a wall-clock timeout (Q4), and row
// and cell caps (Q5).
package sqlguard

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Errors returned by Query. Callers map them to SPEC §6.6 codes.
var (
	ErrForbidden = errors.New("forbidden")
	ErrSyntax    = errors.New("syntax error")
	ErrTimeout   = errors.New("timeout")
	ErrTooLarge  = errors.New("value too large")
)

// Defaults from SPEC §5.1.
const (
	DefaultTimeout  = 2 * time.Second
	DefaultRows     = 100
	MaxRows         = 500
	DefaultMaxCell  = 2000
	DefaultMaxValue = 16 << 20 // SQLITE_LIMIT_LENGTH: no single string or blob over 16 MiB
)

// Options configures a Guard. The zero value uses the SPEC defaults.
type Options struct {
	Timeout  time.Duration
	MaxCell  int // characters per cell before it is cut with "…"
	MaxValue int // largest string or blob SQLite may build while evaluating
}

// Guard owns a pool of read-only, authorized connections to one store.
type Guard struct {
	db   *sql.DB
	opts Options
}

// Result is a capped query result.
type Result struct {
	Columns   []string
	Rows      [][]any
	RowCount  int
	Truncated bool // rows hit the limit or a cell was cut
	Elapsed   time.Duration
}

// connector opens connections through a Driver of our own, so the
// authorizer hook applies to this pool only. sql.Open would need the
// process-global driver registry.
type connector struct {
	drv *sqlite.Driver
	dsn string
}

func (c connector) Connect(ctx context.Context) (driver.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.drv.Open(c.dsn)
}

func (c connector) Driver() driver.Driver { return c.drv }

// Open opens a guarded pool on the store database at path, which must exist.
func Open(ctx context.Context, path string, opts Options) (*Guard, error) {
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultTimeout
	}
	if opts.MaxCell <= 0 {
		opts.MaxCell = DefaultMaxCell
	}
	if opts.MaxValue <= 0 {
		opts.MaxValue = DefaultMaxValue
	}
	drv := &sqlite.Driver{}
	// The hook runs after the DSN pragmas, so they are not subject to the authorizer.
	drv.RegisterConnectionHook(func(conn sqlite.ExecQuerierContext, _ string) error {
		r, ok := conn.(sqlite.AuthorizerRegisterer)
		if !ok {
			return fmt.Errorf("driver connection %T has no authorizer", conn)
		}
		return r.RegisterAuthorizer(func(a sqlite.AuthorizerActionCode, a1, a2, db, view string) sqlite.AuthorizerReturnCode {
			return sqlite.AuthorizerReturnCode(authorize(int32(a), a1, a2, db, view))
		})
	})
	q := url.Values{
		"mode":        {"ro"}, // Q1: writes fail with SQLITE_READONLY, and a missing file is an error
		"_pragma":     {"busy_timeout(5000)"},
		"_query_only": {"true"},
	}
	db := sql.OpenDB(connector{drv: drv, dsn: "file:" + (&url.URL{Path: path}).EscapedPath() + "?" + q.Encode()})
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("open query connection: %w", err)
	}
	return &Guard{db: db, opts: opts}, nil
}

// Close closes the pool.
func (g *Guard) Close() error { return g.db.Close() }

// Query runs one guarded statement. limit is the row cap (0 means
// DefaultRows; values above MaxRows are clamped). params bind to ?
// placeholders.
func (g *Guard) Query(ctx context.Context, query string, params []any, limit int) (Result, error) {
	if err := Check(query); err != nil {
		return Result{}, err
	}
	switch {
	case limit <= 0:
		limit = DefaultRows
	case limit > MaxRows:
		limit = MaxRows
	}

	start := time.Now()
	qctx, cancel := context.WithTimeout(ctx, g.opts.Timeout)
	defer cancel()

	conn, err := g.db.Conn(qctx)
	if err != nil {
		return Result{}, g.classify(ctx, qctx, err)
	}
	defer func() { _ = conn.Close() }() // returns the connection to the pool
	if _, err := sqlite.Limit(conn, sqlite3.SQLITE_LIMIT_LENGTH, g.opts.MaxValue); err != nil {
		return Result{}, fmt.Errorf("set length limit: %w", err)
	}

	rows, err := conn.QueryContext(qctx, query, params...)
	if err != nil {
		return Result{}, g.classify(ctx, qctx, err)
	}
	defer func() { _ = rows.Close() }()

	cols, err := rows.Columns()
	if err != nil {
		return Result{}, g.classify(ctx, qctx, err)
	}
	res := Result{Columns: cols, Rows: [][]any{}}
	for rows.Next() {
		if len(res.Rows) == limit {
			res.Truncated = true
			break
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return Result{}, g.classify(ctx, qctx, err)
		}
		for i, v := range vals {
			var cut bool
			vals[i], cut = g.cell(v)
			res.Truncated = res.Truncated || cut
		}
		res.Rows = append(res.Rows, vals)
	}
	if err := rows.Err(); err != nil {
		return Result{}, g.classify(ctx, qctx, err)
	}
	res.RowCount = len(res.Rows)
	res.Elapsed = time.Since(start)
	return res, nil
}

// cell turns a scanned value into a JSON-friendly one and applies the cell
// cap (Q5). Blobs become text; the views hold none, but expressions can.
func (g *Guard) cell(v any) (any, bool) {
	var s string
	switch x := v.(type) {
	case []byte:
		s = strings.ToValidUTF8(string(x), "�")
	case string:
		s = x
	case time.Time: // the driver parses columns declared DATE/DATETIME; keep §3.3 form
		return x.UTC().Format("2006-01-02T15:04:05.000000Z"), false
	case float64: // JSON has no infinity (SQLite has no NaN: it stores NULL)
		switch {
		case math.IsInf(x, 1):
			return "Infinity", false
		case math.IsInf(x, -1):
			return "-Infinity", false
		}
		return x, false
	default:
		return v, false
	}
	if utf8.RuneCountInString(s) <= g.opts.MaxCell {
		return s, false
	}
	n := 0
	for i := range s { // i walks rune start offsets
		if n == g.opts.MaxCell-1 {
			return s[:i] + "…", true
		}
		n++
	}
	return s, false
}

// classify maps a driver error to one of the package errors. ctx is the
// caller's context and qctx the one carrying the timeout.
func (g *Guard) classify(ctx, qctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err() // the caller gave up; not our timeout
	}
	if errors.Is(qctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("%w: query exceeded %v", ErrTimeout, g.opts.Timeout)
	}
	msg := err.Error()
	switch {
	// A denied function is reported as SQLITE_ERROR, not SQLITE_AUTH, so match the message.
	case strings.Contains(msg, "not authorized"):
		return fmt.Errorf("%w: %s (only the documented v_* views and allowlisted functions are allowed)", ErrForbidden, msg)
	// Placeholder checks by database/sql and by the driver. Named parameters
	// (:a, @a, $a) are never bound, since params bind to ? placeholders.
	case strings.HasPrefix(msg, "sql: expected"), strings.Contains(msg, "missing argument"),
		strings.Contains(msg, "missing named argument"):
		return fmt.Errorf("%w: %w", ErrSyntax, err)
	}
	var se *sqlite.Error
	if errors.As(err, &se) {
		switch se.Code() & 0xff { // primary result code; the high bits carry the extended code
		case sqlite3.SQLITE_AUTH, sqlite3.SQLITE_READONLY:
			return fmt.Errorf("%w: %s", ErrForbidden, se.Error())
		case sqlite3.SQLITE_INTERRUPT:
			return fmt.Errorf("%w: query exceeded %v", ErrTimeout, g.opts.Timeout)
		case sqlite3.SQLITE_TOOBIG:
			return fmt.Errorf("%w: %s", ErrTooLarge, se.Error())
		case sqlite3.SQLITE_ERROR, sqlite3.SQLITE_RANGE, sqlite3.SQLITE_MISMATCH:
			return fmt.Errorf("%w: %s", ErrSyntax, se.Error())
		}
	}
	return err
}
