// Package sijill exposes the normative spec files embedded in the binary.
//
// It lives at the repository root because //go:embed can only reach files in
// the package's own directory or below, and the schemas live under spec/.
package sijill

import "embed"

// Schemas holds spec/schemas: event.schema.json, tools.schema.json and
// sqlite.sql. The JSON schemas are used directly. sqlite.sql is the current
// reference schema; the store's migrations must build exactly it, which
// internal/store checks.
//
//go:embed spec/schemas/event.schema.json spec/schemas/tools.schema.json spec/schemas/sqlite.sql
var Schemas embed.FS

// Paths of the embedded files inside Schemas.
const (
	EventSchemaPath = "spec/schemas/event.schema.json"
	ToolsSchemaPath = "spec/schemas/tools.schema.json"
	SQLiteDDLPath   = "spec/schemas/sqlite.sql"
)
