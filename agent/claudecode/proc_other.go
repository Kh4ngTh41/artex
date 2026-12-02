//go:build !unix

package claudecode

import "os/exec"

// setProcessGroup is a no-op where process groups are unavailable.
func setProcessGroup(*exec.Cmd) {}

// terminateGroup kills the child; there is no graceful group signal here.
func terminateGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

// killGroup kills the child.
func killGroup(cmd *exec.Cmd) { terminateGroup(cmd) }
