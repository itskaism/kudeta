// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestJSONBCleanRemovesOnlyRealNULescapes(t *testing.T) {
	// A marshaled payload with a raw NUL byte: json.Marshal escapes it as
	// \u0000, which text accepts but jsonb rejects.
	raw, err := json.Marshal(map[string]string{"body": "ab\x00cd"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `\u0000`) {
		t.Fatalf("precondition: expected a NUL escape, got %s", raw)
	}
	cleaned := jsonbClean(raw)
	if strings.Contains(string(cleaned), `\u0000`) {
		t.Fatalf("NUL escape survived: %s", cleaned)
	}
	var decoded map[string]string
	if err := json.Unmarshal(cleaned, &decoded); err != nil {
		t.Fatalf("cleaned bytes are not JSON: %v (%s)", err, cleaned)
	}
	if decoded["body"] != "abcd" {
		t.Fatalf("NUL was not dropped: %q", decoded["body"])
	}

	// A doubled backslash before u0000 is literal text and must survive.
	literal := []byte(`{"body":"\\u0000"}`)
	if got := jsonbClean(literal); string(got) != string(literal) {
		t.Fatalf("literal \\\\\\\\u0000 altered: %s", got)
	}

	// Without any NUL escape the input is returned untouched.
	plain := []byte(`{"body":"hello"}`)
	if got := jsonbClean(plain); string(got) != string(plain) {
		t.Fatalf("plain JSON altered: %s", got)
	}
}

func TestJSONBCleanNestedAndAdjacentEscapes(t *testing.T) {
	// Nested RawMessage content and several NULs in a row all get removed,
	// while the surrounding escapes stay intact.
	in := []byte(`{"outer":{"inner":"a\u0000b\u0000c"},"x":"\n\u0000"}`)
	got := string(jsonbClean(in))
	if strings.Contains(got, `\u0000`) {
		t.Fatalf("escapes left behind: %s", got)
	}
	if !strings.Contains(got, `\n`) {
		t.Fatalf("unrelated escape dropped: %s", got)
	}
	if !json.Valid([]byte(got)) {
		t.Fatalf("result is invalid JSON: %s", got)
	}
}
