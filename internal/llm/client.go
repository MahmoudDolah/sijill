// Package llm is a minimal client for an OpenAI-compatible chat completions
// endpoint, used by model-derived projections (SPEC §9.4).
package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Message is one chat message.
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// Request is a chat completion request. JSON asks for a JSON object reply
// (response_format json_object).
type Request struct {
	Model     string
	Messages  []Message
	MaxTokens int
	JSON      bool
}

// Client calls one endpoint.
type Client struct {
	endpoint string // base URL ending in /v1
	http     *http.Client
}

// New returns a client for endpoint (a base URL ending in /v1). A nil hc
// means a client with a 5-minute timeout: local models can be slow.
func New(endpoint string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Minute}
	}
	return &Client{endpoint: strings.TrimRight(endpoint, "/"), http: hc}
}

// Chat sends one request and returns the first choice's content.
func (c *Client) Chat(ctx context.Context, r Request) (string, error) {
	body := map[string]any{
		"model":       r.Model,
		"messages":    r.Messages,
		"temperature": 0,
	}
	if r.MaxTokens > 0 {
		body["max_tokens"] = r.MaxTokens
	}
	if r.JSON {
		body["response_format"] = map[string]string{"type": "json_object"}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+"/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("chat completion: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", fmt.Errorf("chat completion: reading response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("chat completion: HTTP %d: %.300s", resp.StatusCode, data)
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return "", fmt.Errorf("chat completion: decoding response: %w", err)
	}
	if len(out.Choices) == 0 {
		return "", fmt.Errorf("chat completion: no choices")
	}
	return out.Choices[0].Message.Content, nil
}
