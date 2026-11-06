// SPDX-License-Identifier: AGPL-3.0-or-later
// Operator accounts and API tokens: schema, bootstrap from the legacy single
// admin row, and the lookups the auth gate needs.

package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	// RoleAdmin may change settings, LLM/MCP/notify configuration, agents and
	// operator accounts. RoleOperator may run tasks and read findings, assets
	// and traffic.
	RoleAdmin    = "admin"
	RoleOperator = "operator"

	// LegacyOperatorUsername owns the historical auth.password_hash setting.
	LegacyOperatorUsername = "KUDETA"

	// APITokenPrefix marks a bearer value as an API token instead of a JWT.
	APITokenPrefix = "ftx_"
	// APITokenSecretLen is the random character count behind the prefix.
	APITokenSecretLen = 40
	// apiTokenTouchWindow throttles last_used writes to one per token per window.
	apiTokenTouchWindow = time.Minute
)

var (
	ErrOperatorNotFound      = errors.New("operator not found")
	ErrOperatorUsernameTaken = errors.New("operator username already exists")
	ErrAPITokenNotFound      = errors.New("api token not found")
)

// Operator is one login-capable account.
type Operator struct {
	ID           int64     `json:"id"`
	Username     string    `json:"username"`
	PasswordHash string    `json:"-"`
	Role         string    `json:"role"`
	TOTPSecret   string    `json:"-"`
	TOTPRecovery string    `json:"-"`
	Disabled     bool      `json:"disabled"`
	CreatedAt    time.Time `json:"created_at"`
}

// APIToken is one hashed bearer credential. The raw value is only returned at
// creation; store and compare the SHA-256 hex digest.
type APIToken struct {
	ID           int64      `json:"id"`
	OperatorID   int64      `json:"operator_id"`
	OperatorName string     `json:"operator,omitempty"`
	Name         string     `json:"name"`
	Role         string     `json:"role"`
	LastUsed     *time.Time `json:"last_used,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
}

// HashAPIToken returns the stored digest of a raw token value.
func HashAPIToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// ensureOperatorSchema creates the RBAC tables and attributes task creation. It
// is idempotent so it can run on every startup, and it copies an existing
// auth.password_hash into the KUDETA admin row exactly once.
func ensureOperatorSchema(ctx context.Context, execer schemaExecer) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS operators (
    id            BIGSERIAL PRIMARY KEY,
    username      TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL DEFAULT '',
    role          TEXT NOT NULL DEFAULT 'operator' CHECK (role IN ('admin','operator')),
    totp_secret   TEXT NOT NULL DEFAULT '',
    totp_recovery TEXT NOT NULL DEFAULT '',
    disabled      BOOLEAN NOT NULL DEFAULT false,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
)`,
		`ALTER TABLE operators ADD COLUMN IF NOT EXISTS totp_recovery TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE tasks ADD COLUMN IF NOT EXISTS created_by TEXT`,
		`CREATE TABLE IF NOT EXISTS api_tokens (
    id          BIGSERIAL PRIMARY KEY,
    operator_id BIGINT NOT NULL REFERENCES operators(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    hash        TEXT NOT NULL UNIQUE,
    role        TEXT NOT NULL DEFAULT 'operator' CHECK (role IN ('admin','operator')),
    last_used   TIMESTAMPTZ,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
)`,
		`CREATE INDEX IF NOT EXISTS idx_api_tokens_operator ON api_tokens(operator_id)`,
		`INSERT INTO operators(username, password_hash, role)
SELECT '` + LegacyOperatorUsername + `', value, 'admin' FROM settings
WHERE key = 'auth.password_hash' AND value <> ''
ON CONFLICT (username) DO NOTHING`,
	}
	for _, statement := range statements {
		if _, err := execer.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("operator schema: %w", err)
		}
	}
	return nil
}

