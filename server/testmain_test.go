// SPDX-License-Identifier: AGPL-3.0-or-later
// Suite-wide PostgreSQL advisory lock and per-package test database setup.

package server

import (
	"database/sql"
	"os"
	"testing"

	"github.com/itskaism/kudeta/db"
	_ "github.com/jackc/pgx/v5/stdlib"
)

const suiteAdvisoryLockID = 7337741002

// TestMain holds one advisory lock for the whole server suite so cleanup DELETEs
// from this package cannot race the db/agent packages under `go test ./...`.
func TestMain(m *testing.M) {
	// Each package gets its own database (#80), which keeps shared tables out of
	// contention; the lock below is the remaining guard against cross-package runs.
	db.SuffixTestDatabase("server")
	dsn, _, err := db.DSN()
	if err != nil {
		os.Exit(m.Run())
	}
	conn, err := sql.Open("pgx", dsn)
	if err != nil || conn.Ping() != nil {
		os.Exit(m.Run())
	}
	defer conn.Close()
	if _, err := conn.Exec(`SELECT pg_advisory_lock($1)`, suiteAdvisoryLockID); err != nil {
		os.Exit(m.Run())
	}
	defer conn.Exec(`SELECT pg_advisory_unlock($1)`, suiteAdvisoryLockID) //nolint:errcheck
	os.Exit(m.Run())
}
