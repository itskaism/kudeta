// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build !windows

package agent

import (
	"os"
	"syscall"
)

const executionArtifactReadFlags = os.O_RDONLY | syscall.O_NONBLOCK | syscall.O_NOFOLLOW
