// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"database/sql"
	"os"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// TestMain points the suite at its own database and serializes it against the
// agent and server suites, which take the same advisory lock. The per-package
// suffix keeps parallel package binaries off one another's tables; the lock
// still guards the packages that deliberately share a database.
func TestMain(m *testing.M) {
	SuffixTestDatabase("db")
	dsn, _, err := DSN()
	if err != nil {
		os.Exit(m.Run()) // no PostgreSQL configured: DB tests skip themselves
	}
	conn, err := sql.Open("pgx", dsn)
	if err != nil || conn.Ping() != nil {
		os.Exit(m.Run())
	}
	if _, err := conn.Exec(`SELECT pg_advisory_lock(7337741002)`); err != nil {
		conn.Close()
		os.Exit(m.Run())
	}
	code := m.Run()
	_, _ = conn.Exec(`SELECT pg_advisory_unlock(7337741002)`)
	conn.Close()
	os.Exit(code)
}
