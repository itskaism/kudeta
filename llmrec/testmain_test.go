// SPDX-License-Identifier: AGPL-3.0-or-later

package llmrec

import (
	"os"
	"testing"

	"github.com/itskaism/kudeta/db"
)

// TestMain points the suite at its own suffixed database so a parallel ./...
// run cannot contend with other packages.
func TestMain(m *testing.M) {
	db.SuffixTestDatabase("llmrec")
	os.Exit(m.Run())
}
