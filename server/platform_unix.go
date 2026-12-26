// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build !windows

package server

import (
	"errors"
	"os"
	"syscall"
)

const safeReadOpenFlags = os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK

func isSymlinkLoopErr(err error) bool {
	return errors.Is(err, syscall.ELOOP)
}

// diskFreeBytes reports the space available to unprivileged users on the
// filesystem holding dir.
func diskFreeBytes(dir string) (int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return 0, err
	}
	return int64(stat.Bavail) * int64(stat.Bsize), nil
}
