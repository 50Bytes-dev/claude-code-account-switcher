//go:build !linux && !windows

package launcher

import "os/exec"

// configureChild is a no-op where the platform has no parent-death signal; a
// killed launcher still closes claude's stdout, so claude stops on its next
// write.
func configureChild(*exec.Cmd) {}
