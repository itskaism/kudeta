// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import "testing"

func TestCompanyScopeMutationLockKey(t *testing.T) {
	reserved := map[string]int64{
		"schema migration":         7337741001,
		"cross-package test suite": 7337741002,
	}
	for name, key := range reserved {
		if companyScopeMutationLock == key {
			t.Fatalf("scope mutation lock reuses the %s key %d", name, key)
		}
	}
}
