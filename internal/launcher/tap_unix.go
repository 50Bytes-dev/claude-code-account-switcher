//go:build !windows

package launcher

import (
	"os"
	"os/signal"
	"syscall"
	"time"
)

// forwardSignals are relayed from the launcher to the tapped claude child.
var forwardSignals = []os.Signal{
	syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP,
	syscall.SIGQUIT, syscall.SIGUSR1, syscall.SIGUSR2,
}

// forward relays sig to the child. When stdin is a terminal, Ctrl-C/Ctrl-\
// already reach the child through the shared process group, so relaying them
// again would deliver a double interrupt.
func forward(p *os.Process, sig os.Signal, stdinTTY bool) {
	if stdinTTY && (sig == syscall.SIGINT || sig == syscall.SIGQUIT) {
		return
	}
	_ = p.Signal(sig)
}

// exitLike terminates the launcher with the child's exit status: the same exit
// code, or the same fatal signal so the SDK reports it identically.
func exitLike(ps *os.ProcessState) {
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		sig := ws.Signal()
		signal.Reset(sig)
		_ = syscall.Kill(os.Getpid(), sig)
		time.Sleep(200 * time.Millisecond) // signal delivery is asynchronous
		os.Exit(128 + int(sig))
	}
	os.Exit(ps.ExitCode())
}
