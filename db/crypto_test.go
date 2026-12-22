// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func resetSecretKey() {
	secretKeyMu.Lock()
	secretKeyLoaded = false
	secretKey = nil
	secretKeyErr = nil
	secretKeyPath = ""
	secretKeyMu.Unlock()
}

func useTestSecretKey(t *testing.T) []byte {
	t.Helper()
	key := make([]byte, secretKeySize)
	for i := range key {
		key[i] = byte(i + 1)
	}
	resetSecretKey()
	t.Setenv(secretEnvVar, base64.StdEncoding.EncodeToString(key))
	t.Cleanup(resetSecretKey)
	return key
}

func TestCryptoKeyFileCreated0600(t *testing.T) {
	resetSecretKey()
	t.Setenv(secretEnvVar, "")
	path := filepath.Join(t.TempDir(), "secret.key")
	SetSecretKeyPath(path)
	t.Cleanup(resetSecretKey)

	key, err := loadSecretKey()
	if err != nil {
		t.Fatal(err)
	}
	if len(key) != secretKeySize {
		t.Fatalf("key length = %d", len(key))
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("key mode = %o, want 600", mode)
	}
	again, err := loadSecretKey()
	if err != nil || !bytes.Equal(again, key) {
		t.Fatalf("cached key mismatch: %v", err)
	}
}

func TestCryptoEnvKeyWinsOverFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secret.key")
	fileKey := bytes.Repeat([]byte{1}, secretKeySize)
	if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(fileKey)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	envKey := bytes.Repeat([]byte{2}, secretKeySize)
	resetSecretKey()
	SetSecretKeyPath(path)
	t.Setenv(secretEnvVar, base64.StdEncoding.EncodeToString(envKey))
	t.Cleanup(resetSecretKey)

	got, err := loadSecretKey()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, envKey) {
		t.Fatalf("key = %x, want the environment key", got)
	}
}

func TestCryptoSecretRoundtrip(t *testing.T) {
	useTestSecretKey(t)
	for _, plain := range []string{"secret", "sk-with-…-unicode-✓", ""} {
		sealed, err := encryptSecret(plain)
		if err != nil {
			t.Fatalf("encrypt %q: %v", plain, err)
		}
		if plain != "" && !strings.HasPrefix(sealed, secretPrefix) {
			t.Fatalf("sealed value lacks prefix: %q", sealed)
		}
		if plain != "" && strings.Contains(sealed, plain) {
			t.Fatalf("sealed value leaks plaintext: %q", sealed)
		}
		got, err := decryptSecret(sealed)
		if err != nil {
			t.Fatalf("decrypt %q: %v", plain, err)
		}
		if got != plain {
			t.Fatalf("roundtrip = %q, want %q", got, plain)
		}
		again, err := encryptSecret(sealed)
		if err != nil || again != sealed {
			t.Fatalf("re-encrypt changed value: %v %q", err, again)
		}
	}
}

func TestCryptoWrongKey(t *testing.T) {
	useTestSecretKey(t)
	sealed, err := encryptSecret("top-secret")
	if err != nil {
		t.Fatal(err)
	}
	other := make([]byte, secretKeySize)
	for i := range other {
		other[i] = byte(255 - i)
	}
	resetSecretKey()
	t.Setenv(secretEnvVar, base64.StdEncoding.EncodeToString(other))
	if _, err := decryptSecret(sealed); err == nil {
		t.Fatal("decrypt with the wrong key succeeded")
	}
}

func TestCryptoTampered(t *testing.T) {
	useTestSecretKey(t)
	sealed, err := encryptSecret("top-secret")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(sealed, secretPrefix))
	if err != nil {
		t.Fatal(err)
	}
	raw[len(raw)-1] ^= 0xff
	tampered := secretPrefix + base64.StdEncoding.EncodeToString(raw)
	if _, err := decryptSecret(tampered); err == nil {
		t.Fatal("tampered payload decrypted")
	}
	if _, err := decryptSecret(secretPrefix + "not-base64!"); err == nil {
		t.Fatal("invalid base64 decrypted")
	}
}

func TestCryptoLegacyPlaintext(t *testing.T) {
	useTestSecretKey(t)
	got, err := decryptSecret("legacy-plaintext")
	if err != nil {
		t.Fatal(err)
	}
	if got != "legacy-plaintext" {
		t.Fatalf("legacy passthrough = %q", got)
	}
}

func cryptoTestTask(t *testing.T, d *DB) int64 {
	t.Helper()
	task, err := d.CreateTask("d", "g", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.DeleteTask(task.ID) })
	return task.ID
}

