// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build !linux

package agent

import (
	"errors"
	"os"
	"os/exec"
)

func configureJobProcess(*exec.Cmd) error {
	return errors.New("sandboxed process execution requires Linux")
}

func configureDaemonProcess(*exec.Cmd) {}
func stopJobProcess(process *os.Process) error {
	if process == nil {
		return os.ErrProcessDone
	}
	return process.Kill()
}
