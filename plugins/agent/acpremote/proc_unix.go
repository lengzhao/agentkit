//go:build unix

package acpremote

import (
	"os/exec"
	"syscall"
	"time"
)

func configureCmdProcessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// configureCmdGroupCancel makes context cancellation kill the whole process
// group, not just the leader, so children (e.g. what npx launches) do not
// outlive a shutdown. It runs while the leader is still unreaped, so its pid
// cannot have been reused. cmd must come from exec.CommandContext.
func configureCmdGroupCancel(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		if pgid, err := syscall.Getpgid(cmd.Process.Pid); err == nil {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		}
		return cmd.Process.Kill()
	}
}

func terminateProcessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err != nil {
		// The leader is gone and its pid may already be reused: never signal
		// -pid here. Context cancellation kills the group (configureCmdGroupCancel).
		_ = cmd.Process.Kill()
		return
	}
	_ = syscall.Kill(-pgid, syscall.SIGTERM)
	time.Sleep(200 * time.Millisecond)
	_ = syscall.Kill(-pgid, syscall.SIGKILL)
}
