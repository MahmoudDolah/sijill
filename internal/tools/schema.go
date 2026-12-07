package tools

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/MahmoudDolah/sijill"
)

const toolsSchemaID = "urn:sijill:schema:0.1:tools"

// Definition is one tool as adapters present it to a model: name,
// description and the input schema as the function's parameters (built from
// x-sijill-tools, as tools.schema.json directs).
type Definition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type schemas struct {
	defs   []Definition
	inputs map[string]*jsonschema.Schema
}

// toolsFile is the part of tools.schema.json this package reads directly.
type toolsFile struct {
	Tools []struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Input       struct {
			Ref string `json:"$ref"`
		} `json:"input"`
	} `json:"x-sijill-tools"`
	Defs map[string]json.RawMessage `json:"$defs"`
}

func loadSchemas() (*schemas, error) {
	raw, err := sijill.Schemas.ReadFile(sijill.ToolsSchemaPath)
	if err != nil {
		return nil, err
	}
	var file toolsFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("parse tools schema: %w", err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("parse tools schema: %w", err)
	}
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	if err := c.AddResource(toolsSchemaID, doc); err != nil {
		return nil, err
	}
	s := &schemas{inputs: map[string]*jsonschema.Schema{}}
	for _, tool := range file.Tools {
		def, ok := strings.CutPrefix(tool.Input.Ref, "#/$defs/")
		if !ok || file.Defs[def] == nil {
			return nil, fmt.Errorf("tool %s: unresolvable input %q", tool.Name, tool.Input.Ref)
		}
		sch, err := c.Compile(toolsSchemaID + tool.Input.Ref)
		if err != nil {
			return nil, fmt.Errorf("compile %s input: %w", tool.Name, err)
		}
		s.inputs[tool.Name] = sch
		// Input schemas are self-contained (no $ref), so the raw def is usable as-is.
		s.defs = append(s.defs, Definition{Name: tool.Name, Description: tool.Description, Parameters: file.Defs[def]})
	}
	return s, nil
}

func (s *schemas) validate(name string, input json.RawMessage) error {
	sch, ok := s.inputs[name]
	if !ok {
		return toolErr(CodeInvalidArgument, fmt.Sprintf("unknown tool %q", name),
			"The tools are memory_describe, memory_search, memory_read and memory_query.")
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(input))
	if err != nil {
		return toolErr(CodeInvalidArgument, "arguments are not valid JSON: "+err.Error(), "")
	}
	if err := sch.Validate(inst); err != nil {
		return toolErr(CodeInvalidArgument, validationMessage(err), "")
	}
	return nil
}

// validationMessage flattens a schema error to one line a model can act on.
func validationMessage(err error) string {
	msg := strings.Join(strings.Fields(err.Error()), " ")
	if i := strings.Index(msg, "- at "); i >= 0 { // drop the "jsonschema validation failed with ..." preamble
		msg = msg[i+2:]
	}
	return msg
}

// Definitions returns the tool definitions for adapters, in spec order.
func (t *Tools) Definitions() []Definition {
	return append([]Definition(nil), t.schemas.defs...) // a copy, so callers cannot change ours
}
