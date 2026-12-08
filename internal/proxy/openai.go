package proxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// message is one chat message. raw keeps every field as the client sent it,
// so forwarding never drops fields this package does not know.
type message struct {
	raw        map[string]json.RawMessage
	Role       string
	Content    json.RawMessage // a string, an array of parts, or null
	ToolCalls  []toolCall
	ToolCallID string
	Name       string
}

type toolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"` // a JSON string in the OpenAI format; some servers send an object
	} `json:"function"`
}

// args returns the arguments as the string the OpenAI format carries.
func (c toolCall) args() string {
	var s string
	if json.Unmarshal(c.Function.Arguments, &s) == nil {
		return s
	}
	return string(bytes.TrimSpace(c.Function.Arguments))
}

func parseMessage(raw json.RawMessage) (message, error) {
	m := message{}
	if err := json.Unmarshal(raw, &m.raw); err != nil {
		return message{}, err
	}
	var fields struct {
		Role       string          `json:"role"`
		Content    json.RawMessage `json:"content"`
		ToolCalls  []toolCall      `json:"tool_calls"`
		ToolCallID string          `json:"tool_call_id"`
		Name       string          `json:"name"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return message{}, err
	}
	m.Role, m.Content, m.ToolCalls, m.ToolCallID, m.Name =
		fields.Role, fields.Content, fields.ToolCalls, fields.ToolCallID, fields.Name
	return m, nil
}

func parseMessages(raw json.RawMessage) ([]message, error) {
	var list []json.RawMessage
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("messages: %w", err)
	}
	out := make([]message, len(list))
	for i, r := range list {
		m, err := parseMessage(r)
		if err != nil {
			return nil, fmt.Errorf("messages[%d]: %w", i, err)
		}
		out[i] = m
	}
	return out, nil
}

// text is a message's readable content: a string, or the text parts of an
// array joined by newlines. Other parts (images, audio) are kept as their
// compact JSON so two different images never look the same.
func text(content json.RawMessage) string {
	var s string
	if json.Unmarshal(content, &s) == nil {
		return s
	}
	var parts []json.RawMessage
	if json.Unmarshal(content, &parts) != nil {
		return ""
	}
	var out []string
	for _, p := range parts {
		var part struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(p, &part) == nil && part.Type == "text" {
			out = append(out, part.Text)
			continue
		}
		var buf bytes.Buffer
		if json.Compact(&buf, p) == nil {
			out = append(out, buf.String())
		}
	}
	return strings.Join(out, "\n")
}

// chatResponse is the part of a chat completion the proxy reads.
type chatResponse struct {
	Model   string `json:"model"`
	Choices []struct {
		Message      json.RawMessage `json:"message"`
		FinishReason *string         `json:"finish_reason"`
	} `json:"choices"`
	Usage json.RawMessage `json:"usage"`
}