// EnsureLegacyOperator makes the KUDETA admin row exist and keeps its hash in
// step with auth.password_hash. An operator who already set a new hash through
// /api/operators keeps it.
func (d *DB) EnsureLegacyOperator(passwordHash string) (*Operator, error) {
	return scanOperator(d.QueryRow(`
INSERT INTO operators(username, password_hash, role)
VALUES ($1, $2, 'admin')
ON CONFLICT (username) DO UPDATE SET password_hash = EXCLUDED.password_hash
WHERE operators.password_hash = '' OR EXCLUDED.password_hash <> ''
RETURNING `+operatorCols, LegacyOperatorUsername, passwordHash))
}

// SetLegacyOperatorPassword mirrors a password change into the KUDETA row.
func (d *DB) SetLegacyOperatorPassword(passwordHash string) error {
	_, err := d.Exec(`UPDATE operators SET password_hash=$2 WHERE username=$1`,
		LegacyOperatorUsername, passwordHash)
	return err
}

func scanOperator(row interface{ Scan(...any) error }) (*Operator, error) {
	var op Operator
	err := row.Scan(&op.ID, &op.Username, &op.PasswordHash, &op.Role, &op.TOTPSecret,
		&op.TOTPRecovery, &op.Disabled, &op.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrOperatorNotFound
	}
	return &op, err
}

const operatorCols = `id, username, password_hash, role, totp_secret, totp_recovery, disabled, created_at`

// GetOperatorByUsername resolves the login identity. A missing row is
// ErrOperatorNotFound.
func (d *DB) GetOperatorByUsername(username string) (*Operator, error) {
	return scanOperator(d.QueryRow(`SELECT `+operatorCols+` FROM operators WHERE username=$1`, username))
}

// GetOperator resolves an operator by id.
func (d *DB) GetOperator(id int64) (*Operator, error) {
	return scanOperator(d.QueryRow(`SELECT `+operatorCols+` FROM operators WHERE id=$1`, id))
}

// ListOperators returns every account, oldest first.
func (d *DB) ListOperators() ([]Operator, error) {
	rows, err := d.Query(`SELECT ` + operatorCols + ` FROM operators ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Operator{}
	for rows.Next() {
		var op Operator
		if err := rows.Scan(&op.ID, &op.Username, &op.PasswordHash, &op.Role, &op.TOTPSecret,
			&op.TOTPRecovery, &op.Disabled, &op.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, op)
	}
	return out, rows.Err()
}

// CreateOperator inserts an account and reports a duplicate username as
// ErrOperatorUsernameTaken.
func (d *DB) CreateOperator(username, passwordHash, role string) (*Operator, error) {
	op, err := scanOperator(d.QueryRow(`
INSERT INTO operators(username, password_hash, role) VALUES ($1,$2,$3)
RETURNING `+operatorCols, username, passwordHash, role))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return nil, ErrOperatorUsernameTaken
	}
	return op, err
}

// UpdateOperator rewrites the mutable flags. Nil fields are left alone.
func (d *DB) UpdateOperator(id int64, role *string, disabled *bool) (*Operator, error) {
	return scanOperator(d.QueryRow(`
UPDATE operators SET role=COALESCE($2, role), disabled=COALESCE($3, disabled)
WHERE id=$1 RETURNING `+operatorCols, id, role, disabled))
}

// SetOperatorPassword replaces the bcrypt hash.
func (d *DB) SetOperatorPassword(id int64, passwordHash string) error {
	res, err := d.Exec(`UPDATE operators SET password_hash=$2 WHERE id=$1`, id, passwordHash)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrOperatorNotFound
	}
	return nil
}

// SetOperatorTOTP stores or clears the second-factor seed and its recovery
// hashes.
func (d *DB) SetOperatorTOTP(id int64, secret, recovery string) error {
	res, err := d.Exec(`UPDATE operators SET totp_secret=$2, totp_recovery=$3 WHERE id=$1`, id, secret, recovery)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrOperatorNotFound
	}
	return nil
}

// DeleteOperator removes the account; its tokens cascade with it.
func (d *DB) DeleteOperator(id int64) error {
	res, err := d.Exec(`DELETE FROM operators WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrOperatorNotFound
	}
	return nil
}

