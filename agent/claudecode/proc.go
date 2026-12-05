package claudecode

import "os/exec"

// SetProcessGroup puts cmd in its own process group (where supported) so
// TerminateGroup and KillGroup reach the whole tree. Call before Start.
func SetProcessGroup(cmd *exec.Cmd) { setProcessGroup(cmd) }

// TerminateGroup sends SIGTERM to cmd's process group.
func TerminateGroup(cmd *exec.Cmd) { terminateGroup(cmd) }

// KillGroup sends SIGKILL to cmd's process group.
func KillGroup(cmd *exec.Cmd) { killGroup(cmd) }
