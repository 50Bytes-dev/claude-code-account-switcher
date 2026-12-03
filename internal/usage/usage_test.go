package usage

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A rate_limit_event exactly as Claude Code 2.1 emits it in stream-json mode.
const sdkEvent = `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","resetsAt":1796313600,"rateLimitType":"five_hour","overageStatus":"rejected","overageDisabledReason":"org_level_disabled","isUsingOverage":false,"unifiedWindows":{"five_hour":{"utilization":0.09,"resetsAt":1796313600,"status":"allowed"},"seven_day":{"utilization":0.97,"resetsAt":1796810400,"status":"allowed_warning"},"seven_day_overage_included":{"utilization":0.01,"resetsAt":1796810400,"status":"allowed"}}},"uuid":"27424891-4ab9-42a7-a803-6ff4f98dabdd","session_id":"d35c9bd2-0b47-4676-bc57-0f2d0bcb6f73"}`

func useTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("CLAUDE_SUBSCRIPTIONS_USAGE_DIR", dir)
	return dir
}

func TestParseRateLimitEvent(t *testing.T) {
	s, ok := ParseRateLimitEvent([]byte(sdkEvent))
	if !ok {
		t.Fatal("event not parsed")
	}
	f, d := s.RateLimits.FiveHour, s.RateLimits.SevenDay
	if *f.UsedPercentage != 9 || *f.ResetsAt != 1796313600 || f.Status != "allowed" {
		t.Errorf("five_hour = %v/%v/%q", *f.UsedPercentage, *f.ResetsAt, f.Status)
	}
	if *d.UsedPercentage != 97 || *d.ResetsAt != 1796810400 || d.Status != "allowed_warning" {
		t.Errorf("seven_day = %v/%v/%q", *d.UsedPercentage, *d.ResetsAt, d.Status)
	}
	if s.Source != SourceSDK || s.Status != "allowed" || s.UpdatedAt == 0 {
		t.Errorf("meta = %q %q %d", s.Source, s.Status, s.UpdatedAt)
	}
}

func TestParseRateLimitEventLegacyShape(t *testing.T) {
	line := `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed_warning","resetsAt":1700000000,"rateLimitType":"seven_day","utilization":0.8}}`
	s, ok := ParseRateLimitEvent([]byte(line))
	if !ok {
		t.Fatal("legacy event not parsed")
	}
	if s.RateLimits.FiveHour.Known() || *s.RateLimits.SevenDay.UsedPercentage != 80 {
		t.Errorf("got %+v", s.RateLimits)
	}
}

func TestParseRateLimitEventRejectsOthers(t *testing.T) {
	for _, line := range []string{
		`{"type":"assistant","message":{"content":"rate_limit_event"}}`,
		`{"type":"rate_limit_event","rate_limit_info":{"status":"allowed"}}`,
		`not json`,
	} {
		if _, ok := ParseRateLimitEvent([]byte(line)); ok {
			t.Errorf("unexpectedly parsed %s", line)
		}
	}
}

func TestParseHeaders(t *testing.T) {
	h := http.Header{}
	h.Set("anthropic-ratelimit-unified-status", "allowed_warning")
	h.Set("anthropic-ratelimit-unified-7d-utilization", "0.97")
	h.Set("anthropic-ratelimit-unified-7d-reset", "1796709600")
	h.Set("anthropic-ratelimit-unified-7d-status", "allowed_warning")
	s, ok := ParseHeaders(h)
	if !ok {
		t.Fatal("headers not parsed")
	}
	if s.RateLimits.FiveHour.Known() {
		t.Error("5h should be unknown when its headers are absent")
	}
	if *s.RateLimits.SevenDay.UsedPercentage != 97 || *s.RateLimits.SevenDay.ResetsAt != 1796709600 {
		t.Errorf("7d = %+v", s.RateLimits.SevenDay)
	}
	if s.Status != "allowed_warning" || s.Source != SourceProbe {
		t.Errorf("meta = %q %q", s.Status, s.Source)
	}
	if _, ok := ParseHeaders(http.Header{}); ok {
		t.Error("empty headers should not parse")
	}
}