// CountEnabledAdmins counts admins that can still log in, optionally excluding
// one id (the caller itself or the row about to change).
func (d *DB) CountEnabledAdmins(excludeID int64) (int, error) {
	var n int
	err := d.QueryRow(`SELECT count(*) FROM operators
WHERE role='admin' AND NOT disabled AND id <> $1`, excludeID).Scan(&n)
	return n, err
}

// CreateAPIToken stores a token digest. The caller generates and returns the
// raw value.
func (d *DB) CreateAPIToken(operatorID int64, name, role, hash string) (*APIToken, error) {
	var t APIToken
	err := d.QueryRow(`
INSERT INTO api_tokens(operator_id, name, role, hash) VALUES ($1,$2,$3,$4)
RETURNING id, operator_id, name, role, last_used, created_at`,
		operatorID, name, role, hash).
		Scan(&t.ID, &t.OperatorID, &t.Name, &t.Role, &t.LastUsed, &t.CreatedAt)
	return &t, err
}

// ListAPITokens lists tokens; a nil operatorID lists every operator's tokens
// for an admin view.
func (d *DB) ListAPITokens(operatorID *int64) ([]APIToken, error) {
	query := `SELECT t.id, t.operator_id, o.username, t.name, t.role, t.last_used, t.created_at
FROM api_tokens t JOIN operators o ON o.id = t.operator_id`
	args := []any{}
	if operatorID != nil {
		query += ` WHERE t.operator_id = $1`
		args = append(args, *operatorID)
	}
	query += ` ORDER BY t.id DESC`
	rows, err := d.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []APIToken{}
	for rows.Next() {
		var t APIToken
		if err := rows.Scan(&t.ID, &t.OperatorID, &t.OperatorName, &t.Name, &t.Role,
			&t.LastUsed, &t.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// GetAPITokenByHash resolves a presented raw token, returning the token and its
// operator in one query.
func (d *DB) GetAPITokenByHash(hash string) (*APIToken, *Operator, error) {
	var t APIToken
	var op Operator
	err := d.QueryRow(`
SELECT t.id, t.operator_id, t.name, t.role, t.last_used, t.created_at,
       o.id, o.username, o.password_hash, o.role, o.totp_secret, o.totp_recovery, o.disabled, o.created_at
FROM api_tokens t JOIN operators o ON o.id = t.operator_id
WHERE t.hash = $1`, hash).
		Scan(&t.ID, &t.OperatorID, &t.Name, &t.Role, &t.LastUsed, &t.CreatedAt,
			&op.ID, &op.Username, &op.PasswordHash, &op.Role, &op.TOTPSecret, &op.TOTPRecovery,
			&op.Disabled, &op.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, ErrAPITokenNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	return &t, &op, nil
}

// RevokeAPIToken deletes one token.
func (d *DB) RevokeAPIToken(id int64) error {
	res, err := d.Exec(`DELETE FROM api_tokens WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrAPITokenNotFound
	}
	return nil
}

// TouchAPIToken stamps last_used, at most once per window and without holding
// up the request.
func (d *DB) TouchAPIToken(id int64) {
	go func() {
		_, _ = d.Exec(`UPDATE api_tokens SET last_used=now()
WHERE id=$1 AND (last_used IS NULL OR last_used < now() - $2::interval)`,
			id, apiTokenTouchWindow.String())
	}()
}

// GenerateAPIToken returns a cryptographically random raw token.
func GenerateAPIToken(randomChars func(int) (string, error)) (string, error) {
	body, err := randomChars(APITokenSecretLen)
	if err != nil {
		return "", err
	}
	return APITokenPrefix + body, nil
}

// ValidRole reports whether role is a known account role.
func ValidRole(role string) bool {
	return role == RoleAdmin || role == RoleOperator
}

// NormalizeRole lower-cases and trims a role, defaulting an empty value to
// operator.
func NormalizeRole(role string) string {
	role = strings.ToLower(strings.TrimSpace(role))
	if role == "" {
		return RoleOperator
	}
	return role
}
