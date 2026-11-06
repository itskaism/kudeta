// SPDX-License-Identifier: AGPL-3.0-or-later

package intercept

import (
	"database/sql"
	"os"
	"testing"

	"github.com/itskaism/kudeta/db"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// TestMain gives this package its own database and serialises startup against
// the other database-backed suites.
func TestMain(m *testing.M) {
	if _, _, err := db.DSN(); err != nil {
		// Local development fallback; still skipped when the server is down.
		_ = os.Setenv("KUDETA_PG_DSN", "postgres:///kudeta_cr_intercept?host=/var/run/postgresql&sslmode=disable")
	}
	db.SuffixTestDatabase("intercept")
	dsn, _, err := db.DSN()
	if err != nil {
		os.Exit(m.Run())
	}
	conn, err := sql.Open("pgx", dsn)
	if err != nil || conn.Ping() != nil {
		os.Exit(m.Run())
	}
	defer conn.Close()
	if _, err := conn.Exec(`SELECT pg_advisory_lock(7337741003)`); err != nil {
		os.Exit(m.Run())
	}
	defer conn.Exec(`SELECT pg_advisory_unlock(7337741003)`) //nolint:errcheck
	os.Exit(m.Run())
}
