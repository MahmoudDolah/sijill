package sqlguard

import (
	"strings"

	sqlite3 "modernc.org/sqlite/lib"
)

// IsView reports whether name is one of the documented views of SPEC §5,
// matched exactly. A v_ prefix test is not enough: SQLite reports a CTE's
// name in the authorizer's view argument too.
func IsView(name string) bool {
	switch name {
	case "v_events", "v_sessions", "v_tool_calls", "v_feedback", "v_facts", "v_entities":
		return true
	}
	return false
}

// allowedFunction is the SPEC §5.1 function allowlist: SQLite's core
// scalar, aggregate, window, date/time, math and JSON scalar functions, plus
// operators that SQLite authorizes as functions. It leaves out
// load_extension, anything that touches files or connection state, and
// randomblob/zeroblob, which build large values from a small input.
func allowedFunction(name string) bool {
	switch strings.ToLower(name) {
	case
		// scalar
		"abs", "char", "coalesce", "concat", "concat_ws", "format", "glob", "hex", "ifnull", "iif", "if",
		"instr", "length", "like", "likelihood", "likely", "lower", "ltrim", "max", "min", "nullif",
		"octet_length", "printf", "quote", "random", "replace", "round", "rtrim", "sign", "substr",
		"substring", "trim", "typeof", "unhex", "unicode", "unistr", "unlikely", "upper",
		// aggregate
		"avg", "count", "group_concat", "string_agg", "sum", "total",
		// window
		"row_number", "rank", "dense_rank", "percent_rank", "cume_dist", "ntile", "lag", "lead",
		"first_value", "last_value", "nth_value",
		// date and time
		"date", "time", "datetime", "julianday", "unixepoch", "strftime", "timediff",
		// math
		"acos", "acosh", "asin", "asinh", "atan", "atan2", "atanh", "ceil", "ceiling", "cos", "cosh",
		"degrees", "exp", "floor", "ln", "log", "log10", "log2", "mod", "pi", "pow", "power", "radians",
		"sin", "sinh", "sqrt", "tan", "tanh", "trunc",
		// JSON (scalar and aggregate; table-valued json_each is a virtual table and stays denied)
		"json", "json_array", "json_array_length", "json_error_position", "json_extract", "json_insert",
		"json_object", "json_patch", "json_pretty", "json_quote", "json_remove", "json_replace", "json_set",
		"json_type", "json_valid", "json_group_array", "json_group_object", "->", "->>":
		return true
	}
	return false
}

// authorize is the SPEC §5.1 reference authorizer rule. view is SQLite's
// fourth string argument: the inner-most view (or CTE) responsible for the
// access, or "".
func authorize(action int32, arg1, arg2, dbName, view string) int32 {
	switch action {
	case sqlite3.SQLITE_SELECT, sqlite3.SQLITE_RECURSIVE: // WITH RECURSIVE is still a SELECT; the timeout bounds it
		return sqlite3.SQLITE_OK
	case sqlite3.SQLITE_FUNCTION:
		if allowedFunction(arg2) {
			return sqlite3.SQLITE_OK
		}
	case sqlite3.SQLITE_READ:
		if IsView(arg1) || IsView(view) {
			return sqlite3.SQLITE_OK
		}
		// A recursive CTE's reference to itself is a READ with no schema
		// name; stored tables always report one ("main", "temp").
		if dbName == "" {
			return sqlite3.SQLITE_OK
		}
	}
	return sqlite3.SQLITE_DENY
}
