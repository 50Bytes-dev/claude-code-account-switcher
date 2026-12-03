// Package statusline implements the `claude-accounts statusline` command that
// Claude Code runs as its status line. It prints the active account name (so a
// session always shows which subscription it uses) plus live usage, and caches
// the rate limits for `doctor` / `list`. It is pure Go — no zsh dependency.
package statusline

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/leegunwoo98/claude-code-account-switcher/internal/usage"
)

type window struct {
	Used *float64 `json:"used_percentage"`
}

type payload struct {
	RateLimits *struct {
		FiveHour window `json:"five_hour"`
		SevenDay window `json:"seven_day"`
	} `json:"rate_limits"`
}

// Run reads the status-line JSON from stdin and prints the status line.
func Run() {
	label := os.Getenv("CLAUDE_SUBSCRIPTION_LABEL")
	slug := os.Getenv("CLAUDE_SUBSCRIPTION_SLUG")
	if label == "" {
		label = slug
	}
	if label == "" {
		return // not launched through the switcher
	}

	data, _ := io.ReadAll(os.Stdin)
	var p payload
	_ = json.Unmarshal(data, &p)

	if slug != "" && validSlug(slug) {
		cacheUsage(slug, data)
	}

	out := label
	if p.RateLimits != nil {
		var parts []string
		if u := p.RateLimits.FiveHour.Used; u != nil {
			parts = append(parts, fmt.Sprintf("5h %.0f%%", *u))
		}
		if u := p.RateLimits.SevenDay.Used; u != nil {
			parts = append(parts, fmt.Sprintf("7d %.0f%%", *u))
		}
		if len(parts) > 0 {
			out += "  ·  " + strings.Join(parts, " · ")
		}
	}
	fmt.Print(out)
}

// cacheUsage stores the payload's rate limits as the account's usage snapshot,
// read by list / usage / doctor.
func cacheUsage(slug string, data []byte) {
	if snap, ok := usage.ParseStatusLine(data); ok {
		_ = usage.Merge(slug, snap)
	}
}

func validSlug(s string) bool {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return s != ""
}
