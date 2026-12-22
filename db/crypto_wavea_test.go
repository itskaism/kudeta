// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"strings"
	"testing"
)

func TestSecretAADRowBindingAndLegacyCompat(t *testing.T) {
	useTestSecretKey(t)

	const aadRow1 = "llm_profiles:api_key:1"
	const aadRow2 = "llm_profiles:api_key:2"

	sealedV2, err := encryptSecretAAD("sk-row-one-secret", aadRow1)
	if err != nil {
		t.Fatalf("encryptSecretAAD: %v", err)
	}
	if !strings.HasPrefix(sealedV2, secretPrefixV2) {
		t.Fatalf("expected enc:v2: prefix, got %q", sealedV2)
	}

	// Decrypting with the matching AAD succeeds.
	got, err := decryptSecretAAD(sealedV2, aadRow1)
	if err != nil || got != "sk-row-one-secret" {
		t.Fatalf("decryptSecretAAD matching AAD: got=%q err=%v", got, err)
	}

	// Transplanting the ciphertext to a different row/AAD must fail.
	if _, err := decryptSecretAAD(sealedV2, aadRow2); err == nil {
		t.Fatal("cross-row AAD transplant unexpectedly decrypted")
	}
	if _, err := decryptSecretAAD(sealedV2, ""); err == nil {
		t.Fatal("empty AAD unexpectedly decrypted row-bound v2 ciphertext")
	}

	// Legacy enc:v1: rows remain decryptable through decryptSecretAAD.
	sealedV1, err := encryptSecret("legacy-v1-secret")
	if err != nil {
		t.Fatalf("encryptSecret: %v", err)
	}
	gotLegacy, err := decryptSecretAAD(sealedV1, aadRow1)
	if err != nil || gotLegacy != "legacy-v1-secret" {
		t.Fatalf("legacy v1 compat failed: got=%q err=%v", gotLegacy, err)
	}
}
