// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import "time"

// AssetInterceptRule is one global asset blocklist row. The rule matches the
// target asset (exact/fuzzy domain, IP or URL, or a CIDR range) rather than a
// tool call. Task-level rows reuse the shape with an Action of block or allow;
// global rows always leave Action empty, which reads as block.
type AssetInterceptRule struct {
	ID        int64     `json:"id"`
	Enabled   bool      `json:"enabled"`
	Kind      string    `json:"kind"`
	Pattern   string    `json:"pattern"`
	Note      string    `json:"note"`
	Builtin   bool      `json:"builtin"`
	Action    string    `json:"action,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

const assetInterceptRuleCols = `id, enabled, kind, pattern, note, builtin, created_at, updated_at`

type ruleScanner interface{ Scan(...any) error }

func scanAssetInterceptRule(row ruleScanner) (AssetInterceptRule, error) {
	var rule AssetInterceptRule
	err := row.Scan(&rule.ID, &rule.Enabled, &rule.Kind, &rule.Pattern, &rule.Note,
		&rule.Builtin, &rule.CreatedAt, &rule.UpdatedAt)
	return rule, err
}

// ListAssetInterceptRules returns every rule, built-ins first, newest first.
func (d *DB) ListAssetInterceptRules() ([]AssetInterceptRule, error) {
	rows, err := d.Query(`SELECT ` + assetInterceptRuleCols +
		` FROM asset_intercept_rules ORDER BY builtin DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AssetInterceptRule
	for rows.Next() {
		rule, err := scanAssetInterceptRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rule)
	}
	return out, rows.Err()
}

// CreateAssetInterceptRule inserts a user rule; built-in stays false.
func (d *DB) CreateAssetInterceptRule(kind, pattern, note string, enabled bool) (AssetInterceptRule, error) {
	return scanAssetInterceptRule(d.QueryRow(`
INSERT INTO asset_intercept_rules(enabled, kind, pattern, note, builtin)
VALUES ($1, $2, $3, $4, false)
RETURNING `+assetInterceptRuleCols, enabled, kind, pattern, note))
}

// UpdateAssetInterceptRule replaces the editable fields of one rule.
func (d *DB) UpdateAssetInterceptRule(id int64, kind, pattern, note string, enabled bool) (AssetInterceptRule, error) {
	return scanAssetInterceptRule(d.QueryRow(`
UPDATE asset_intercept_rules
   SET enabled=$2, kind=$3, pattern=$4, note=$5
 WHERE id=$1
RETURNING `+assetInterceptRuleCols, id, enabled, kind, pattern, note))
}

// DeleteAssetInterceptRule removes one rule, built-in or not.
func (d *DB) DeleteAssetInterceptRule(id int64) error {
	_, err := d.Exec(`DELETE FROM asset_intercept_rules WHERE id=$1`, id)
	return err
}

// ToggleAssetInterceptRule sets a rule's enabled flag.
func (d *DB) ToggleAssetInterceptRule(id int64, enabled bool) error {
	_, err := d.Exec(`UPDATE asset_intercept_rules SET enabled=$2 WHERE id=$1`, id, enabled)
	return err
}
