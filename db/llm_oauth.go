// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// LLMOAuthAccount stores an encrypted OAuth/device-code credential set linked
// to one llm_profiles row. Secret token fields never serialize to JSON.
type LLMOAuthAccount struct {
	ID            int64      `json:"id"`
	ProfileID     int64      `json:"profile_id"`
	ProviderID    string     `json:"provider_id"`
	AuthMode      string     `json:"auth_mode"`
	AccessToken   string     `json:"-"`
	RefreshToken  string     `json:"-"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	AccountID     string     `json:"account_id,omitempty"`
	Email         string     `json:"email,omitempty"`
	EnterpriseURL string     `json:"enterprise_url,omitempty"`
	APIEndpoint   string     `json:"api_endpoint,omitempty"`
	ExtraJSON     string     `json:"-"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// UpsertLLMOAuthAccount encrypts token material with AES-256-GCM and upserts
// the OAuth account row bound to acc.ProfileID.
func (d *DB) UpsertLLMOAuthAccount(ctx context.Context, acc LLMOAuthAccount) error {
	if acc.ProfileID <= 0 {
		return errors.New("profile_id is required")
	}
	if strings.TrimSpace(acc.ProviderID) == "" {
		return errors.New("provider_id is required")
	}
	encAccess, err := encryptSecret(strings.TrimSpace(acc.AccessToken))
	if err != nil {
		return fmt.Errorf("encrypt oauth access token: %w", err)
	}
	encRefresh, err := encryptSecret(strings.TrimSpace(acc.RefreshToken))
	if err != nil {
		return fmt.Errorf("encrypt oauth refresh token: %w", err)
	}
	encExtra, err := encryptSecret(strings.TrimSpace(acc.ExtraJSON))
	if err != nil {
		return fmt.Errorf("encrypt oauth extra metadata: %w", err)
	}
	var exp sql.NullTime
	if acc.ExpiresAt != nil && !acc.ExpiresAt.IsZero() {
		exp = sql.NullTime{Time: acc.ExpiresAt.UTC(), Valid: true}
	}
	_, err = d.ExecContext(ctx, `
INSERT INTO llm_oauth_accounts(
  profile_id, provider_id, auth_mode, access_token, refresh_token, expires_at,
  account_id, email, enterprise_url, api_endpoint, extra_json, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,now())
ON CONFLICT (profile_id) DO UPDATE SET
  provider_id    = EXCLUDED.provider_id,
  auth_mode      = EXCLUDED.auth_mode,
  access_token   = EXCLUDED.access_token,
  refresh_token  = EXCLUDED.refresh_token,
  expires_at     = EXCLUDED.expires_at,
  account_id     = EXCLUDED.account_id,
  email          = EXCLUDED.email,
  enterprise_url = EXCLUDED.enterprise_url,
  api_endpoint   = EXCLUDED.api_endpoint,
  extra_json     = EXCLUDED.extra_json,
  updated_at     = now()`,
		acc.ProfileID, strings.TrimSpace(acc.ProviderID), strings.TrimSpace(acc.AuthMode),
		encAccess, encRefresh, exp,
		strings.TrimSpace(acc.AccountID), strings.TrimSpace(acc.Email),
		strings.TrimSpace(acc.EnterpriseURL), strings.TrimSpace(acc.APIEndpoint), encExtra)
	return err
}

// GetLLMOAuthAccount loads and decrypts the OAuth credential bound to profileID.
// Returns nil, nil when the profile has no OAuth link.
func (d *DB) GetLLMOAuthAccount(ctx context.Context, profileID int64) (*LLMOAuthAccount, error) {
	if profileID <= 0 {
		return nil, nil
	}
	var acc LLMOAuthAccount
	var encAccess, encRefresh, encExtra string
	var exp sql.NullTime
	err := d.QueryRowContext(ctx, `
SELECT id, profile_id, provider_id, auth_mode, access_token, refresh_token, expires_at,
       account_id, email, enterprise_url, api_endpoint, extra_json, created_at, updated_at
FROM llm_oauth_accounts
WHERE profile_id=$1`, profileID).Scan(
		&acc.ID, &acc.ProfileID, &acc.ProviderID, &acc.AuthMode,
		&encAccess, &encRefresh, &exp,
		&acc.AccountID, &acc.Email, &acc.EnterpriseURL, &acc.APIEndpoint,
		&encExtra, &acc.CreatedAt, &acc.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if exp.Valid {
		t := exp.Time.UTC()
		acc.ExpiresAt = &t
	}
	if acc.AccessToken, err = decryptSecret(encAccess); err != nil {
		return nil, fmt.Errorf("profile %d oauth access token: %w", profileID, err)
	}
	if acc.RefreshToken, err = decryptSecret(encRefresh); err != nil {
		return nil, fmt.Errorf("profile %d oauth refresh token: %w", profileID, err)
	}
	if acc.ExtraJSON, err = decryptSecret(encExtra); err != nil {
		return nil, fmt.Errorf("profile %d oauth extra metadata: %w", profileID, err)
	}
	return &acc, nil
}

// DeleteLLMOAuthAccount removes the OAuth link for profileID.
func (d *DB) DeleteLLMOAuthAccount(ctx context.Context, profileID int64) error {
	_, err := d.ExecContext(ctx, `DELETE FROM llm_oauth_accounts WHERE profile_id=$1`, profileID)
	return err
}
