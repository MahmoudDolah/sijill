// Package sijill exposes the normative spec files embedded in the binary.
//
// It lives at the repository root because //go:embed can only reach files in
// the package's own directory or below, and the schemas live under spec/.
package sijill

import "embed"

// Schemas holds spec/schemas: event.schema.json, tools.schema.json and
// sqlite.sql. CLAUDE.md requires these to be used directly, not copied.
//
//go:embed spec/schemas/event.schema.json spec/schemas/tools.schema.json spec/schemas/sqlite.sql
var Schemas embed.FS

// Paths of the embedded files inside Schemas.
const (
	EventSchemaPath = "spec/schemas/event.schema.json"
	ToolsSchemaPath = "spec/schemas/tools.schema.json"
	SQLiteDDLPath   = "spec/schemas/sqlite.sql"
)