func TestMergeKeepsUnknownWindows(t *testing.T) {
	useTempDir(t)
	first, _ := ParseRateLimitEvent([]byte(sdkEvent))
	if err := Merge("a", first); err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	h.Set("anthropic-ratelimit-unified-status", "allowed")
	h.Set("anthropic-ratelimit-unified-7d-utilization", "0.5")
	second, _ := ParseHeaders(h)
	if err := Merge("a", second); err != nil {
		t.Fatal(err)
	}
	got, ok := Load("a")
	if !ok {
		t.Fatal("no snapshot")
	}
	if *got.RateLimits.FiveHour.UsedPercentage != 9 {
		t.Errorf("5h should be kept, got %+v", got.RateLimits.FiveHour)
	}
	if *got.RateLimits.SevenDay.UsedPercentage != 50 || got.Source != SourceProbe {
		t.Errorf("7d/source not updated: %+v %q", got.RateLimits.SevenDay, got.Source)
	}
}

func TestSaveLeavesNoTempFiles(t *testing.T) {
	dir := useTempDir(t)
	s, _ := ParseRateLimitEvent([]byte(sdkEvent))
	for i := 0; i < 3; i++ {
		if err := Save("a", s); err != nil {
			t.Fatal(err)
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "a.json" {
		t.Fatalf("unexpected files: %v", entries)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "a.json")); fi.Mode().Perm() != 0o600 && os.PathSeparator == '/' {
		t.Errorf("mode = %v", fi.Mode().Perm())
	}
}

func TestLegacyCacheStillLoads(t *testing.T) {
	dir := useTempDir(t)
	legacy := `{"rate_limits":{"five_hour":{"used_percentage":24,"resets_at":4102444800},"seven_day":{"used_percentage":41,"resets_at":4102444800}}}`
	if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	got := Summary("a")
	if !strings.HasPrefix(got, "5h 24% · 7d 41% used · ") {
		t.Errorf("Summary = %q", got)
	}
	if Fingerprint("a") != "24|4102444800|41|4102444800" {
		t.Errorf("Fingerprint = %q", Fingerprint("a"))
	}
}

func TestSummaryAppliesWindowReset(t *testing.T) {
	useTempDir(t)
	past, future := time.Now().Add(-time.Hour).Unix(), time.Now().Add(time.Hour).Unix()
	hi, lo := 100.0, 40.0
	s := &Snapshot{RateLimits: RateLimits{
		FiveHour: Window{UsedPercentage: &hi, ResetsAt: &past, Status: "rejected"},
		SevenDay: Window{UsedPercentage: &lo, ResetsAt: &future},
	}}
	if err := Save("a", s); err != nil {
		t.Fatal(err)
	}
	got := Summary("a")
	if !strings.HasPrefix(got, "5h 0% · 7d 40% used · just now") || strings.Contains(got, "LIMIT") {
		t.Errorf("Summary = %q", got)
	}
	if _, _, ok := NearLimit("a", 85, time.Now().Unix()); ok {
		t.Error("an ended window must not count as near the limit")
	}

	s.RateLimits.FiveHour.ResetsAt = &future
	_ = Save("a", s)
	if got := Summary("a"); !strings.Contains(got, "LIMIT REACHED") {
		t.Errorf("Summary = %q", got)
	}
	if name, pct, ok := NearLimit("a", 85, time.Now().Unix()); !ok || name != "5-hour" || pct != 100 {
		t.Errorf("NearLimit = %q %v %v", name, pct, ok)
	}
}

func TestSummaryPending(t *testing.T) {
	useTempDir(t)
	if got := Summary("missing"); got != "usage pending" {
		t.Errorf("Summary = %q", got)
	}
}

func TestUntilAndAgo(t *testing.T) {
	cases := map[int64]string{59: "0m", 2700: "45m", 7980: "2h13m", 273600: "3d4h"}
	for in, want := range cases {
		if got := Until(in); got != want {
			t.Errorf("Until(%d) = %q, want %q", in, got, want)
		}
	}
	if Ago(30) != "just now" || Ago(300) != "5m ago" || Ago(7200) != "2h ago" || Ago(200000) != "2d ago" {
		t.Error("Ago formatting")
	}
}
