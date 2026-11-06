// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"database/sql"
	"errors"
)

// ErrScopeDigestStale means the caller reviewed a revision that has since been
// replaced; the write is refused so an operator never overwrites a newer scope
// with an older edit.
var ErrScopeDigestStale = errors.New("scope digest does not match the stored revision")

// GetTaskScope returns the pinned scope source and digest for an exploration.
// A missing row yields ("", "", nil).
func (d *DB) GetTaskScope(explorationID int64) (source, digest string, err error) {
	err = d.QueryRow(`SELECT source, digest FROM task_scopes WHERE exploration_id=$1`, explorationID).
		Scan(&source, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return source, digest, err
}

// SetTaskScope atomically pins a compiled scope. An empty reviewed revision
// expects no stored row; otherwise the stored digest must still match.
func (d *DB) SetTaskScope(explorationID int64, source, digest, wantDigest string) error {
	var result sql.Result
	var err error
	if wantDigest == "" {
		result, err = d.Exec(`INSERT INTO task_scopes(exploration_id,source,digest,updated_at)
			VALUES($1,$2,$3,now()) ON CONFLICT(exploration_id) DO NOTHING`,
			explorationID, source, digest)
	} else {
		result, err = d.Exec(`UPDATE task_scopes SET source=$2,digest=$3,updated_at=now()
			WHERE exploration_id=$1 AND digest=$4`, explorationID, source, digest, wantDigest)
	}
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed != 1 {
		return ErrScopeDigestStale
	}
	return nil
}
