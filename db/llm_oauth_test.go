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

func TestLLMOAuthPoolAccountsEncryptedCRUD(t *testing.T) {
	pg, _ := openExploration(t, "oauth-pool-test", "goal")
	profID, err := pg.SaveProfile(&LLMProfile{
		Name:      "Claude Multi Pool Test",
		Format:    "anthropic",
		BaseURL:   "https://api.anthropic.com",
		Model:     "claude-sonnet-4-5",
		Streaming: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.DeleteProfile(profID) })

	ctx := context.Background()
	exp := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	id1, err := pg.AddLLMOAuthPoolAccount(ctx, LLMOAuthPoolAccount{
		ProfileID:    profID,
		ProviderID:   "anthropic",
		AuthMode:     "oauth_pkce",
		AccessToken:  "pool-access-1",
		RefreshToken: "pool-refresh-1",
		ExpiresAt:    &exp,
		AccountID:    "acct-pool-1",
		Email:        "p1@example.com",
		ExtraJSON:    `{"tier":"max"}`,
	})
	if err != nil || id1 <= 0 {
		t.Fatalf("AddLLMOAuthPoolAccount #1 id=%d err=%v", id1, err)
	}
	id2, err := pg.AddLLMOAuthPoolAccount(ctx, LLMOAuthPoolAccount{
		ProfileID:    profID,
		ProviderID:   "anthropic",
		AuthMode:     "oauth_pkce",
		AccessToken:  "pool-access-2",
		RefreshToken: "pool-refresh-2",
		AccountID:    "acct-pool-2",
		Email:        "p2@example.com",
	})
	if err != nil || id2 <= id1 {
		t.Fatalf("AddLLMOAuthPoolAccount #2 id=%d err=%v", id2, err)
	}

	// Verify encryption at rest on llm_oauth_pool_accounts.
	var rawAccess, rawRefresh, rawExtra string
	if err := pg.QueryRow(`SELECT access_token, refresh_token, extra_json FROM llm_oauth_pool_accounts WHERE id=$1`, id1).
		Scan(&rawAccess, &rawRefresh, &rawExtra); err != nil {
		t.Fatal(err)
	}
	for label, raw := range map[string]string{"access": rawAccess, "refresh": rawRefresh, "extra": rawExtra} {
		if !strings.HasPrefix(raw, secretPrefix) {
			t.Fatalf("raw pool %s column is not encrypted: %q", label, raw)
		}
		if strings.Contains(raw, "pool-access") || strings.Contains(raw, "pool-refresh") || strings.Contains(raw, "max") {
			t.Fatalf("plaintext leaked in raw pool %s column", label)
		}
	}

	// List returns both in creation order with decrypted secrets.
	list, err := pg.ListLLMOAuthPoolAccounts(ctx, profID)
	if err != nil || len(list) != 2 {
		t.Fatalf("ListLLMOAuthPoolAccounts len=%d err=%v", len(list), err)
	}
	if list[0].AccessToken != "pool-access-1" || list[1].AccessToken != "pool-access-2" {
		t.Fatalf("unexpected decrypted pool list: %+v", list)
	}

	// Update rotates tokens and persists cooldown metadata.
	if err := pg.UpdateLLMOAuthPoolAccount(ctx, LLMOAuthPoolAccount{
		ID:           id1,
		ProfileID:    profID,
		ProviderID:   "anthropic",
		AuthMode:     "oauth_pkce",
		AccessToken:  "pool-access-1-rotated",
		RefreshToken: "pool-refresh-1-rotated",
		AccountID:    "acct-pool-1",
		Email:        "p1@example.com",
	}); err != nil {
		t.Fatal(err)
	}
	cd := time.Now().UTC().Add(2 * time.Minute).Truncate(time.Second)
	if err := pg.SetLLMOAuthPoolCooldown(ctx, profID, id1, &cd, "HTTP 429"); err != nil {
		t.Fatal(err)
	}
	got, err := pg.GetLLMOAuthPoolAccount(ctx, profID, id1)
	if err != nil || got == nil {
		t.Fatalf("GetLLMOAuthPoolAccount got=%+v err=%v", got, err)
	}
	if got.AccessToken != "pool-access-1-rotated" || got.CooldownUntil == nil || got.LastError != "HTTP 429" {
		t.Fatalf("unexpected updated pool account: %+v", got)
	}

	// Delete removes only the targeted secondary row.
	deleted, err := pg.DeleteLLMOAuthPoolAccount(ctx, profID, id1)
	if err != nil || !deleted {
		t.Fatalf("DeleteLLMOAuthPoolAccount deleted=%v err=%v", deleted, err)
	}
	after, err := pg.ListLLMOAuthPoolAccounts(ctx, profID)
	if err != nil || len(after) != 1 || after[0].ID != id2 {
		t.Fatalf("expected only id2 remaining, got %+v err=%v", after, err)
	}

	// Disconnecting the profile atomically removes both primary and remaining secondary pool accounts.
	if err := pg.UpsertLLMOAuthAccount(ctx, LLMOAuthAccount{
		ProfileID:    profID,
		ProviderID:   "anthropic",
		AuthMode:     "oauth_pkce",
		AccessToken:  "primary-access-before-disconnect",
		RefreshToken: "primary-refresh-before-disconnect",
	}); err != nil {
		t.Fatal(err)
	}
	if err := pg.DeleteLLMOAuthAccount(ctx, profID); err != nil {
		t.Fatalf("DeleteLLMOAuthAccount: %v", err)
	}
	primaryAfter, err := pg.GetLLMOAuthAccount(ctx, profID)
	if err != nil || primaryAfter != nil {
		t.Fatalf("expected primary deleted, got %+v err=%v", primaryAfter, err)
	}
	poolAfter, err := pg.ListLLMOAuthPoolAccounts(ctx, profID)
	if err != nil || len(poolAfter) != 0 {
		t.Fatalf("expected all secondary pool accounts deleted atomically, got %+v err=%v", poolAfter, err)
	}
}
