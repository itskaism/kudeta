// SPDX-License-Identifier: AGPL-3.0-or-later
// Persistent administrative and security audit log backed by PostgreSQL.

package db

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

// AuditEvent records one durable administrative or security-relevant action.
type AuditEvent struct {
	ID           int64           `json:"id"`
	CreatedAt    time.Time       `json:"created_at"`
	Actor        string          `json:"actor"`
	Action       string          `json:"action"`
	ResourceType string          `json:"resource_type,omitempty"`
	ResourceID   string          `json:"resource_id,omitempty"`
	Detail       json.RawMessage `json:"detail,omitempty"`
}

// RecordAuditEvent appends an immutable audit record. Failures are returned to
// callers so security-sensitive surfaces can log them without crashing requests.
func (d *DB) RecordAuditEvent(ctx context.Context, actor, action, resourceType, resourceID string, detail any) error {
	if d == nil || d.DB == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	action = strings.TrimSpace(action)
	if action == "" {
		return nil
	}
	raw := []byte("{}")
	if detail != nil {
		if b, err := json.Marshal(detail); err == nil && len(b) > 0 && b[0] == '{' {
			raw = b
		}
	}
	_, err := d.ExecContext(ctx, `
INSERT INTO audit_events(actor, action, resource_type, resource_id, detail)
VALUES ($1, $2, $3, $4, $5::jsonb)`,
		strings.TrimSpace(actor), action, strings.TrimSpace(resourceType), strings.TrimSpace(resourceID), string(raw))
	if err != nil {
		return err
	}
	// Keep audit storage bounded to the newest 10,000 events.
	_, _ = d.ExecContext(ctx, `
DELETE FROM audit_events
WHERE id IN (
	SELECT id FROM audit_events
	ORDER BY created_at DESC, id DESC
	OFFSET 10000
)`)
	return nil
}

// ListAuditEvents returns newest-first administrative audit records, optionally
// filtered by action prefix or exact match.
func (d *DB) ListAuditEvents(ctx context.Context, actionFilter string, limit, offset int) ([]AuditEvent, int, error) {
	if d == nil || d.DB == nil {
		return nil, 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if limit <= 0 {
		limit = 50
	} else if limit > 500 {
		limit = 500
	}
	if offset < 0 {
		offset = 0
	}
	filter := strings.TrimSpace(actionFilter)

	var total int
	var err error
	if filter == "" {
		err = d.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_events`).Scan(&total)
	} else {
		err = d.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_events WHERE action ILIKE $1 ESCAPE '\'`, "%"+escapeLike(filter)+"%").Scan(&total)
	}
	if err != nil {
		return nil, 0, err
	}

	var query string
	var args []any
	if filter == "" {
		query = `SELECT id, created_at, actor, action, resource_type, resource_id, detail::text
FROM audit_events
ORDER BY created_at DESC, id DESC
LIMIT $1 OFFSET $2`
		args = []any{limit, offset}
	} else {
		query = `SELECT id, created_at, actor, action, resource_type, resource_id, detail::text
FROM audit_events
WHERE action ILIKE $1 ESCAPE '\'
ORDER BY created_at DESC, id DESC
LIMIT $2 OFFSET $3`
		args = []any{"%" + escapeLike(filter) + "%", limit, offset}
	}

	rows, err := d.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	out := make([]AuditEvent, 0, limit)
	for rows.Next() {
		var ev AuditEvent
		var detailText string
		if err := rows.Scan(&ev.ID, &ev.CreatedAt, &ev.Actor, &ev.Action, &ev.ResourceType, &ev.ResourceID, &detailText); err != nil {
			return nil, 0, err
		}
		if detailText != "" {
			ev.Detail = json.RawMessage(detailText)
		}
		out = append(out, ev)
	}
	return out, total, rows.Err()
}

// AllSettings returns every key/value pair from the settings table.
func (d *DB) AllSettings() (map[string]string, error) {
	if d == nil || d.DB == nil {
		return map[string]string{}, nil
	}
	rows, err := d.Query(`SELECT key, value FROM settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}
