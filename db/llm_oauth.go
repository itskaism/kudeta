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

func llmOAuthAAD(table, col string, profileID int64) string {
	return fmt.Sprintf("%s:%s:%d", table, col, profileID)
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
	encAccess, err := encryptSecretAAD(strings.TrimSpace(acc.AccessToken), llmOAuthAAD("llm_oauth_accounts", "access_token", acc.ProfileID))
	if err != nil {
		return fmt.Errorf("encrypt oauth access token: %w", err)
	}
	encRefresh, err := encryptSecretAAD(strings.TrimSpace(acc.RefreshToken), llmOAuthAAD("llm_oauth_accounts", "refresh_token", acc.ProfileID))
	if err != nil {
		return fmt.Errorf("encrypt oauth refresh token: %w", err)
	}
	encExtra, err := encryptSecretAAD(strings.TrimSpace(acc.ExtraJSON), llmOAuthAAD("llm_oauth_accounts", "extra_json", acc.ProfileID))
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
	if acc.AccessToken, err = decryptSecretAAD(encAccess, llmOAuthAAD("llm_oauth_accounts", "access_token", profileID)); err != nil {
		return nil, fmt.Errorf("profile %d oauth access token: %w", profileID, err)
	}
	if acc.RefreshToken, err = decryptSecretAAD(encRefresh, llmOAuthAAD("llm_oauth_accounts", "refresh_token", profileID)); err != nil {
		return nil, fmt.Errorf("profile %d oauth refresh token: %w", profileID, err)
	}
	if acc.ExtraJSON, err = decryptSecretAAD(encExtra, llmOAuthAAD("llm_oauth_accounts", "extra_json", profileID)); err != nil {
		return nil, fmt.Errorf("profile %d oauth extra metadata: %w", profileID, err)
	}
	return &acc, nil
}

// DeleteLLMOAuthAccount atomically removes the primary OAuth link and all
// secondary pool accounts belonging to profileID.
func (d *DB) DeleteLLMOAuthAccount(ctx context.Context, profileID int64) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM llm_oauth_pool_accounts WHERE profile_id=$1`, profileID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM llm_oauth_accounts WHERE profile_id=$1`, profileID); err != nil {
		return err
	}
	return tx.Commit()
}

