// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import "testing"

func TestSkillZipRejectsInvalidArchive(t *testing.T) {
	if _, err := newSkillZipReader([]byte("not a zip")); err == nil {
		t.Fatal("non-zip input should fail")
	}
}
