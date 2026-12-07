package proxy

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/MahmoudDolah/sijill/internal/store"
	"github.com/MahmoudDolah/sijill/internal/tools"
)

// openAITools converts tool definitions to the OpenAI request format.
func openAITools(defs []tools.Definition) []json.RawMessage {
	out := make([]json.RawMessage, len(defs))
	for i, d := range defs {
		out[i] = mustJSON(map[string]any{
			"type":     "function",
			"function": map[string]any{"name": d.Name, "description": d.Description, "parameters": d.Parameters},
		})
	}
	return out
}

// toolNames returns the function names in a request's tools array.
func toolNames(raw json.RawMessage) []string {
	var list []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	_ = json.Unmarshal(raw, &list)
	names := make([]string, 0, len(list))
	for _, t := range list {
		names = append(names, t.Function.Name)
	}
	return names
}

// injectDecision applies §8.1.4: no memory tools when tool_choice is
// "none" or forces a function, or when a client tool takes a memory tool's
// name. It returns whether to inject and, on a collision, the name.
func injectDecision(req map[string]json.RawMessage, memory map[string]bool) (bool, string) {
	if tc := bytes.TrimSpace(req["tool_choice"]); len(tc) > 0 {
		var s string
		if json.Unmarshal(tc, &s) == nil {
			if s == "none" {
				return false, ""
			}
		} else if tc[0] == '{' { // {"type":"function","function":{"name":...}} forces one function
			return false, ""
		}
	}
	for _, n := range toolNames(req["tools"]) {
		if memory[n] {
			return false, n
		}
	}
	return true, ""
}

const memoryNote = "You have long-term memory of earlier sessions. Use the memory_* tools to search or query it " +
	"when the user refers to past work\nor when earlier context would help; call memory_describe first if unsure where to look."

// l0Block builds the <sijill_memory> block (§8.1.5): facts, current ones
// first, up to maxTokens (estimated as bytes/4), plus the tools note when
// the tools were injected. It returns "" when there is nothing to add.
func l0Block(facts []store.Fact, maxTokens int, withTools bool) string {
	var lines []string
	budget := maxTokens * 4
	for _, f := range facts {
		line := "- " + f.Key + ": " + strings.Join(strings.Fields(f.Value), " ")
		if f.Stale {
			line += " (may be outdated)"
		}
		if len(line)+1 > budget {
			break
		}
		budget -= len(line) + 1
		lines = append(lines, line)
	}
	if len(lines) == 0 && !withTools {
		return ""
	}
	var b strings.Builder
	b.WriteString("<sijill_memory>\n")
	if len(lines) > 0 {
		b.WriteString("Known facts:\n" + strings.Join(lines, "\n") + "\n")
	}
	if withTools {
		b.WriteString(memoryNote + "\n")
	}
	b.WriteString("</sijill_memory>")
	return b.String()
}

// withSystemBlock returns the messages with block appended to the first
// system message, or a new system message in front when there is none
// (§8.1.5). The client's messages are not modified.
func withSystemBlock(msgs []json.RawMessage, parsed []message, block string) []json.RawMessage {
	out := append([]json.RawMessage(nil), msgs...)
	for i, m := range parsed {
		if m.Role != "system" {
			continue
		}
		copied := make(map[string]json.RawMessage, len(m.raw))
		for k, v := range m.raw {
			copied[k] = v
		}
		var s string
		var parts []json.RawMessage
		switch {
		case json.Unmarshal(m.Content, &s) == nil:
			copied["content"] = mustJSON(strings.TrimRight(s, "\n") + "\n\n" + block)
		case json.Unmarshal(m.Content, &parts) == nil:
			copied["content"] = mustJSON(append(parts, mustJSON(map[string]string{"type": "text", "text": block})))
		default: // null or odd content: the block alone
			copied["content"] = mustJSON(block)
		}
		out[i] = mustJSON(copied)
		return out
	}
	return append([]json.RawMessage{mustJSON(map[string]string{"role": "system", "content": block})}, out...)
}
