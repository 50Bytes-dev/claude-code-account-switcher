//go:build windows

package launcher

import (
	"os"
	"os/exec"
)

// forwardSignals are caught so the launcher outlives the child; the child shares
// the console and receives Ctrl-C/Ctrl-Break itself.
var forwardSignals = []os.Signal{os.Interrupt}

func forward(*os.Process, os.Signal, bool) {}

func configureChild(*exec.Cmd) {}

// exitLike terminates the launcher with the child's exit code.
func exitLike(ps *os.ProcessState) { os.Exit(ps.ExitCode()) }
