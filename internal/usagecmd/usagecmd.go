// Package usagecmd implements `claude-accounts usage`: a per-account table (or
// JSON document) of cached 5-hour and 7-day rate-limit usage, optionally
// refreshed with an explicit API probe.
package usagecmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/leegunwoo98/claude-code-account-switcher/internal/credstore"
	"github.com/leegunwoo98/claude-code-account-switcher/internal/probe"
	"github.com/leegunwoo98/claude-code-account-switcher/internal/registry"
	"github.com/leegunwoo98/claude-code-account-switcher/internal/usage"
)

// Usage is the command's help text.
const Usage = `usage: claude-accounts usage [--refresh] [--json] [slug...]

  Show cached 5-hour / 7-day usage for every subscription (or the given ones).
  Usage is captured automatically from interactive sessions (status line) and
  from Claude Agent SDK clients such as T3 Code (stream-json rate_limit_event).

  --refresh, -r   query the API now for fresh values (sends a 1-token request
                  per account; on an idle account this starts a 5-hour window)
  --json          print machine-readable JSON
`

// Run executes the command.
func Run(args []string) error {
	var refresh, asJSON bool
	var slugs []string
	for _, a := range args {
		switch a {
		case "--refresh", "-r":
			refresh = true
		case "--json":
			asJSON = true
		case "-h", "--help":
			fmt.Print(Usage)
			return nil
		default:
			if strings.HasPrefix(a, "-") {
				return fmt.Errorf("unknown flag %q\n%s", a, Usage)
			}
			slugs = append(slugs, strings.TrimPrefix(a, "claude-"))
		}
	}

	accounts, err := selectAccounts(slugs)
	if err != nil {
		return err
	}
	if len(accounts) == 0 {
		fmt.Println("No Claude subscriptions configured. Run: claude-accounts")
		return nil
	}

	var failed []string
	if refresh {
		for _, a := range accounts {
			if err := refreshOne(a); err != nil {
				fmt.Fprintf(os.Stderr, "%s: refresh failed: %v\n", a.Label, err)
				failed = append(failed, a.Label)
			}
		}
	}

	now := time.Now().Unix()
	if asJSON {
		err = writeJSON(os.Stdout, accounts, now)
	} else {
		writeTable(os.Stdout, accounts, now)
	}
	if err == nil && len(failed) > 0 {
		err = fmt.Errorf("could not refresh: %s", strings.Join(failed, ", "))
	}
	return err
}

func selectAccounts(slugs []string) ([]registry.Account, error) {
	all, err := registry.Load()
	if err != nil || len(slugs) == 0 {
		return all, err
	}
	var out []registry.Account
	for _, s := range slugs {
		a, ok := registry.Find(s)
		if !ok {
			return nil, fmt.Errorf("unknown subscription: %s", s)
		}
		out = append(out, a)
	}
	return out, nil
}

func refreshOne(a registry.Account) error {
	token, err := credstore.Get(a.Service)
	if err != nil {
		return err
	}
	if token == "" {
		return errors.New("no stored token")
	}
	ctx, cancel := context.WithTimeout(context.Background(), probe.Timeout)
	defer cancel()
	snap, err := probe.Fetch(ctx, nil, token)
	if err != nil {
		return err
	}
	return usage.Merge(a.Slug, snap)
}

// ---- table ---------------------------------------------------------------------

func writeTable(w io.Writer, accounts []registry.Account, now int64) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ACCOUNT\tCOMMAND\t5-HOUR\t7-DAY\tUPDATED\tSOURCE")
	for _, a := range accounts {
		s, ok := usage.Load(a.Slug)
		if !ok {
			fmt.Fprintf(tw, "%s\t%s\tpending\tpending\t—\t—\n", a.Label, a.Command())
			continue
		}
		updated := "—"
		if s.UpdatedAt > 0 {
			updated = usage.Ago(now - s.UpdatedAt)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", a.Label, a.Command(),
			cell(s.RateLimits.FiveHour, now), cell(s.RateLimits.SevenDay, now), updated, dash(s.Source))
	}
	tw.Flush()
}

// cell renders one window: "24% (resets 2h13m)", "0% (window reset)",
// "97% ⚠ (resets 4d1h)", "100% LIMIT (resets 3h05m)", or "—" when unknown.
func cell(win usage.Window, now int64) string {
	pct, reset, ok := win.Effective(now)
	if !ok {
		return "—"
	}
	if reset {
		return "0% (window reset)"
	}
	out := fmt.Sprintf("%.0f%%", pct)
	switch {
	case win.Status == "rejected" || pct >= 100:
		out += " LIMIT"
	case win.Status == "allowed_warning":
		out += " ⚠"
	}
	if win.ResetsAt != nil {
		out += " (resets " + usage.Until(*win.ResetsAt-now) + ")"
	}
	return out
}

func dash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}

// ---- json ----------------------------------------------------------------------

type jsonWindow struct {
	UsedPercentage float64 `json:"used_percentage"`
	ResetsAt       *int64  `json:"resets_at,omitempty"`
	Status         string  `json:"status,omitempty"`
	WindowReset    bool    `json:"window_reset"`
}

type jsonAccount struct {
	Slug      string      `json:"slug"`
	Label     string      `json:"label"`
	Command   string      `json:"command"`
	FiveHour  *jsonWindow `json:"five_hour"`
	SevenDay  *jsonWindow `json:"seven_day"`
	Status    string      `json:"status,omitempty"`
	Limited   bool        `json:"limited"`
	UpdatedAt int64       `json:"updated_at,omitempty"`
	Source    string      `json:"source,omitempty"`
}

func writeJSON(w io.Writer, accounts []registry.Account, now int64) error {
	out := make([]jsonAccount, 0, len(accounts))
	for _, a := range accounts {
		j := jsonAccount{Slug: a.Slug, Label: a.Label, Command: a.Command()}
		if s, ok := usage.Load(a.Slug); ok {
			j.FiveHour = toJSON(s.RateLimits.FiveHour, now)
			j.SevenDay = toJSON(s.RateLimits.SevenDay, now)
			j.Status, j.UpdatedAt, j.Source = s.Status, s.UpdatedAt, s.Source
			j.Limited = usage.Limited(s, now)
		}
		out = append(out, j)
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

func toJSON(win usage.Window, now int64) *jsonWindow {
	pct, reset, ok := win.Effective(now)
	if !ok {
		return nil
	}
	j := &jsonWindow{UsedPercentage: pct, ResetsAt: win.ResetsAt, Status: win.Status, WindowReset: reset}
	if reset {
		j.Status = "" // the cached status described the window that has ended
	}
	return j
}
