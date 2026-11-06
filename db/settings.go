// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import "database/sql"

// Key-value settings the UI toggles at runtime. The ok/err split matters: a read
// failure is not the same as an unset key, and auth relies on the difference.

// GetSetting returns a stored value; ok=false means the key does not exist.
func (d *DB) GetSetting(key string) (string, bool, error) {
	var v string
	err := d.QueryRow(`SELECT value FROM settings WHERE key=$1`, key).Scan(&v)
	switch {
	case err == sql.ErrNoRows:
		return "", false, nil
	case err != nil:
		return "", false, err
	}
	return v, true, nil
}

// SetSetting inserts or replaces a value.
func (d *DB) SetSetting(key, value string) error {
	_, err := d.Exec(`INSERT INTO settings(key, value) VALUES($1,$2)
ON CONFLICT (key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`, key, value)
	return err
}

// InsertSettingIfAbsent writes only when the key is free. The primary key is the
// arbiter, so two first-run writers cannot overwrite each other.
func (d *DB) InsertSettingIfAbsent(key, value string) (bool, error) {
	res, err := d.Exec(`INSERT INTO settings(key, value) VALUES($1,$2)
ON CONFLICT (key) DO NOTHING`, key, value)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// GetBool reads a boolean flag, falling back to def on any problem.
func (d *DB) GetBool(key string, def bool) bool {
	v, ok, err := d.GetSetting(key)
	if err != nil || !ok {
		return def
	}
	switch v {
	case "true", "1":
		return true
	case "false", "0":
		return false
	}
	return def
}

// SetBool stores a boolean flag as literal text.
func (d *DB) SetBool(key string, val bool) error {
	if val {
		return d.SetSetting(key, "true")
	}
	return d.SetSetting(key, "false")
}
