// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/itskaism/kudeta/config"
)

// Stored secrets use AES-256-GCM with a key that never enters the database.
// The prefix keeps legacy plaintext rows readable: anything without it is
// passed through untouched, while a damaged prefixed value fails the read
// instead of handing ciphertext to an API client.
const (
	secretEnvVar     = "KUDETA_SECRET_KEY"
	secretPrefix     = "enc:v1:"
	secretPrefixV2   = "enc:v2:"
	secretKeySize    = 32
	secretNonceSize  = 12
	secretKeyMode    = 0o600
	secretDirMode     = 0o700
	secretBackfillID  = "secrets_backfill_v1"
	secretUpgradeV2ID = "secrets_aad_upgrade_v2"
)

var (
	secretKeyMu     sync.Mutex
	secretKeyPath   string
	secretKey       []byte
	secretKeyLoaded bool
	secretKeyErr    error

	errSecretKeyEmpty = errors.New("secret key file is empty")
	secretConfigKey   = regexp.MustCompile(`(?i)token|secret|password|webhook|url|key|header`)
)

// SetSecretKeyPath selects the key file used when KUDETA_SECRET_KEY is unset.
// It must run before Open; the key itself is read once on first use.
func SetSecretKeyPath(path string) {
	secretKeyMu.Lock()
	defer secretKeyMu.Unlock()
	secretKeyPath = path
}

// secretKeyDefaultPath is the data-volume location used by callers that did not
// install an explicit path (tests and small embedders).
func secretKeyDefaultPath() string {
	return filepath.Join(config.BaseDir(), "data", "secret.key")
}

// loadSecretKey resolves the encryption key once. KUDETA_SECRET_KEY wins so
// containers can inject it; otherwise the 0600 file on the data volume is
// reused, or created with a fresh random key.
func loadSecretKey() ([]byte, error) {
	secretKeyMu.Lock()
	defer secretKeyMu.Unlock()
	if secretKeyLoaded {
		return secretKey, secretKeyErr
	}
	secretKeyLoaded = true
	secretKey, secretKeyErr = resolveSecretKey()
	return secretKey, secretKeyErr
}

func resolveSecretKey() ([]byte, error) {
	if raw := strings.TrimSpace(os.Getenv(secretEnvVar)); raw != "" {
		key, err := decodeSecretKey([]byte(raw))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", secretEnvVar, err)
		}
		return key, nil
	}
	path := secretKeyPath
	if path == "" {
		path = secretKeyDefaultPath()
	}
	if err := os.MkdirAll(filepath.Dir(path), secretDirMode); err != nil {
		return nil, fmt.Errorf("secret key directory: %w", err)
	}
	fileKey, err := readSecretKeyFile(path)
	empty := errors.Is(err, errSecretKeyEmpty)
	if err == nil {
		return decodeSecretKey(fileKey)
	}
	if !errors.Is(err, os.ErrNotExist) && !empty {
		return nil, fmt.Errorf("read secret key %s: %w", path, err)
	}
	key := make([]byte, secretKeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate secret key: %w", err)
	}
	encoded := base64.StdEncoding.EncodeToString(key) + "\n"
	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if empty {
		// A creator died between create and write; replace the empty husk.
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	f, err := os.OpenFile(path, flags, secretKeyMode)
	if empty && err == nil {
		return key, writeSecretKey(f, path, encoded)
	}
	if errors.Is(err, os.ErrExist) {
		// Another instance won the creation race; its key is authoritative.
		fileKey, err = readSecretKeyFile(path)
		if err != nil {
			return nil, fmt.Errorf("read secret key %s: %w", path, err)
		}
		return decodeSecretKey(fileKey)
	}
	if err != nil {
		return nil, fmt.Errorf("create secret key %s: %w", path, err)
	}
	return key, writeSecretKey(f, path, encoded)
}

func writeSecretKey(f *os.File, path, encoded string) error {
	if _, err := f.WriteString(encoded); err != nil {
		f.Close()
		return fmt.Errorf("write secret key %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("write secret key %s: %w", path, err)
	}
	return nil
}

// readSecretKeyFile tolerates a creator that has not finished its write yet:
// the file appears before its contents.
func readSecretKeyFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	for attempt := 0; len(bytes.TrimSpace(raw)) == 0 && attempt < 20; attempt++ {
		time.Sleep(5 * time.Millisecond)
		raw, err = os.ReadFile(path)
		if err != nil {
			return nil, err
		}
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errSecretKeyEmpty
	}
	return raw, nil
}