// LLMOAuthPoolAccount stores one secondary encrypted OAuth credential belonging
// to an llm_profiles row's failover pool. Secret fields never serialize to JSON.
type LLMOAuthPoolAccount struct {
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
	CooldownUntil *time.Time `json:"cooldown_until,omitempty"`
	LastError     string     `json:"last_error,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// AddLLMOAuthPoolAccount encrypts token material with AES-256-GCM and appends a
// secondary OAuth account to acc.ProfileID's credential pool.
func (d *DB) AddLLMOAuthPoolAccount(ctx context.Context, acc LLMOAuthPoolAccount) (int64, error) {
	if acc.ProfileID <= 0 {
		return 0, errors.New("profile_id is required")
	}
	if strings.TrimSpace(acc.ProviderID) == "" {
		return 0, errors.New("provider_id is required")
	}
	encAccess, err := encryptSecretAAD(strings.TrimSpace(acc.AccessToken), llmOAuthAAD("llm_oauth_pool_accounts", "access_token", acc.ProfileID))
	if err != nil {
		return 0, fmt.Errorf("encrypt oauth pool access token: %w", err)
	}
	encRefresh, err := encryptSecretAAD(strings.TrimSpace(acc.RefreshToken), llmOAuthAAD("llm_oauth_pool_accounts", "refresh_token", acc.ProfileID))
	if err != nil {
		return 0, fmt.Errorf("encrypt oauth pool refresh token: %w", err)
	}
	encExtra, err := encryptSecretAAD(strings.TrimSpace(acc.ExtraJSON), llmOAuthAAD("llm_oauth_pool_accounts", "extra_json", acc.ProfileID))
	if err != nil {
		return 0, fmt.Errorf("encrypt oauth pool extra metadata: %w", err)
	}
	var exp, cd sql.NullTime
	if acc.ExpiresAt != nil && !acc.ExpiresAt.IsZero() {
		exp = sql.NullTime{Time: acc.ExpiresAt.UTC(), Valid: true}
	}
	if acc.CooldownUntil != nil && !acc.CooldownUntil.IsZero() {
		cd = sql.NullTime{Time: acc.CooldownUntil.UTC(), Valid: true}
	}
	var id int64
	err = d.QueryRowContext(ctx, `
INSERT INTO llm_oauth_pool_accounts(
  profile_id, provider_id, auth_mode, access_token, refresh_token, expires_at,
  account_id, email, enterprise_url, api_endpoint, extra_json, cooldown_until, last_error, updated_at
) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,now())
RETURNING id`,
		acc.ProfileID, strings.TrimSpace(acc.ProviderID), strings.TrimSpace(acc.AuthMode),
		encAccess, encRefresh, exp,
		strings.TrimSpace(acc.AccountID), strings.TrimSpace(acc.Email),
		strings.TrimSpace(acc.EnterpriseURL), strings.TrimSpace(acc.APIEndpoint),
		encExtra, cd, strings.TrimSpace(acc.LastError),
	).Scan(&id)
	return id, err
}

// UpdateLLMOAuthPoolAccount encrypts and updates refreshed token material for
// an existing secondary pool account.
func (d *DB) UpdateLLMOAuthPoolAccount(ctx context.Context, acc LLMOAuthPoolAccount) error {
	if acc.ID <= 0 || acc.ProfileID <= 0 {
		return errors.New("pool account id and profile_id are required")
	}
	encAccess, err := encryptSecretAAD(strings.TrimSpace(acc.AccessToken), llmOAuthAAD("llm_oauth_pool_accounts", "access_token", acc.ProfileID))
	if err != nil {
		return fmt.Errorf("encrypt oauth pool access token: %w", err)
	}
	encRefresh, err := encryptSecretAAD(strings.TrimSpace(acc.RefreshToken), llmOAuthAAD("llm_oauth_pool_accounts", "refresh_token", acc.ProfileID))
	if err != nil {
		return fmt.Errorf("encrypt oauth pool refresh token: %w", err)
	}
	encExtra, err := encryptSecretAAD(strings.TrimSpace(acc.ExtraJSON), llmOAuthAAD("llm_oauth_pool_accounts", "extra_json", acc.ProfileID))
	if err != nil {
		return fmt.Errorf("encrypt oauth pool extra metadata: %w", err)
	}
	var exp sql.NullTime
	if acc.ExpiresAt != nil && !acc.ExpiresAt.IsZero() {
		exp = sql.NullTime{Time: acc.ExpiresAt.UTC(), Valid: true}
	}
	res, err := d.ExecContext(ctx, `
UPDATE llm_oauth_pool_accounts SET
  provider_id    = $3,
  auth_mode      = $4,
  access_token   = $5,
  refresh_token  = $6,
  expires_at     = $7,
  account_id     = $8,
  email          = $9,
  enterprise_url = $10,
  api_endpoint   = $11,
  extra_json     = $12,
  updated_at     = now()
WHERE id = $1 AND profile_id = $2`,
		acc.ID, acc.ProfileID,
		strings.TrimSpace(acc.ProviderID), strings.TrimSpace(acc.AuthMode),
		encAccess, encRefresh, exp,
		strings.TrimSpace(acc.AccountID), strings.TrimSpace(acc.Email),
		strings.TrimSpace(acc.EnterpriseURL), strings.TrimSpace(acc.APIEndpoint), encExtra,
	)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// ListLLMOAuthPoolAccounts loads and decrypts all secondary pool accounts bound
// to profileID in deterministic creation order.
func (d *DB) ListLLMOAuthPoolAccounts(ctx context.Context, profileID int64) ([]LLMOAuthPoolAccount, error) {
	if profileID <= 0 {
		return nil, nil
	}
	rows, err := d.QueryContext(ctx, `
SELECT id, profile_id, provider_id, auth_mode, access_token, refresh_token, expires_at,
       account_id, email, enterprise_url, api_endpoint, extra_json,
       cooldown_until, last_error, created_at, updated_at
