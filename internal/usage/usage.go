// Package usage owns the cached per-account rate-limit snapshots. Snapshots are
// written from three sources — the interactive status line, the stream-json tap
// used by Claude Agent SDK clients (T3 Code and others), and an explicit API
// probe — and read for display summaries and same-account fingerprints.
package usage

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/leegunwoo98/claude-code-account-switcher/internal/paths"
)

// Snapshot sources.
const (
	SourceStatusLine = "statusline" // interactive Claude Code status-line payload
	SourceSDK        = "sdk"        // rate_limit_event from a stream-json session
	SourceProbe      = "probe"      // explicit `claude-accounts usage --refresh`
)

// Window is one rate-limit window. UsedPercentage is 0–100; ResetsAt is a Unix
// timestamp in seconds.
type Window struct {
	UsedPercentage *float64 `json:"used_percentage,omitempty"`
	ResetsAt       *int64   `json:"resets_at,omitempty"`
	Status         string   `json:"status,omitempty"`
}

// Known reports whether the window carries a usage value.
func (w Window) Known() bool { return w.UsedPercentage != nil }

// Effective returns the usage to display at time now: once the window's reset
// time has passed its usage is back to zero, so reset is true and pct is 0.
func (w Window) Effective(now int64) (pct float64, reset, ok bool) {
	if w.UsedPercentage == nil {
		return 0, false, false
	}
	if w.ResetsAt != nil && *w.ResetsAt <= now {
		return 0, true, true
	}
	return *w.UsedPercentage, false, true
}

// RateLimits groups the windows the switcher tracks.
type RateLimits struct {
	FiveHour Window `json:"five_hour"`
	SevenDay Window `json:"seven_day"`
}

// Snapshot is the on-disk cache format (usage/<slug>.json). It is a superset of
// the original status-line format, so older caches still load.
type Snapshot struct {
	RateLimits RateLimits `json:"rate_limits"`
	Status     string     `json:"status,omitempty"` // allowed | allowed_warning | rejected
	UpdatedAt  int64      `json:"updated_at,omitempty"`
	Source     string     `json:"source,omitempty"`
}

func (s *Snapshot) empty() bool {
	return !s.RateLimits.FiveHour.Known() && !s.RateLimits.SevenDay.Known()
}

func file(slug string) string { return filepath.Join(paths.UsageDir(), slug+".json") }

// Load reads an account's cached snapshot.
func Load(slug string) (*Snapshot, bool) {
	b, err := os.ReadFile(file(slug))
	if err != nil {
		return nil, false
	}
	var s Snapshot
	if json.Unmarshal(b, &s) != nil {
		return nil, false
	}
	if s.UpdatedAt == 0 {
		// Pre-1.1 caches carry no timestamp; the file's mtime is the best guess.
		if fi, err := os.Stat(file(slug)); err == nil {
			s.UpdatedAt = fi.ModTime().Unix()
		}
	}
	return &s, true
}

// Save atomically replaces an account's snapshot. Concurrent writers (several
// sessions of one account) each use their own temp file, so the last complete
// write wins and readers never see a partial file.
func Save(slug string, s *Snapshot) error {
	if s.UpdatedAt == 0 {
		s.UpdatedAt = time.Now().Unix()
	}
	body, err := json.Marshal(s)
	if err != nil {
		return err
	}
	dir := paths.UsageDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+slug+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(body); err != nil {
		tmp.Close()
		os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o600); err != nil {
		os.Remove(name)
		return err
	}
	if err := os.Rename(name, file(slug)); err != nil {
		os.Remove(name)
		return err
	}
	return nil
}

// Merge folds a partial update into the cached snapshot: windows the update
// knows replace the cached ones, the rest are kept. Snapshots without any
// window data are ignored.
func Merge(slug string, update *Snapshot) error {
	if update == nil || update.empty() {
		return nil
	}
	merged := &Snapshot{}
	if cur, ok := Load(slug); ok {
		merged = cur
	}
	if update.RateLimits.FiveHour.Known() {
		merged.RateLimits.FiveHour = update.RateLimits.FiveHour
	}
	if update.RateLimits.SevenDay.Known() {
		merged.RateLimits.SevenDay = update.RateLimits.SevenDay
	}
	merged.Status = update.Status
	merged.Source = update.Source
	merged.UpdatedAt = update.UpdatedAt
	return Save(slug, merged)
}