// decodeSecretKey accepts the canonical base64 file/env form and, for
// hand-provisioned volumes, a raw 32-byte key.
func decodeSecretKey(encoded []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(encoded)
	if len(trimmed) == secretKeySize {
		return bytes.Clone(trimmed), nil
	}
	key, err := base64.StdEncoding.DecodeString(string(trimmed))
	if err != nil {
		return nil, errors.New("key is not valid base64")
	}
	if len(key) != secretKeySize {
		return nil, fmt.Errorf("key must decode to %d bytes, got %d", secretKeySize, len(key))
	}
	return key, nil
}

func secretAEAD() (cipher.AEAD, error) {
	key, err := loadSecretKey()
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// isEncryptedSecret reports whether stored carries a sealed secret prefix.
func isEncryptedSecret(stored string) bool {
	return strings.HasPrefix(stored, secretPrefix) || strings.HasPrefix(stored, secretPrefixV2)
}

// encryptSecret seals plaintext as enc:v1:<base64(nonce|ciphertext)>. Empty
// and already-prefixed values pass through, which makes every write path and
// the backfill naturally idempotent.
func encryptSecret(plain string) (string, error) {
	if plain == "" || isEncryptedSecret(plain) {
		return plain, nil
	}
	aead, err := secretAEAD()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, secretNonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("secret nonce: %w", err)
	}
	sealed := aead.Seal(nonce, nonce, []byte(plain), nil)
	return secretPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

// encryptSecretAAD seals plaintext as enc:v2:<base64(nonce|ciphertext)> bound
// to additional authenticated data (table/column/row identity) so ciphertext
// cannot be transplanted across rows or tables. Empty or already-v2 values pass
// through; v1 inputs are decrypted and re-sealed under the requested AAD.
func encryptSecretAAD(plain, aad string) (string, error) {
	if plain == "" || strings.HasPrefix(plain, secretPrefixV2) {
		return plain, nil
	}
	if strings.HasPrefix(plain, secretPrefix) {
		dec, err := decryptSecret(plain)
		if err != nil {
			return "", err
		}
		plain = dec
	}
	aead, err := secretAEAD()
	if err != nil {
		return "", err
	}
	nonce := make([]byte, secretNonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("secret nonce: %w", err)
	}
	var aadBytes []byte
	if aad != "" {
		aadBytes = []byte(aad)
	}
	sealed := aead.Seal(nonce, nonce, []byte(plain), aadBytes)
	return secretPrefixV2 + base64.StdEncoding.EncodeToString(sealed), nil
}

// decryptSecret opens a stored v1 value. A missing prefix is legacy plaintext
// and passes through; damaged ciphertext is an error.
func decryptSecret(stored string) (string, error) {
	return decryptSecretAAD(stored, "")
}

// decryptSecretAAD opens an enc:v2: value using aad, or falls back to legacy
// enc:v1: (nil AAD) and legacy plaintext for backward compatibility.
func decryptSecretAAD(stored, aad string) (string, error) {
	var encoded string
	var aadBytes []byte
	switch {
	case strings.HasPrefix(stored, secretPrefixV2):
		encoded = strings.TrimPrefix(stored, secretPrefixV2)
		if aad != "" {
			aadBytes = []byte(aad)
		}
	case strings.HasPrefix(stored, secretPrefix):
		encoded = strings.TrimPrefix(stored, secretPrefix)
	default:
		return stored, nil
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", errors.New("secret payload is not valid base64")
	}
	if len(raw) <= secretNonceSize {
		return "", errors.New("secret payload is truncated")
	}
	aead, err := secretAEAD()
	if err != nil {
		return "", err
	}
	plain, err := aead.Open(nil, raw[:secretNonceSize], raw[secretNonceSize:], aadBytes)
	if err != nil {
		return "", errors.New("secret decrypt failed")
	}
	return string(plain), nil
}

// notificationConfigSecrets applies fn to every string value under a
// secret-looking key, recursing through objects and arrays. Non-secret values,
// including numbers and booleans, stay verbatim.
func notificationConfigSecrets(raw json.RawMessage, fn func(string) (string, error)) (json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return raw, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, fmt.Errorf("notification config: %w", err)
	}
	changed, err := walkNotificationConfig(value, false, fn)
	if err != nil {
		return nil, err
	}
	if !changed {
		return raw, nil
	}
	out, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("notification config: %w", err)
	}
	return out, nil
}

