package probe

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFetchReadsRateLimitHeaders(t *testing.T) {
	var gotModels []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.Header.Get("Authorization") != "Bearer sk-ant-oat-test" ||
			!strings.Contains(r.Header.Get("anthropic-beta"), "oauth-2025-04-20") {
			t.Errorf("bad request: %s %v", r.URL.Path, r.Header)
		}
		var body struct {
			Model     string `json:"model"`
			MaxTokens int    `json:"max_tokens"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotModels = append(gotModels, body.Model)
		if body.MaxTokens != 1 {
			t.Errorf("max_tokens = %d", body.MaxTokens)
		}
		if body.Model == "claude-haiku-5-5" { // first model unavailable
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"type":"not_found_error","message":"model"}}`))
			return
		}
		w.Header().Set("anthropic-ratelimit-unified-status", "allowed")
		w.Header().Set("anthropic-ratelimit-unified-5h-utilization", "0.25")
		w.Header().Set("anthropic-ratelimit-unified-5h-reset", "1796313600")
		w.Header().Set("anthropic-ratelimit-unified-7d-utilization", "0.5")
		w.Header().Set("anthropic-ratelimit-unified-7d-reset", "1796810400")
		_, _ = w.Write([]byte(`{"type":"message"}`))
	}))
	defer srv.Close()
	t.Setenv("CLAUDE_SUBSCRIPTION_API_URL", srv.URL)
	t.Setenv("CLAUDE_SUBSCRIPTION_PROBE_MODEL", "")

	snap, err := Fetch(context.Background(), srv.Client(), "sk-ant-oat-test")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(gotModels, ",") != "claude-haiku-5-5,claude-haiku-4-5" {
		t.Errorf("models tried = %v", gotModels)
	}
	if *snap.RateLimits.FiveHour.UsedPercentage != 25 || *snap.RateLimits.SevenDay.UsedPercentage != 50 {
		t.Errorf("snapshot = %+v", snap.RateLimits)
	}
}

func TestFetchRejectedStillReportsLimits(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("anthropic-ratelimit-unified-status", "rejected")
		w.Header().Set("anthropic-ratelimit-unified-5h-utilization", "1.0")
		w.Header().Set("anthropic-ratelimit-unified-5h-status", "rejected")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	t.Setenv("CLAUDE_SUBSCRIPTION_API_URL", srv.URL)

	snap, err := Fetch(context.Background(), srv.Client(), "tok")
	if err != nil {
		t.Fatal(err)
	}
	if snap.Status != "rejected" || *snap.RateLimits.FiveHour.UsedPercentage != 100 {
		t.Errorf("snapshot = %+v", snap)
	}
}

func TestFetchAuthErrorIsReported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"type":"authentication_error","message":"invalid token"}}`))
	}))
	defer srv.Close()
	t.Setenv("CLAUDE_SUBSCRIPTION_API_URL", srv.URL)

	_, err := Fetch(context.Background(), srv.Client(), "bad")
	if err == nil || !strings.Contains(err.Error(), "authentication_error: invalid token") {
		t.Errorf("err = %v", err)
	}
}
