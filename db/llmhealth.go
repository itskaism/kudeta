// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import "time"

// LLMHealth is one profile's persisted circuit-breaker state. The in-memory
// registry is authoritative; this only survives a restart.
type LLMHealth struct {
	ProfileID int64      `json:"profile_id"`
	Fails     int        `json:"fails"`
	Trips     int        `json:"trips"`
	OpenUntil *time.Time `json:"open_until"`
	LastError string     `json:"last_error"`
	LastAt    time.Time  `json:"last_at"`
}

// LoadLLMHealth returns profiles still cooling off; expired windows come back
// healthy instead of being replayed as broken.
func (d *DB) LoadLLMHealth() ([]LLMHealth, error) {
	rows, err := d.Query(`SELECT profile_id, fails, trips, open_until, COALESCE(last_error,''), last_at
FROM llm_profile_health WHERE open_until IS NOT NULL AND open_until > now()`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LLMHealth
	for rows.Next() {
		var h LLMHealth
		if err := rows.Scan(&h.ProfileID, &h.Fails, &h.Trips, &h.OpenUntil, &h.LastError, &h.LastAt); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// SaveLLMHealth upserts one profile's state.
func (d *DB) SaveLLMHealth(h LLMHealth) error {
	_, err := d.Exec(`INSERT INTO llm_profile_health(profile_id,fails,trips,open_until,last_error,last_at)
VALUES ($1,$2,$3,$4,$5,now())
ON CONFLICT (profile_id) DO UPDATE SET fails=EXCLUDED.fails, trips=EXCLUDED.trips,
  open_until=EXCLUDED.open_until, last_error=EXCLUDED.last_error, last_at=now()`,
		h.ProfileID, h.Fails, h.Trips, h.OpenUntil, h.LastError)
	return err
}

// ClearLLMHealth drops a profile's state for a manual recovery.
func (d *DB) ClearLLMHealth(profileID int64) error {
	_, err := d.Exec(`DELETE FROM llm_profile_health WHERE profile_id=$1`, profileID)
	return err
}
