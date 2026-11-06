// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/itskaism/kudeta/db"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// configExecutor wires the tests to the real file helper and executor shell.
// In a built image both live at their fixed paths; locally the helper is built
// into a temporary directory and the repository script is used directly.
func configExecutor() (cleanup func()) {
	if _, err := os.Stat("/usr/local/bin/kudeta-files"); err == nil {
		_ = os.Setenv("KUDETA_FILES_HELPER", "/usr/local/bin/kudeta-files")
	} else if _, err := exec.LookPath("go"); err == nil {
		dir, err := os.MkdirTemp("", "kudeta-files-")
		if err == nil {
			bin := filepath.Join(dir, "kudeta-files")
			cmd := exec.Command("go", "build", "-o", bin, "../cmd/kudeta-files")
			cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
			if err := cmd.Run(); err == nil {
				_ = os.Setenv("KUDETA_FILES_HELPER", bin)
				cleanup = func() { _ = os.RemoveAll(dir) }
			}
		}
	}
	if _, err := os.Stat("/usr/local/opsec/bin/bash"); err != nil {
		if abs, err := filepath.Abs("../deploy/opsec/opsec-bash"); err == nil {
			_ = os.Setenv("KUDETA_EXECUTOR_SHELL", abs)
		}
	}
	if cleanup == nil {
		cleanup = func() {}
	}
	return cleanup
}

// TestMain gives the agent suite its own database and serializes it with an
// advisory lock, so DELETE cleanup here cannot race other packages under
// `go test ./...`.
func TestMain(m *testing.M) {
	cleanupExecutor := configExecutor()
	code := runSuite(m)
	cleanupExecutor()
	os.Exit(code)
}

func runSuite(m *testing.M) int {
	db.SuffixTestDatabase("agent")
	dsn, _, err := db.DSN()
	if err != nil {
		return m.Run()
	}
	conn, err := sql.Open("pgx", dsn)
	if err != nil || conn.Ping() != nil {
		return m.Run()
	}
	defer conn.Close()
	if _, err := conn.Exec(`SELECT pg_advisory_lock(7337741002)`); err != nil {
		return m.Run()
	}
	defer conn.Exec(`SELECT pg_advisory_unlock(7337741002)`) //nolint:errcheck
	return m.Run()
}