// secretContainer carries a matched ancestor key into nested objects (webhook
// header maps, credential blocks) so their leaf strings are encrypted too.
func walkNotificationConfig(value any, secretContainer bool, fn func(string) (string, error)) (bool, error) {
	changed := false
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			secret := secretContainer || secretConfigKey.MatchString(key)
			switch item := child.(type) {
			case string:
				if !secret {
					continue
				}
				next, err := fn(item)
				if err != nil {
					return false, fmt.Errorf("notification config key %q: %w", key, err)
				}
				if next != item {
					v[key] = next
					changed = true
				}
			case map[string]any, []any:
				sub, err := walkNotificationConfig(item, secret, fn)
				if err != nil {
					return false, err
				}
				changed = changed || sub
			}
		}
	case []any:
		for _, child := range v {
			switch item := child.(type) {
			case string:
				if !secretContainer {
					continue
				}
				next, err := fn(item)
				if err != nil {
					return false, fmt.Errorf("notification config: %w", err)
				}
				if next != item {
					changed = true
				}
			case map[string]any, []any:
				sub, err := walkNotificationConfig(item, secretContainer, fn)
				if err != nil {
					return false, err
				}
				changed = changed || sub
			}
		}
	}
	return changed, nil
}

func encryptNotificationConfig(raw json.RawMessage) (json.RawMessage, error) {
	return notificationConfigSecrets(raw, encryptSecret)
}

func decryptNotificationConfig(raw json.RawMessage) (json.RawMessage, error) {
	return notificationConfigSecrets(raw, decryptSecret)
}

type secretBackfillConn interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type secretRow struct {
	id    int64
	value string
}

func collectSecrets(ctx context.Context, conn secretBackfillConn, query string, args ...any) ([]secretRow, error) {
	rows, err := conn.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []secretRow
	for rows.Next() {
		var row secretRow
		if err := rows.Scan(&row.id, &row.value); err != nil {
			return nil, err
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// backfillSecrets encrypts legacy rows once. It runs under the startup
// migration lock; the flag avoids rescanning, and the prefix checks keep a
// concurrent or interrupted run harmless.
func (d *DB) backfillSecrets(ctx context.Context, conn secretBackfillConn) error {
	var flag string
	rows, err := conn.QueryContext(ctx, `SELECT value FROM settings WHERE key=$1`, secretBackfillID)
	if err != nil {
		return err
	}
	if rows.Next() {
		if err := rows.Scan(&flag); err != nil {
			rows.Close()
			return err
		}
	}
	rows.Close()
	if flag == "done" {
		return nil
	}

	profiles, err := collectSecrets(ctx, conn,
		`SELECT id, api_key FROM llm_profiles WHERE COALESCE(api_key,'') <> '' AND api_key NOT LIKE $1 AND api_key NOT LIKE $2`,
		secretPrefix+"%", secretPrefixV2+"%")
	if err != nil {
		return err
	}
	for _, row := range profiles {
		sealed, err := encryptSecretAAD(row.value, llmProfileAPIKeyAAD(row.id))
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `UPDATE llm_profiles SET api_key=$2 WHERE id=$1`, row.id, sealed); err != nil {
			return err
		}
	}

	credRows, err := conn.QueryContext(ctx,
		`SELECT id, task_id, domain, username, password FROM task_credentials WHERE COALESCE(password,'') <> '' AND password NOT LIKE $1 AND password NOT LIKE $2`,
		secretPrefix+"%", secretPrefixV2+"%")
	if err != nil {
		return err
	}
	type credSecretRow struct {
		id       int64
		taskID   int64
		domain   string
		username string
		value    string
	}
	var credentials []credSecretRow
	for credRows.Next() {
		var row credSecretRow
		if err := credRows.Scan(&row.id, &row.taskID, &row.domain, &row.username, &row.value); err != nil {
			credRows.Close()
			return err
		}
		credentials = append(credentials, row)
	}
	if err := credRows.Err(); err != nil {
		credRows.Close()
		return err
	}
	credRows.Close()
	for _, row := range credentials {
		sealed, err := encryptSecretAAD(row.value, taskCredentialAAD(row.taskID, row.domain, row.username))
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `UPDATE task_credentials SET password=$2 WHERE id=$1`, row.id, sealed); err != nil {
			return err
		}
	}

	channels, err := collectSecrets(ctx, conn,
		`SELECT id, config::text FROM notification_channels WHERE config IS NOT NULL`,
	)
	if err != nil {
		return err
	}
	for _, row := range channels {
		sealed, err := encryptNotificationConfig(json.RawMessage(row.value))
		if err != nil {
			return err
		}
		if bytes.Equal(sealed, []byte(row.value)) {
			continue
		}
		if _, err := conn.ExecContext(ctx, `UPDATE notification_channels SET config=$2 WHERE id=$1`, row.id, string(sealed)); err != nil {
			return err
		}
	}

	_, err = conn.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES($1,'done')
ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, secretBackfillID)
	return err
}

