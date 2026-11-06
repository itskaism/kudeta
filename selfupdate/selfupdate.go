// SPDX-License-Identifier: AGPL-3.0-or-later

// Package selfupdate performs one-click binary updates: fetch a release,
// verify it, stage it, and swap it in on the next process start. The supervisor
// script only restarts the process; download, checksum, smoke test, swap and
// rollback live here so the error-prone half exists once instead of in both a
// shell and a batch script.
//
// A successful upgrade takes three starts: the running server stages a new
// binary and exits with ExitRestart; the restarted old binary bootstraps and
// installs it, exiting with ExitRestart again; the new binary then counts its
// own startup attempts and calls Settle once it has stayed up. Any failure
// leaves the previous binary in place.
package selfupdate

import (
	"os"
	"strings"
)

// ExitRestart asks the supervisor to restart immediately. It is EX_TEMPFAIL
// and is not counted as a crash.
const ExitRestart = 75

// maxAttempts is how many starts a freshly installed version gets before it is
// rolled back. A start that reaches Settle clears the counter.
const maxAttempts = 3

// InDocker reports whether the process runs in a container. Swapping the
// container's writable layer is lost when the container is recreated, so the UI
// needs to explain that mode.
func InDocker() bool {
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	b, err := os.ReadFile("/proc/1/cgroup")
	if err != nil {
		return false
	}
	s := string(b)
	return strings.Contains(s, "docker") || strings.Contains(s, "containerd")
}
