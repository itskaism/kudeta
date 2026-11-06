// SPDX-License-Identifier: AGPL-3.0-or-later

package evidence

import (
	"context"
	"os"
	"testing"

	"github.com/itskaism/kudeta/db"
)

// TestMain gives this package a database of its own and serializes the suite
// with an advisory lock held on one pinned connection.
func TestMain(m *testing.M) {
	db.SuffixTestDatabase("evidence")
	if os.Getenv("KUDETA_PG_DSN") == "" {
		os.Exit(m.Run())
	}
	os.Exit(runSuite(m))
}

func runSuite(m *testing.M) int {
	pg, err := db.Open(os.Getenv("KUDETA_PG_DSN"))
	if err != nil {
		panic(err)
	}
	defer pg.Close()
	conn, err := pg.Conn(context.Background())
	if err != nil {
		panic(err)
	}
	defer conn.Close()
	if _, err = conn.ExecContext(context.Background(), `SELECT pg_advisory_lock(7337741002)`); err != nil {
		panic(err)
	}
	defer conn.ExecContext(context.Background(), `SELECT pg_advisory_unlock(7337741002)`)
	return m.Run()
}