func clearBackfillFlag(t *testing.T, d *DB) {
	t.Helper()
	if _, err := d.Exec(`DELETE FROM settings WHERE key=$1`, secretBackfillID); err != nil {
		t.Fatal(err)
	}
}

func TestSecretBackfillIdempotent(t *testing.T) {
	useTestSecretKey(t)
	d := openTest(t)
	clearBackfillFlag(t, d)

	var profileID int64
	if err := d.QueryRow(`INSERT INTO llm_profiles(name,format,model,api_key)
VALUES('crypto-backfill-profile','openai','m','legacy-profile-key') RETURNING id`).Scan(&profileID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM llm_profiles WHERE id=$1`, profileID) })

	taskID := cryptoTestTask(t, d)

	var credentialID int64
	if err := d.QueryRow(`INSERT INTO task_credentials(task_id,domain,username,password)
VALUES($1,'example.com','user','legacy-credential-password') RETURNING id`, taskID).Scan(&credentialID); err != nil {
		t.Fatal(err)
	}

	var channelID int64
	if err := d.QueryRow(`INSERT INTO notification_channels(name,kind,config)
VALUES('crypto-backfill-channel','slack','{"webhook":"https://example.com/legacy","channel":"#ops"}') RETURNING id`).Scan(&channelID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM notification_channels WHERE id=$1`, channelID) })

	if err := d.backfillSecrets(context.Background(), d.DB); err != nil {
		t.Fatalf("first backfill: %v", err)
	}
	firstProfile, firstCredential, firstChannel := "", "", ""
	if err := d.QueryRow(`SELECT api_key FROM llm_profiles WHERE id=$1`, profileID).Scan(&firstProfile); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT password FROM task_credentials WHERE id=$1`, credentialID).Scan(&firstCredential); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT config::text FROM notification_channels WHERE id=$1`, channelID).Scan(&firstChannel); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"profile": firstProfile, "credential": firstCredential, "channel": firstChannel} {
		if !strings.Contains(value, secretPrefix) && !strings.Contains(value, secretPrefixV2) {
			t.Fatalf("%s was not encrypted: %q", name, value)
		}
	}

	if err := d.backfillSecrets(context.Background(), d.DB); err != nil {
		t.Fatalf("second backfill: %v", err)
	}
	secondProfile, secondCredential, secondChannel := "", "", ""
	_ = d.QueryRow(`SELECT api_key FROM llm_profiles WHERE id=$1`, profileID).Scan(&secondProfile)
	_ = d.QueryRow(`SELECT password FROM task_credentials WHERE id=$1`, credentialID).Scan(&secondCredential)
	_ = d.QueryRow(`SELECT config::text FROM notification_channels WHERE id=$1`, channelID).Scan(&secondChannel)
	if secondProfile != firstProfile || secondCredential != firstCredential || secondChannel != firstChannel {
		t.Fatal("second backfill re-encrypted existing values")
	}
}

func TestProfileSecretRoundtrip(t *testing.T) {
	useTestSecretKey(t)
	d := openTest(t)
	id, err := d.SaveProfile(&LLMProfile{
		Name: "crypto-profile-" + t.Name(), Format: "openai", Model: "m", APIKey: "  sk-abcdefgh1234  ",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id) })

	var raw string
	if err := d.QueryRow(`SELECT api_key FROM llm_profiles WHERE id=$1`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if !isEncryptedSecret(raw) || strings.Contains(raw, "1234") {
		t.Fatalf("raw profile key not encrypted: %q", raw)
	}
	list, err := d.ListProfiles()
	if err != nil {
		t.Fatal(err)
	}
	var hint string
	for _, p := range list {
		if p.ID == id {
			hint = p.APIKeyHint
			if p.APIKey != "" {
				t.Fatalf("list leaked the key: %q", p.APIKey)
			}
		}
	}
	if hint != "…1234" {
		t.Fatalf("hint = %q, want the last four plaintext characters", hint)
	}
	stored, err := d.ProfileByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if stored.APIKey != "sk-abcdefgh1234" {
		t.Fatalf("decrypted key = %q", stored.APIKey)
	}

	if _, err := d.SaveProfile(&LLMProfile{ID: id, Name: stored.Name, Format: stored.Format, Model: stored.Model}); err != nil {
		t.Fatal(err)
	}
	stored, err = d.ProfileByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if stored.APIKey != "sk-abcdefgh1234" {
		t.Fatalf("blank update dropped the key: %q", stored.APIKey)
	}
}

