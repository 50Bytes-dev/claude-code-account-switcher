package launcher

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/leegunwoo98/claude-code-account-switcher/internal/usage"
)

const helperEnv = "CLAUDE_ACCOUNTS_TAP_HELPER"

const testEvent = `{"type":"rate_limit_event","rate_limit_info":{"status":"allowed","unifiedWindows":{"five_hour":{"utilization":0.42,"resetsAt":4102444800,"status":"allowed"},"seven_day":{"utilization":0.07,"resetsAt":4102444800,"status":"allowed"}}}}`

// TestMain lets the test binary double as a fake `claude` for runTapped.
func TestMain(m *testing.M) {
	switch os.Getenv(helperEnv) {
	case "stream":
		// Interleave large and small lines, split writes mid-line, then exit 3.
		os.Stdout.WriteString(`{"type":"system","subtype":"init"}` + "\n")
		os.Stdout.WriteString(`{"type":"assistant","text":"` + strings.Repeat("x", maxTapLine*2) + `"}` + "\n")
		os.Stdout.WriteString(testEvent[:40])
		time.Sleep(20 * time.Millisecond)
		os.Stdout.WriteString(testEvent[40:] + "\n")
		os.Stdout.WriteString(`{"type":"result"}`) // no trailing newline
		os.Exit(3)
	case "wait":
		os.Stdout.WriteString("ready\n")
		time.Sleep(10 * time.Second)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func helperCmd(t *testing.T, mode string) (string, []string, []string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return exe, []string{exe, "-test.run=^$"}, append(os.Environ(), helperEnv+"="+mode)
}

func TestStreamJSON(t *testing.T) {
	cases := []struct {
		args []string
		want bool
	}{
		{[]string{"--output-format", "stream-json", "--verbose"}, true},
		{[]string{"-p", "--output-format=stream-json"}, true},
		{[]string{"--output-format", "json"}, false},
		{[]string{"--continue"}, false},
		{[]string{"--output-format"}, false},
		{[]string{"--", "--output-format", "stream-json"}, false},
	}
	for _, c := range cases {
		if got := streamJSON(c.args); got != c.want {
			t.Errorf("streamJSON(%q) = %v", c.args, got)
		}
	}
}

func TestTapOptOut(t *testing.T) {
	args := []string{"--output-format", "stream-json"}
	t.Setenv("CLAUDE_SUBSCRIPTION_USAGE_TAP", "0")
	if tapEnabled(args) {
		t.Error("opt-out ignored")
	}
	t.Setenv("CLAUDE_SUBSCRIPTION_USAGE_TAP", "")
	if !tapEnabled(args) {
		t.Error("tap should be on by default for stream-json")
	}
}

func TestLineTapSplitsAndSkipsOverlong(t *testing.T) {
	var lines []string
	tap := lineTap{onLine: func(b []byte) { lines = append(lines, string(b)) }}
	tap.feed([]byte("ab"))
	tap.feed([]byte("c\nde"))
	tap.feed([]byte(strings.Repeat("z", maxTapLine+1)))
	tap.feed([]byte("\nshort\n\ntail"))
	tap.flush()
	want := []string{"abc", "short", "tail"}
	if fmt.Sprint(lines) != fmt.Sprint(want) {
		t.Errorf("lines = %q, want %q", lines, want)
	}
}

func TestLineTapSurvivesPanickingHandler(t *testing.T) {
	tap := lineTap{onLine: func([]byte) { panic("boom") }}
	tap.feed([]byte("x\ny\n")) // must not panic
}

func TestRunTappedRelaysStreamAndRecordsUsage(t *testing.T) {
	t.Setenv("CLAUDE_SUBSCRIPTIONS_USAGE_DIR", t.TempDir())
	bin, argv, env := helperCmd(t, "stream")

	var out bytes.Buffer
	ps, err := runTapped(bin, argv, env, &out, usageRecorder("t"))
	if err != nil {
		t.Fatal(err)
	}
	if ps.ExitCode() != 3 {
		t.Errorf("exit code = %d, want 3", ps.ExitCode())
	}

	want := `{"type":"system","subtype":"init"}` + "\n" +
		`{"type":"assistant","text":"` + strings.Repeat("x", maxTapLine*2) + `"}` + "\n" +
		testEvent + "\n" + `{"type":"result"}`
	if out.String() != want {
		t.Errorf("stdout not relayed verbatim (got %d bytes, want %d)", out.Len(), len(want))
	}

	snap, ok := usage.Load("t")
	if !ok {
		t.Fatal("usage not recorded")
	}
	if *snap.RateLimits.FiveHour.UsedPercentage != 42 || *snap.RateLimits.SevenDay.UsedPercentage != 7 {
		t.Errorf("recorded %+v", snap.RateLimits)
	}
	if snap.Source != usage.SourceSDK {
		t.Errorf("source = %q", snap.Source)
	}
}

func TestRunTappedStartFailure(t *testing.T) {
	ps, err := runTapped("/nonexistent/claude", []string{"/nonexistent/claude"}, nil, &bytes.Buffer{}, func([]byte) {})
	if err == nil || ps != nil {
		t.Errorf("want start error, got ps=%v err=%v", ps, err)
	}
}
