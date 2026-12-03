//go:build !windows

package launcher

import (
	"bufio"
	"io"
	"syscall"
	"testing"
	"time"
)

// signalAfterReady sends sig to the launcher (this process) once the child has
// printed its first line, then relays the rest of the stream.
type signalAfterReady struct {
	w    io.Writer
	sig  syscall.Signal
	sent bool
}

func (s *signalAfterReady) Write(p []byte) (int, error) {
	if !s.sent {
		s.sent = true
		go func() {
			time.Sleep(50 * time.Millisecond)
			_ = syscall.Kill(syscall.Getpid(), s.sig)
		}()
	}
	return s.w.Write(p)
}

func TestRunTappedForwardsSignals(t *testing.T) {
	bin, argv, env := helperCmd(t, "wait")
	pr, pw := io.Pipe()
	go func() { _, _ = io.Copy(io.Discard, bufio.NewReader(pr)) }()
	defer pw.Close()

	start := time.Now()
	ps, err := runTapped(bin, argv, env, &signalAfterReady{w: pw, sig: syscall.SIGTERM}, func([]byte) {})
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("SIGTERM was not forwarded to the child")
	}
	ws, ok := ps.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGTERM {
		t.Errorf("child status = %v, want killed by SIGTERM", ps)
	}
}