// upgradeSecretsToV2AAD upgrades legacy enc:v1: rows (unauthenticated AAD) to
// row-bound enc:v2: ciphertext once on startup so existing deployments receive
// ciphertext-transplant protection without requiring manual re-saves.
func (d *DB) upgradeSecretsToV2AAD(ctx context.Context, conn secretBackfillConn) error {
	var flag string
	rows, err := conn.QueryContext(ctx, `SELECT value FROM settings WHERE key=$1`, secretUpgradeV2ID)
	if err != nil {
		return err
	}
	if rows.Next() {
		if err := rows.Scan(&flag); err != nil {
			rows.Close()
			return err
		}
	}
	rows.Close()
	if flag == "done" {
		return nil
	}

	// 1. llm_profiles.api_key
	profiles, err := collectSecrets(ctx, conn,
		`SELECT id, api_key FROM llm_profiles WHERE api_key LIKE $1`, secretPrefix+"%")
	if err != nil {
		return err
	}
	for _, row := range profiles {
		plain, err := decryptSecret(row.value)
		if err != nil {
			return fmt.Errorf("upgrade llm_profiles %d: %w", row.id, err)
		}
		sealed, err := encryptSecretAAD(plain, llmProfileAPIKeyAAD(row.id))
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `UPDATE llm_profiles SET api_key=$2 WHERE id=$1`, row.id, sealed); err != nil {
			return err
		}
	}

	// 2. task_credentials.password
	credRows, err := conn.QueryContext(ctx,
		`SELECT id, task_id, domain, username, password FROM task_credentials WHERE password LIKE $1`, secretPrefix+"%")
	if err != nil {
		return err
	}
	type credUpgradeRow struct {
		id       int64
		taskID   int64
		domain   string
		username string
		value    string
	}
	var creds []credUpgradeRow
	for credRows.Next() {
		var r credUpgradeRow
		if err := credRows.Scan(&r.id, &r.taskID, &r.domain, &r.username, &r.value); err != nil {
			credRows.Close()
			return err
		}
		creds = append(creds, r)
	}
	if err := credRows.Err(); err != nil {
		credRows.Close()
		return err
	}
	credRows.Close()
	for _, r := range creds {
		plain, err := decryptSecret(r.value)
		if err != nil {
			return fmt.Errorf("upgrade task_credentials %d: %w", r.id, err)
		}
		sealed, err := encryptSecretAAD(plain, taskCredentialAAD(r.taskID, r.domain, r.username))
		if err != nil {
			return err
		}
		if _, err := conn.ExecContext(ctx, `UPDATE task_credentials SET password=$2 WHERE id=$1`, r.id, sealed); err != nil {
			return err
		}
	}

	// 3. llm_oauth_accounts and llm_oauth_pool_accounts token columns
	for _, table := range []string{"llm_oauth_accounts", "llm_oauth_pool_accounts"} {
		for _, col := range []string{"access_token", "refresh_token", "extra_json"} {
			q := fmt.Sprintf(`SELECT id, profile_id, %s FROM %s WHERE %s LIKE $1`, col, table, col)
			oauthRows, err := conn.QueryContext(ctx, q, secretPrefix+"%")
			if err != nil {
				return err
			}
			type oauthUpgradeRow struct {
				id        int64
				profileID int64
				value     string
			}
			var items []oauthUpgradeRow
			for oauthRows.Next() {
				var r oauthUpgradeRow
				if err := oauthRows.Scan(&r.id, &r.profileID, &r.value); err != nil {
					oauthRows.Close()
					return err
				}
				items = append(items, r)
			}
			if err := oauthRows.Err(); err != nil {
				oauthRows.Close()
				return err
			}
			oauthRows.Close()
			upd := fmt.Sprintf(`UPDATE %s SET %s=$2 WHERE id=$1`, table, col)
			for _, r := range items {
				plain, err := decryptSecret(r.value)
				if err != nil {
					return fmt.Errorf("upgrade %s.%s %d: %w", table, col, r.id, err)
				}
				sealed, err := encryptSecretAAD(plain, llmOAuthAAD(table, col, r.profileID))
				if err != nil {
					return err
				}
				if _, err := conn.ExecContext(ctx, upd, r.id, sealed); err != nil {
					return err
				}
			}
		}
	}

	_, err = conn.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES($1,'done')
ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, secretUpgradeV2ID)
	return err
}
