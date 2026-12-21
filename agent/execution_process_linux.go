// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build linux

package agent

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

func configureJobProcess(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	return nil
}

// configureDaemonProcess isolates a long-lived sandbox daemon into its own
// process group without Pdeathsig, avoiding spurious kills if the spawning Go
// OS thread exits while stdin EOF and explicit group kill still guarantee cleanup.
func configureDaemonProcess(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func stopJobProcess(process *os.Process) error {
	if process == nil {
		return os.ErrProcessDone
	}
	err := syscall.Kill(-process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}
