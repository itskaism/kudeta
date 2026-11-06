// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"fmt"
	"strings"
	"testing"
	"unicode"
)

// Skill upload errors are shown in the skills page, so they stay Korean and no
// compression display name may retain Han characters.

func TestSkillZipErrorsLocalized(t *testing.T) {
	assertKoreanError(t, "parse", fmt.Errorf(errSkillZipParse, fmt.Errorf("boom")).Error())
	assertKoreanError(t, "encrypted", fmt.Sprintf(errSkillZipEncrypted, "demo/SKILL.md"))
	assertKoreanError(t, "unsupported", fmt.Sprintf(errSkillZipUnsupported, "LZMA", 14, "demo/SKILL.md"))

	if _, err := newSkillZipReader([]byte("not a zip")); err == nil {
		t.Fatal("non-zip input should fail")
	} else {
		assertKoreanError(t, "reader", err.Error())
		if !strings.Contains(err.Error(), "압축 파일") {
			t.Fatalf("error = %q, want an archive hint", err.Error())
		}
	}

	for method, name := range zipMethodNames {
		for _, r := range name {
			if unicode.Is(unicode.Han, r) {
				t.Fatalf("zipMethodNames[%d] = %q still contains Han", method, name)
			}
		}
	}
	assertKoreanError(t, "aes", zipMethodName(zipMethodAES))
	assertKoreanError(t, "unknown", zipMethodName(0xffff))
}
