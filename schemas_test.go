package sijill

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSchemasEmbedded(t *testing.T) {
	for _, p := range []string{EventSchemaPath, ToolsSchemaPath} {
		b, err := Schemas.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		// json.Valid checks syntax without decoding into a value.
		if !json.Valid(b) {
			t.Errorf("%s is not valid JSON", p)
		}
	}
	ddl, err := Schemas.ReadFile(SQLiteDDLPath)
	if err != nil {
		t.Fatalf("read %s: %v", SQLiteDDLPath, err)
	}
	if !strings.Contains(string(ddl), "CREATE TABLE events") {
		t.Errorf("%s does not define the events table", SQLiteDDLPath)
	}
}
