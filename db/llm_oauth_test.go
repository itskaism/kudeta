// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestLLMOAuthAccountEncryptedAtRestAndProfileJoin(t *testing.T) {
	pg, _ := openExploration(t, "oauth-test", "goal")
	profID, err := pg.SaveProfile(&LLMProfile{
		Name:      "Claude Pro Test",
		Format:    "anthropic",
		BaseURL:   "https://api.anthropic.com",
		Model:     "claude-sonnet-4-5",
		Streaming: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.DeleteProfile(profID) })

	exp := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	err = pg.UpsertLLMOAuthAccount(context.Background(), LLMOAuthAccount{
		ProfileID:    profID,
		ProviderID:   "anthropic",
		AuthMode:     "oauth_pkce",
		AccessToken:  "access-secret-value-999",
		RefreshToken: "refresh-secret-value-888",
		ExpiresAt:    &exp,
		AccountID:    "acct-uuid-1",
		Email:        "op@example.com",
		ExtraJSON:    `{"org":"team-1"}`,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Raw database columns must be AES-256-GCM sealed (enc:v1:), never plaintext.
	var rawAccess, rawRefresh, rawExtra string
	if err := pg.QueryRow(`SELECT access_token, refresh_token, extra_json FROM llm_oauth_accounts WHERE profile_id=$1`, profID).
		Scan(&rawAccess, &rawRefresh, &rawExtra); err != nil {
		t.Fatal(err)
	}
	for label, raw := range map[string]string{"access": rawAccess, "refresh": rawRefresh, "extra": rawExtra} {
		if !strings.HasPrefix(raw, secretPrefix) {
			t.Fatalf("raw %s column is not encrypted: %q", label, raw)
		}
		if strings.Contains(raw, "secret-value") || strings.Contains(raw, "team-1") {
			t.Fatalf("plaintext leaked in raw %s column", label)
		}
	}

	// Decrypted load restores exact token fields.
	got, err := pg.GetLLMOAuthAccount(context.Background(), profID)
	if err != nil || got == nil {
		t.Fatalf("GetLLMOAuthAccount got=%+v err=%v", got, err)
	}
	if got.AccessToken != "access-secret-value-999" || got.RefreshToken != "refresh-secret-value-888" || got.Email != "op@example.com" {
		t.Fatalf("unexpected decrypted account: %+v", got)
	}

	// ListProfiles returns non-secret OAuth metadata without secrets.
	profiles, err := pg.ListProfiles()
	if err != nil {
		t.Fatal(err)
	}
	var found *LLMProfile
	for _, p := range profiles {
		if p.ID == profID {
			found = p
			break
		}
	}
	if found == nil {
		t.Fatal("profile missing from ListProfiles")
	}
	if found.OAuthProvider != "anthropic" || found.OAuthEmail != "op@example.com" || !found.OAuthRefreshable || found.OAuthExpiresAt == nil {
		t.Fatalf("profile missing joined OAuth metadata: %+v", found)
	}
	if found.APIKey != "" {
		t.Fatal("ListProfiles should not populate APIKey")
	}

	// PoolProfiles admits OAuth-backed profiles even without a static API key.
	pool, err := pg.PoolProfiles()
	if err != nil {
		t.Fatal(err)
	}
	inPool := false
	for _, p := range pool {
		if p.ID == profID {
			inPool = true
			break
		}
	}
	if !inPool {
		t.Fatal("OAuth-backed profile was excluded from PoolProfiles")
	}

	// Disconnect removes the OAuth row cleanly.
	if err := pg.DeleteLLMOAuthAccount(context.Background(), profID); err != nil {
		t.Fatal(err)
	}
	after, err := pg.GetLLMOAuthAccount(context.Background(), profID)
	if err != nil || after != nil {
		t.Fatalf("expected nil after delete, got %+v err=%v", after, err)
	}
}
