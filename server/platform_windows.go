// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build windows

package server

import (
	"os"
	"syscall"
	"unsafe"
)

// os.Root enforces path containment and refuses symlink escapes on Windows;
// POSIX O_NOFOLLOW and O_NONBLOCK constants do not exist on Windows.
const safeReadOpenFlags = os.O_RDONLY

func isSymlinkLoopErr(error) bool { return false }

var procGetDiskFreeSpaceExW = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")

// diskFreeBytes reports the space available to the caller on the filesystem
// holding dir via Win32 GetDiskFreeSpaceExW.
func diskFreeBytes(dir string) (int64, error) {
	ptr, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return 0, err
	}
	var freeBytesAvailable uint64
	r1, _, callErr := procGetDiskFreeSpaceExW.Call(
		uintptr(unsafe.Pointer(ptr)),
		uintptr(unsafe.Pointer(&freeBytesAvailable)),
		0,
		0,
	)
	if r1 == 0 {
		return 0, callErr
	}
	return int64(freeBytesAvailable), nil
}