func TestCredentialSecretRoundtrip(t *testing.T) {
	useTestSecretKey(t)
	d := openTest(t)
	taskID := cryptoTestTask(t, d)

	credential, err := d.UpsertTaskCredential(taskID, TaskCredentialInput{
		Domain: "example.com", Username: "admin", Password: "hunter2", Source: "user",
	})
	if err != nil {
		t.Fatal(err)
	}
	if credential.Password != "hunter2" {
		t.Fatalf("returned password = %q", credential.Password)
	}
	var raw string
	if err := d.QueryRow(`SELECT password FROM task_credentials WHERE id=$1`, credential.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if !isEncryptedSecret(raw) {
		t.Fatalf("raw credential password not encrypted: %q", raw)
	}
	list, err := d.TaskCredentials(taskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Password != "hunter2" {
		t.Fatalf("listed credentials = %+v", list)
	}
}

func TestNotifyConfigSelectiveEncryption(t *testing.T) {
	useTestSecretKey(t)
	d := openTest(t)
	config := json.RawMessage(`{
		"webhook":"https://hooks.example.com/secret",
		"token":"token-value",
		"password":"password-value",
		"api_key":"key-value",
		"nested":{"secret":"nested-value"},
		"headers":{"Authorization":"Bearer header-value"},
		"channel":"#alerts",
		"port":587,
		"enabled":true
	}`)
	id, err := d.SaveNotificationChannel(context.Background(), &NotificationChannel{
		Name: "crypto-notify-" + t.Name(), Kind: "slack", Config: config,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM notification_channels WHERE id=$1`, id) })

	var raw []byte
	if err := d.QueryRow(`SELECT config::text FROM notification_channels WHERE id=$1`, id).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var stored map[string]any
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"webhook", "token", "password", "api_key"} {
		value, _ := stored[key].(string)
		if !strings.HasPrefix(value, secretPrefix) {
			t.Fatalf("%s was stored plaintext: %q", key, value)
		}
	}
	nested := stored["nested"].(map[string]any)
	if value, _ := nested["secret"].(string); !strings.HasPrefix(value, secretPrefix) {
		t.Fatalf("nested secret was stored plaintext: %q", value)
	}
	headers := stored["headers"].(map[string]any)
	if value, _ := headers["Authorization"].(string); !strings.HasPrefix(value, secretPrefix) {
		t.Fatalf("header value was stored plaintext: %q", value)
	}
	if stored["channel"] != "#alerts" {
		t.Fatalf("non-secret value changed: %v", stored["channel"])
	}
	if stored["port"] != float64(587) || stored["enabled"] != true {
		t.Fatalf("non-string values changed: %v", stored)
	}

	got, err := d.NotificationChannelByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var plain map[string]any
	if err := json.Unmarshal(got.Config, &plain); err != nil {
		t.Fatal(err)
	}
	if plain["webhook"] != "https://hooks.example.com/secret" || plain["token"] != "token-value" ||
		plain["password"] != "password-value" || plain["api_key"] != "key-value" {
		t.Fatalf("decrypted config = %v", plain)
	}
	if plain["nested"].(map[string]any)["secret"] != "nested-value" {
		t.Fatalf("nested secret = %v", plain["nested"])
	}
	if plain["headers"].(map[string]any)["Authorization"] != "Bearer header-value" {
		t.Fatalf("decrypted header = %v", plain["headers"])
	}
}

func TestProfileWrongKeyFailsClosed(t *testing.T) {
	useTestSecretKey(t)
	d := openTest(t)
	id, err := d.SaveProfile(&LLMProfile{
		Name: "crypto-wrong-key-" + t.Name(), Format: "openai", Model: "m", APIKey: "sk-wrong-key",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id) })

	other := make([]byte, secretKeySize)
	for i := range other {
		other[i] = byte(200 - i)
	}
	resetSecretKey()
	t.Setenv(secretEnvVar, base64.StdEncoding.EncodeToString(other))
	if _, err := d.ProfileByID(id); err == nil {
		t.Fatal("profile read with the wrong key returned no error")
	}
	if _, err := d.ListProfiles(); err != nil {
		t.Fatalf("list reads only the hint and must survive: %v", err)
	}
}

func TestNotifyConfigTamperedFailsClosed(t *testing.T) {
	useTestSecretKey(t)
	d := openTest(t)
	id, err := d.SaveNotificationChannel(context.Background(), &NotificationChannel{
		Name: "crypto-tampered-" + t.Name(), Kind: "slack",
		Config: json.RawMessage(`{"webhook":"https://example.com/hook"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM notification_channels WHERE id=$1`, id) })

	if _, err := d.Exec(`UPDATE notification_channels SET config='{"webhook":"enc:v1:AAAA"}' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := d.NotificationChannelByID(context.Background(), id); err == nil {
		t.Fatal("tampered channel config decrypted without error")
	}
}