FROM llm_oauth_pool_accounts
WHERE profile_id=$1
ORDER BY id ASC`, profileID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []LLMOAuthPoolAccount
	for rows.Next() {
		acc, err := scanLLMOAuthPoolAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, acc)
	}
	return out, rows.Err()
}

// GetLLMOAuthPoolAccount loads and decrypts one secondary pool account.
func (d *DB) GetLLMOAuthPoolAccount(ctx context.Context, profileID, poolID int64) (*LLMOAuthPoolAccount, error) {
	if profileID <= 0 || poolID <= 0 {
		return nil, nil
	}
	row := d.QueryRowContext(ctx, `
SELECT id, profile_id, provider_id, auth_mode, access_token, refresh_token, expires_at,
       account_id, email, enterprise_url, api_endpoint, extra_json,
       cooldown_until, last_error, created_at, updated_at
FROM llm_oauth_pool_accounts
WHERE id=$1 AND profile_id=$2`, poolID, profileID)
	acc, err := scanLLMOAuthPoolAccount(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &acc, nil
}

func scanLLMOAuthPoolAccount(sc interface{ Scan(...any) error }) (LLMOAuthPoolAccount, error) {
	var acc LLMOAuthPoolAccount
	var encAccess, encRefresh, encExtra string
	var exp, cd sql.NullTime
	err := sc.Scan(
		&acc.ID, &acc.ProfileID, &acc.ProviderID, &acc.AuthMode,
		&encAccess, &encRefresh, &exp,
		&acc.AccountID, &acc.Email, &acc.EnterpriseURL, &acc.APIEndpoint,
		&encExtra, &cd, &acc.LastError, &acc.CreatedAt, &acc.UpdatedAt,
	)
	if err != nil {
		return LLMOAuthPoolAccount{}, err
	}
	if exp.Valid {
		t := exp.Time.UTC()
		acc.ExpiresAt = &t
	}
	if cd.Valid {
		t := cd.Time.UTC()
		acc.CooldownUntil = &t
	}
	if acc.AccessToken, err = decryptSecretAAD(encAccess, llmOAuthAAD("llm_oauth_pool_accounts", "access_token", acc.ProfileID)); err != nil {
		return LLMOAuthPoolAccount{}, fmt.Errorf("pool account %d oauth access token: %w", acc.ID, err)
	}
	if acc.RefreshToken, err = decryptSecretAAD(encRefresh, llmOAuthAAD("llm_oauth_pool_accounts", "refresh_token", acc.ProfileID)); err != nil {
		return LLMOAuthPoolAccount{}, fmt.Errorf("pool account %d oauth refresh token: %w", acc.ID, err)
	}
	if acc.ExtraJSON, err = decryptSecretAAD(encExtra, llmOAuthAAD("llm_oauth_pool_accounts", "extra_json", acc.ProfileID)); err != nil {
		return LLMOAuthPoolAccount{}, fmt.Errorf("pool account %d oauth extra metadata: %w", acc.ID, err)
	}
	return acc, nil
}

// DeleteLLMOAuthPoolAccount removes a secondary pool account for profileID and
// reports whether a row was deleted.
func (d *DB) DeleteLLMOAuthPoolAccount(ctx context.Context, profileID, poolID int64) (bool, error) {
	res, err := d.ExecContext(ctx, `DELETE FROM llm_oauth_pool_accounts WHERE id=$1 AND profile_id=$2`, poolID, profileID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// SetLLMOAuthPoolCooldown records or clears cooldown metadata for one secondary
// pool account.
func (d *DB) SetLLMOAuthPoolCooldown(ctx context.Context, profileID, poolID int64, until *time.Time, lastErr string) error {
	var cd sql.NullTime
	if until != nil && !until.IsZero() {
		cd = sql.NullTime{Time: until.UTC(), Valid: true}
	}
	_, err := d.ExecContext(ctx, `
UPDATE llm_oauth_pool_accounts
SET cooldown_until = $3, last_error = $4, updated_at = now()
WHERE id = $1 AND profile_id = $2`, poolID, profileID, cd, strings.TrimSpace(lastErr))
	return err
}
