// SPDX-License-Identifier: AGPL-3.0-or-later
//go:build windows

package agent

import "os"

// os.Root enforces path containment and refuses symlink escapes on Windows;
// POSIX O_NONBLOCK and O_NOFOLLOW constants do not exist in syscall on Windows.
const executionArtifactReadFlags = os.O_RDONLY
