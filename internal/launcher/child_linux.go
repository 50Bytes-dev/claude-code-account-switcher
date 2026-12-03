package launcher

import (
	"os/exec"
	"syscall"
)

// configureChild makes the kernel terminate claude if the launcher dies without
// a chance to forward a signal (e.g. SIGKILL).
func configureChild(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM}
}
