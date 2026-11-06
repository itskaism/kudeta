// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"errors"
	"strings"
	"testing"
)

// The write path of the notification API returns these messages verbatim in
// 400 bodies, so each one must be Korean while keeping the Latin field names
// an operator has to fix.

func TestFilterValidateErrorIsKorean(t *testing.T) {
	err := (Filter{MinSeverity: "hgih"}).Validate()
	if err == nil {
		t.Fatal("typo accepted")
	}
	assertKorean(t, "Filter.Validate", err.Error())
	// The accepted values are a config enum and stay Latin.
	for _, token := range []string{"low", "medium", "high", "critical"} {
		if !strings.Contains(err.Error(), token) {
			t.Errorf("accepted value %q missing: %q", token, err)
		}
	}
}

func TestPrepareConfigUpdateUnknownKindErrorIsKorean(t *testing.T) {
	_, err := PrepareConfigUpdate("not-a-kind", nil, nil)
	if err == nil {
		t.Fatal("unknown kind accepted")
	}
	assertKorean(t, "PrepareConfigUpdate(unknown kind)", err.Error())
}

func TestDestinationChangedErrorIsKorean(t *testing.T) {
	_, err := PrepareConfigUpdate("webhook",
		map[string]any{
			"url":     "https://old.example/hook",
			"headers": map[string]any{"Authorization": "Bearer x"},
		},
		map[string]any{"url": "https://new.example/hook"},
	)
	if err == nil {
		t.Fatal("destination swap accepted")
	}
	var typed *ErrDestinationChangedWithoutCredentials
	if !errors.As(err, &typed) {
		t.Fatalf("want the typed error, got %T", err)
	}
	assertKorean(t, "ErrDestinationChangedWithoutCredentials", err.Error())
	// The remedy must be stated, and both key names must appear.
	for _, token := range []string{"url", "headers"} {
		if !strings.Contains(err.Error(), token) {
			t.Errorf("key %q missing: %q", token, err)
		}
	}
	if !strings.Contains(err.Error(), "다시 입력") {
		t.Errorf("remedy missing: %q", err)
	}
}

func TestNestedMaskErrorIsKorean(t *testing.T) {
	_, err := PrepareConfigUpdate("webhook", map[string]any{},
		map[string]any{"headers": map[string]any{"Authorization": MaskedPrefix + ":…abc123"}})
	if err == nil {
		t.Fatal("nested sentinel accepted")
	}
	assertKorean(t, "rejectMaskedInContainers", err.Error())
	if !strings.Contains(err.Error(), MaskedPrefix) {
		t.Errorf("marker should be shown: %q", err)
	}
}

func TestErrDestinationChangedErrorShape(t *testing.T) {
	err := &ErrDestinationChangedWithoutCredentials{
		Changed: []string{"host", "port"},
		Missing: []string{"password"},
	}
	msg := err.Error()
	if !strings.HasPrefix(msg, "대상 주소(host, port)가 변경되었습니다") {
		t.Errorf("changed keys should be listed in order: %q", msg)
	}
	if !strings.Contains(msg, "자격 증명 필드(password)") {
		t.Errorf("missing keys should be listed in order: %q", msg)
	}
	if !strings.Contains(msg, "이전 주소에만 유효") {
		t.Errorf("the reason should be given: %q", msg)
	}
}
