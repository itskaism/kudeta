// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import "testing"

// SetWorkers rejects a non-positive count before touching the settings store.
func TestSetWorkersRejectsZero(t *testing.T) {
	err := (&Manager{}).SetWorkers(0)
	if err == nil {
		t.Fatal("zero workers must be rejected")
	}
}
