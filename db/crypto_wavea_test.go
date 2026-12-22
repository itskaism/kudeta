// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"context"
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

func TestUpgradeSecretsToV2AAD(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()

	// Seed a legacy enc:v1: API key directly in llm_profiles.
	v1Key, err := encryptSecret("sk-legacy-profile-key")
	if err != nil {
		t.Fatalf("encryptSecret: %v", err)
	}
	var profID int64
	if err := d.QueryRow(`INSERT INTO llm_profiles(name,format,model,api_key) VALUES('v1-upgrade-test','openai','gpt-5',$1) RETURNING id`, v1Key).Scan(&profID); err != nil {
		t.Fatalf("seed v1 profile: %v", err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM llm_profiles WHERE id=$1`, profID) })

	// Reset the one-shot upgrade marker and run upgradeSecretsToV2AAD.
	_, _ = d.Exec(`DELETE FROM settings WHERE key=$1`, secretUpgradeV2ID)
	if err := d.upgradeSecretsToV2AAD(ctx, d.DB); err != nil {
		t.Fatalf("upgradeSecretsToV2AAD: %v", err)
	}

	var stored string
	if err := d.QueryRow(`SELECT api_key FROM llm_profiles WHERE id=$1`, profID).Scan(&stored); err != nil {
		t.Fatalf("query upgraded profile: %v", err)
	}
	if !strings.HasPrefix(stored, secretPrefixV2) {
		t.Fatalf("expected enc:v2: after upgrade, got %q", stored)
	}
	plain, err := decryptSecretAAD(stored, llmProfileAPIKeyAAD(profID))
	if err != nil || plain != "sk-legacy-profile-key" {
		t.Fatalf("upgraded profile failed row-bound decrypt: plain=%q err=%v", plain, err)
	}
	// Transplanting to another row AAD must fail now.
	if _, err := decryptSecretAAD(stored, llmProfileAPIKeyAAD(profID+999)); err == nil {
		t.Fatal("upgraded v2 secret decrypted under wrong row AAD")
	}
}
