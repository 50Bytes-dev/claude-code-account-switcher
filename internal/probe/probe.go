// Package probe fetches an account's current rate limits on demand by sending
// the smallest possible Messages API request (one output token) with the
// account's OAuth token and reading the anthropic-ratelimit-unified-* response
// headers. The OAuth usage endpoint is not used: it is heavily throttled for
// setup tokens.
//
// A probe consumes a negligible amount of quota, but it is a real request: on an
// idle account it starts a new 5-hour window. It therefore only runs when the
// user explicitly asks for it.
package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/leegunwoo98/claude-code-account-switcher/internal/usage"
)

const defaultBaseURL = "https://api.anthropic.com"

// defaultModels are tried in order; the first one the account accepts wins.
var defaultModels = []string{"claude-haiku-5-5", "claude-haiku-4-5"}

// Timeout bounds one probe request.
const Timeout = 30 * time.Second

func baseURL() string {
	if v := os.Getenv("CLAUDE_SUBSCRIPTION_API_URL"); v != "" {
		return strings.TrimRight(v, "/")
	}
	return defaultBaseURL
}

func models() []string {
	if v := os.Getenv("CLAUDE_SUBSCRIPTION_PROBE_MODEL"); v != "" {
		return []string{v}
	}
	return defaultModels
}

// Fetch probes the rate limits of the account that owns token.
func Fetch(ctx context.Context, client *http.Client, token string) (*usage.Snapshot, error) {
	if client == nil {
		client = &http.Client{Timeout: Timeout}
	}
	var lastErr error
	for _, model := range models() {
		snap, status, err := once(ctx, client, token, model)
		if snap != nil {
			return snap, nil
		}
		lastErr = err
		// Only an unknown model is worth retrying with the next one.
		if status != http.StatusNotFound && status != http.StatusBadRequest {
			break
		}
	}
	return nil, lastErr
}

func once(ctx context.Context, client *http.Client, token, model string) (*usage.Snapshot, int, error) {
	body, _ := json.Marshal(map[string]any{
		"model":      model,
		"max_tokens": 1,
		"system":     "You are Claude Code, Anthropic's official CLI for Claude.",
		"messages":   []map[string]string{{"role": "user", "content": "quota"}},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL()+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	req.Header.Set("content-type", "application/json")
	req.Header.Set("user-agent", "claude-cli (external, claude-accounts usage probe)")

	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))

	// Rate-limit headers are present on successes and on 429 rejections alike.
	if snap, ok := usage.ParseHeaders(resp.Header); ok {
		return snap, resp.StatusCode, nil
	}
	return nil, resp.StatusCode, fmt.Errorf("HTTP %d: %s", resp.StatusCode, apiMessage(raw))
}

func apiMessage(raw []byte) string {
	var e struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil && e.Error.Message != "" {
		return e.Error.Type + ": " + e.Error.Message
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	if s == "" {
		s = "no rate-limit headers in response"
	}
	return s
}