// ---- parsers -----------------------------------------------------------------

// ParseStatusLine extracts the rate limits from a Claude Code status-line
// payload (already in percent).
func ParseStatusLine(data []byte) (*Snapshot, bool) {
	var p struct {
		RateLimits *RateLimits `json:"rate_limits"`
	}
	if json.Unmarshal(data, &p) != nil || p.RateLimits == nil {
		return nil, false
	}
	s := &Snapshot{RateLimits: *p.RateLimits, Source: SourceStatusLine, UpdatedAt: time.Now().Unix()}
	if s.empty() {
		return nil, false
	}
	return s, true
}

type sdkWindow struct {
	Utilization *float64 `json:"utilization"`
	ResetsAt    *int64   `json:"resetsAt"`
	Status      string   `json:"status"`
}

// ParseRateLimitEvent decodes a stream-json line of type "rate_limit_event", as
// emitted by Claude Code for Agent SDK clients after each API response.
// Utilization there is a 0–1 fraction.
func ParseRateLimitEvent(line []byte) (*Snapshot, bool) {
	var ev struct {
		Type string `json:"type"`
		Info *struct {
			Status         string   `json:"status"`
			ResetsAt       *int64   `json:"resetsAt"`
			RateLimitType  string   `json:"rateLimitType"`
			Utilization    *float64 `json:"utilization"`
			UnifiedWindows *struct {
				FiveHour *sdkWindow `json:"five_hour"`
				SevenDay *sdkWindow `json:"seven_day"`
			} `json:"unifiedWindows"`
		} `json:"rate_limit_info"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.Type != "rate_limit_event" || ev.Info == nil {
		return nil, false
	}
	info := ev.Info
	s := &Snapshot{Status: info.Status, Source: SourceSDK, UpdatedAt: time.Now().Unix()}
	if uw := info.UnifiedWindows; uw != nil {
		if uw.FiveHour != nil {
			s.RateLimits.FiveHour = fromFraction(uw.FiveHour.Utilization, uw.FiveHour.ResetsAt, uw.FiveHour.Status)
		}
		if uw.SevenDay != nil {
			s.RateLimits.SevenDay = fromFraction(uw.SevenDay.Utilization, uw.SevenDay.ResetsAt, uw.SevenDay.Status)
		}
	}
	// Older Claude Code builds report only the representative window.
	if s.empty() && info.Utilization != nil {
		w := fromFraction(info.Utilization, info.ResetsAt, info.Status)
		switch info.RateLimitType {
		case "five_hour":
			s.RateLimits.FiveHour = w
		case "seven_day":
			s.RateLimits.SevenDay = w
		}
	}
	if s.empty() {
		return nil, false
	}
	return s, true
}

// HeaderGetter is satisfied by http.Header.
type HeaderGetter interface{ Get(string) string }

// ParseHeaders reads the anthropic-ratelimit-unified-* response headers of a
// Messages API call. A window absent from the headers has not started yet.
func ParseHeaders(h HeaderGetter) (*Snapshot, bool) {
	window := func(key string) Window {
		u, err := strconv.ParseFloat(h.Get("anthropic-ratelimit-unified-"+key+"-utilization"), 64)
		if err != nil {
			return Window{}
		}
		var reset *int64
		if r, err := strconv.ParseInt(h.Get("anthropic-ratelimit-unified-"+key+"-reset"), 10, 64); err == nil {
			reset = &r
		}
		return fromFraction(&u, reset, h.Get("anthropic-ratelimit-unified-"+key+"-status"))
	}
	s := &Snapshot{
		RateLimits: RateLimits{FiveHour: window("5h"), SevenDay: window("7d")},
		Status:     h.Get("anthropic-ratelimit-unified-status"),
		Source:     SourceProbe,
		UpdatedAt:  time.Now().Unix(),
	}
	if s.Status == "" && s.empty() {
		return nil, false
	}
	return s, true
}

func fromFraction(u *float64, resetsAt *int64, status string) Window {
	if u == nil {
		return Window{}
	}
	pct := math.Round(*u*10000) / 100 // 0.0912 -> 9.12
	w := Window{UsedPercentage: &pct, Status: status}
	if resetsAt != nil {
		r := *resetsAt
		w.ResetsAt = &r
	}
	return w
}

// ---- presentation --------------------------------------------------------------

// Summary renders e.g. "5h 24% · 7d 41% used · 3m ago", or "usage pending".
func Summary(slug string) string {
	s, ok := Load(slug)
	if !ok {
		return "usage pending"
	}
	now := time.Now().Unix()
	var parts []string
	if t := windowText("5h", s.RateLimits.FiveHour, now); t != "" {
		parts = append(parts, t)
	}
	if t := windowText("7d", s.RateLimits.SevenDay, now); t != "" {
		parts = append(parts, t)
	}
	if len(parts) == 0 {
		return "usage pending"
	}
	out := strings.Join(parts, " · ") + " used"
	if Limited(s, now) {
		out += " · LIMIT REACHED"
	}
	if s.UpdatedAt > 0 {
		out += " · " + Ago(now-s.UpdatedAt)
	}
	return out
}

func windowText(name string, w Window, now int64) string {
	pct, _, ok := w.Effective(now)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%s %.0f%%", name, pct)
}

// Limited reports whether a window is currently rejecting requests.
func Limited(s *Snapshot, now int64) bool {
	for _, w := range []Window{s.RateLimits.FiveHour, s.RateLimits.SevenDay} {
		if pct, reset, ok := w.Effective(now); ok && !reset && (w.Status == "rejected" || pct >= 100) {
			return true
		}
	}
	return false
}

// Ago formats an age in seconds as "just now", "5m ago", "3h ago", "2d ago".
func Ago(sec int64) string {
	switch {
	case sec < 60:
		return "just now"
	case sec < 3600:
		return fmt.Sprintf("%dm ago", sec/60)
	case sec < 86400:
		return fmt.Sprintf("%dh ago", sec/3600)
	default:
		return fmt.Sprintf("%dd ago", sec/86400)
	}
}

// Until formats a duration in seconds as "45m", "2h13m", "3d4h".
func Until(sec int64) string {
	if sec < 0 {
		sec = 0
	}
	d, h, m := sec/86400, sec%86400/3600, sec%3600/60
	switch {
	case d > 0:
		return fmt.Sprintf("%dd%dh", d, h)
	case h > 0:
		return fmt.Sprintf("%dh%02dm", h, m)
	default:
		return fmt.Sprintf("%dm", m)
	}
}

// Fingerprint is a stable signature of an account's usage, used to detect when
// two accounts are billing the same subscription. Empty when no data.
func Fingerprint(slug string) string {
	s, ok := Load(slug)
	if !ok {
		return ""
	}
	f, d := s.RateLimits.FiveHour, s.RateLimits.SevenDay
	if !f.Known() && !d.Known() {
		return ""
	}
	return fstr(f.UsedPercentage) + "|" + istr(f.ResetsAt) + "|" + fstr(d.UsedPercentage) + "|" + istr(d.ResetsAt)
}

// NearLimit returns the first still-active window at or above threshold
// percent, as ("5-hour"|"7-day", pct). ok is false when none is.
func NearLimit(slug string, threshold float64, now int64) (name string, pct float64, ok bool) {
	s, found := Load(slug)
	if !found {
		return "", 0, false
	}
	for _, c := range []struct {
		name string
		w    Window
	}{{"5-hour", s.RateLimits.FiveHour}, {"7-day", s.RateLimits.SevenDay}} {
		if p, reset, known := c.w.Effective(now); known && !reset && p >= threshold {
			return c.name, p, true
		}
	}
	return "", 0, false
}

func fstr(p *float64) string {
	if p == nil {
		return ""
	}
	return strconv.FormatFloat(*p, 'g', -1, 64)
}

func istr(p *int64) string {
	if p == nil {
		return ""
	}
	return strconv.FormatInt(*p, 10)
}
