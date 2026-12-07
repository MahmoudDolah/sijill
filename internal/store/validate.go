package store

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/MahmoudDolah/sijill"
)

const eventSchemaID = "urn:sijill:schema:0.1:event"

// validator checks events against the embedded event schema (SPEC §7.2).
type validator struct {
	schema *jsonschema.Schema
}

func newValidator() (*validator, error) {
	raw, err := sijill.Schemas.ReadFile(sijill.EventSchemaPath)
	if err != nil {
		return nil, err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("parse event schema: %w", err)
	}
	c := jsonschema.NewCompiler()
	c.AssertFormat() // 2020-12 treats format as annotation only; §7.2 needs ts checked
	if err := c.AddResource(eventSchemaID, doc); err != nil {
		return nil, err
	}
	sch, err := c.Compile(eventSchemaID)
	if err != nil {
		return nil, fmt.Errorf("compile event schema: %w", err)
	}
	return &validator{schema: sch}, nil
}

// storeAssigned lists the fields §7.1 says to ignore on ingest. A function
// rather than a package-level slice, so nothing can modify a shared copy.
func storeAssigned() []string {
	return []string{"event_id", "seq", "ingested_at", "content_truncated", "blob_sha256", "redacted", "schema_version"}
}

// validateJSON validates one event given as a JSON object, after removing
// store-assigned fields.
func (v *validator) validateJSON(raw []byte) error {
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidArgument, err) // two %w verbs wrap both errors (Go 1.20+)
	}
	if m, ok := inst.(map[string]any); ok {
		for _, k := range storeAssigned() {
			delete(m, k)
		}
	}
	if err := v.schema.Validate(inst); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidArgument, err) // two %w verbs wrap both errors (Go 1.20+)
	}
	return nil
}

// validateEvent validates a Go Event by encoding it to its JSON form.
func (v *validator) validateEvent(ev *Event) error {
	if len(ev.Payload) > 0 && !json.Valid(ev.Payload) {
		return fmt.Errorf("payload is not valid JSON: %w", ErrInvalidArgument)
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidArgument, err) // two %w verbs wrap both errors (Go 1.20+)
	}
	return v.validateJSON(raw)
}

// ParseEvents decodes and validates a JSON array of events as received by the
// ingest API, so unknown top-level fields are rejected by the schema rather
// than dropped by json.Unmarshal.
func (s *Store) ParseEvents(data []byte) ([]Event, error) {
	var raws []json.RawMessage
	if err := json.Unmarshal(data, &raws); err != nil {
		return nil, fmt.Errorf("events must be a JSON array: %w", ErrInvalidArgument)
	}
	evs := make([]Event, len(raws))
	for i, r := range raws {
		if err := s.validator.validateJSON(r); err != nil {
			return nil, &ValidationError{Index: i, Err: err}
		}
		if err := json.Unmarshal(r, &evs[i]); err != nil {
			return nil, &ValidationError{Index: i, Err: fmt.Errorf("%w: %w", ErrInvalidArgument, err)}
		}
	}
	return evs, nil
}
