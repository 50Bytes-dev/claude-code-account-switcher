package launcher

// Claude Agent SDK clients (T3 Code, custom SDK apps, ...) drive Claude Code
// headlessly with --output-format stream-json. In that mode the status line —
// the switcher's usual source of rate-limit data — never runs, but Claude Code
// emits a "rate_limit_event" line on stdout after every API response.
//
// When the launcher sees stream-json output it therefore runs claude as a child
// instead of exec-ing it, and relays stdout byte-for-byte while picking those
// events out into the account's usage cache. stdin and stderr are inherited
// directly, signals are forwarded and the child's exit status is mirrored, so
// the SDK client sees no difference and needs no changes.

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"time"

	"github.com/leegunwoo98/claude-code-account-switcher/internal/usage"
)

// maxTapLine bounds how much of one stdout line is buffered for inspection.
// rate_limit_event lines are well under 1 KiB; longer lines (tool output,
// file contents) are still relayed in full, just not inspected.
const maxTapLine = 64 << 10

// drainTimeout is how long stdout is drained after claude exits. A background
// grandchild that inherited claude's stdout could otherwise hold it open.
const drainTimeout = 2 * time.Second

var rateLimitMarker = []byte(`"rate_limit_event"`)

// tapEnabled reports whether the launch should be tapped for usage: claude is
// producing stream-json and the user has not opted out.
func tapEnabled(args []string) bool {
	if v := os.Getenv("CLAUDE_SUBSCRIPTION_USAGE_TAP"); v == "0" || v == "false" || v == "off" {
		return false
	}
	return streamJSON(args)
}

// streamJSON reports whether claude args request --output-format stream-json.
func streamJSON(args []string) bool {
	for i, a := range args {
		switch {
		case a == "--":
			return false
		case a == "--output-format=stream-json":
			return true
		case a == "--output-format" && i+1 < len(args) && args[i+1] == "stream-json":
			return true
		}
	}
	return false
}

// usageRecorder returns a line handler that caches rate_limit_event data.
func usageRecorder(slug string) func([]byte) {
	return func(line []byte) {
		if !bytes.Contains(line, rateLimitMarker) {
			return
		}
		if snap, ok := usage.ParseRateLimitEvent(line); ok {
			_ = usage.Merge(slug, snap)
		}
	}
}

// execTapped runs claude with its stdout tapped for usage and then exits the
// way claude did. It returns only if claude could not be started.
func execTapped(bin string, argv, env []string, slug string) error {
	ps, err := runTapped(bin, argv, env, os.Stdout, usageRecorder(slug))
	if ps == nil {
		return err
	}
	exitLike(ps)
	return nil
}

// runTapped starts claude with a piped stdout, copies it to out while feeding
// complete lines to onLine, forwards signals, and returns claude's exit state.
func runTapped(bin string, argv, env []string, out io.Writer, onLine func([]byte)) (*os.ProcessState, error) {
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(bin)
	cmd.Args = argv
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, pw, os.Stderr
	configureChild(cmd)

	sigs := make(chan os.Signal, 8)
	signal.Notify(sigs, forwardSignals...)
	defer signal.Stop(sigs)

	if err := cmd.Start(); err != nil {
		pr.Close()
		pw.Close()
		return nil, err
	}
	pw.Close() // the child holds the only write end now

	copied := make(chan struct{})
	go func() {
		defer close(copied)
		pump(pr, out, onLine)
	}()

	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()

	stdinTTY := isTerminal(os.Stdin)
	var werr error
wait:
	for {
		select {
		case sig := <-sigs:
			forward(cmd.Process, sig, stdinTTY)
		case werr = <-waited:
			break wait
		}
	}

	select {
	case <-copied:
	case <-time.After(drainTimeout):
		pr.Close()
	}

	if _, isExit := werr.(*exec.ExitError); werr != nil && !isExit {
		return cmd.ProcessState, werr
	}
	return cmd.ProcessState, nil
}

// pump relays r to w unchanged and reports each complete line to onLine. The
// write always happens before inspection, so the tap adds no latency to the
// stream. If w fails (the client went away), r is closed so the child sees a
// broken pipe, exactly as it would without the tap.
func pump(r io.ReadCloser, w io.Writer, onLine func([]byte)) {
	tap := lineTap{onLine: onLine}
	buf := make([]byte, 64<<10)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				r.Close()
				return
			}
			tap.feed(buf[:n])
		}
		if err != nil {
			tap.flush()
			return
		}
	}
}

// lineTap splits a byte stream into lines, buffering at most maxTapLine bytes
// per line; longer lines are skipped.
type lineTap struct {
	buf      []byte
	overflow bool
	onLine   func([]byte)
}

func (t *lineTap) feed(p []byte) {
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		chunk := p
		if i >= 0 {
			chunk = p[:i]
		}
		if !t.overflow {
			if len(t.buf)+len(chunk) > maxTapLine {
				t.overflow = true
				t.buf = t.buf[:0]
			} else {
				t.buf = append(t.buf, chunk...)
			}
		}
		if i < 0 {
			return
		}
		t.emit()
		p = p[i+1:]
	}
}

func (t *lineTap) flush() { t.emit() }

func (t *lineTap) emit() {
	if !t.overflow && len(t.buf) > 0 {
		func() {
			defer func() { _ = recover() }() // inspection must never break the relay
			t.onLine(t.buf)
		}()
	}
	t.buf = t.buf[:0]
	t.overflow = false
}

// isTerminal reports whether f is an interactive terminal (a character device
// other than /dev/null).
func isTerminal(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	if null, err := os.Stat(os.DevNull); err == nil && os.SameFile(fi, null) {
		return false
	}
	return true
}
