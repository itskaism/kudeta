// SPDX-License-Identifier: AGPL-3.0-or-later

package db

// Persistence for cold-node compression: the exploration round counter,
// cold stamps, content versions, digest nodes and the covers edges that record
// which digest has folded a node.

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// BumpRound advances the exploration's planner-round counter and returns the new
// value. The planner calls it once per wake-up.
func (s *ExplorationStore) BumpRound() (int64, error) {
	var round int64
	err := s.db.QueryRow(`UPDATE explorations SET round_no = round_no + 1 WHERE id=$1 RETURNING round_no`, s.expID).Scan(&round)
	return round, err
}

// RoundNo reads the current planner-round counter.
func (s *ExplorationStore) RoundNo() (int64, error) {
	var round int64
	err := s.db.QueryRow(`SELECT round_no FROM explorations WHERE id=$1`, s.expID).Scan(&round)
	return round, err
}

// ColdStamps maps every foldable node (intent or fact) to its cold_since_round,
// with a nil value for hot/unstamped nodes. Callers use it both for the ≥R
// debounce and to decide which stamps to set or clear.
func (s *ExplorationStore) ColdStamps() (map[int64]*int64, error) {
	rows, err := s.db.Query(`SELECT id, cold_since_round FROM exploration_nodes
		WHERE exploration_id=$1 AND kind IN ('intent','fact')`, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]*int64{}
	for rows.Next() {
		var id int64
		var stamp sql.NullInt64
		if err := rows.Scan(&id, &stamp); err != nil {
			return nil, err
		}
		if stamp.Valid {
			round := stamp.Int64
			out[id] = &round
		} else {
			out[id] = nil
		}
	}
	return out, rows.Err()
}

// StampOp sets (Set) or clears (!Set) one node's cold stamp at Round.
type StampOp struct {
	ID    int64
	Set   bool
	Round int64
}

// ApplyStampOps writes a stamp batch in one transaction.
func (s *ExplorationStore) ApplyStampOps(ops []StampOp) error {
	if len(ops) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, op := range ops {
		var err error
		if op.Set {
			_, err = tx.Exec(`UPDATE exploration_nodes SET cold_since_round=$1 WHERE id=$2 AND exploration_id=$3`, op.Round, op.ID, s.expID)
		} else {
			_, err = tx.Exec(`UPDATE exploration_nodes SET cold_since_round=NULL WHERE id=$1 AND exploration_id=$2`, op.ID, s.expID)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ContentVersions maps every node id to its content_version.
func (s *ExplorationStore) ContentVersions() (map[int64]int, error) {
	rows, err := s.db.Query(`SELECT id, content_version FROM exploration_nodes WHERE exploration_id=$1`, s.expID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int{}
	for rows.Next() {
		var id int64
		var version int
		if err := rows.Scan(&id, &version); err != nil {
			return nil, err
		}
		out[id] = version
	}
	return out, rows.Err()
}

// ActiveDigests lists the exploration's active digest nodes, oldest first.
func (s *ExplorationStore) ActiveDigests() ([]*Node, error) {
	rows, err := s.db.Query(`SELECT `+nodeCols+` FROM exploration_nodes
		WHERE exploration_id=$1 AND kind=$2 AND state=$3 ORDER BY id`, s.expID, KindDigest, StateDigestActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanNodes(rows)
}

// AddDigest stores one digest node plus its covers edges in a single
// transaction and returns the new digest id. The payload carries the digest
// body, member ids, generation and signature.
func (s *ExplorationStore) AddDigest(payload map[string]any, memberIDs []int64) (int64, error) {
	return s.addDigest(payload, memberIDs, nil)
}

var ErrDigestStale = errors.New("digest members changed during compression")

// AddDigestChecked rejects the whole fold if a member is missing, hot or changed.
func (s *ExplorationStore) AddDigestChecked(payload map[string]any, memberIDs []int64, versions map[int64]int) (int64, error) {
	if len(memberIDs) == 0 || len(versions) == 0 {
		return 0, ErrDigestStale
	}
	return s.addDigest(payload, memberIDs, versions)
}

func (s *ExplorationStore) checkDigestMembers(tx *sql.Tx, memberIDs []int64, versions map[int64]int) error {
	// New edges need a foreign-key lock on this exploration. Take the lock
	// before reading the graph so the next statement sees committed links.
	if _, err := tx.Exec(`SELECT id FROM explorations WHERE id=$1 FOR UPDATE`, s.expID); err != nil {
		return err
	}
	// A live intent makes its ancestors and immediate children hot. Lock just
	// the members, their descendants and their direct parents against updates.
	rows, err := tx.Query(`
WITH RECURSIVE descendants(id) AS (
    SELECT unnest($2::bigint[])
    UNION
    SELECT e.dst_id FROM exploration_edges e JOIN descendants d ON d.id=e.src_id
    WHERE e.exploration_id=$1 AND e.rel<>$3
), relevant(id) AS (
    SELECT id FROM descendants
    UNION
    SELECT src_id FROM exploration_edges
    WHERE exploration_id=$1 AND rel<>$3 AND dst_id=ANY($2::bigint[])
), locked AS (
    SELECT n.id, n.content_version, n.kind='intent' AND n.state IN ('open','running','paused') AS live
    FROM exploration_nodes n JOIN relevant r ON r.id=n.id
    WHERE n.exploration_id=$1 AND (n.kind='intent' OR (n.kind='fact' AND n.id=ANY($2::bigint[])))
    ORDER BY n.id FOR SHARE OF n
)
SELECT id, content_version, live FROM locked WHERE id=ANY($2::bigint[]) OR live`,
		s.expID, memberIDs, RelCovers)
	if err != nil {
		return err
	}
	defer rows.Close()
	return matchDigestMembers(rows, len(memberIDs), versions)
}

func matchDigestMembers(rows *sql.Rows, memberCount int, versions map[int64]int) error {
	seen := 0
	for rows.Next() {
		var id int64
		var version int
		var live bool
		if err := rows.Scan(&id, &version, &live); err != nil {
			return err
		}
		if expected, ok := versions[id]; live || !ok || version != expected {
			return ErrDigestStale
		}
		seen++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if seen != memberCount {
		return ErrDigestStale
	}
	return nil
}

func (s *ExplorationStore) addDigest(payload map[string]any, memberIDs []int64, versions map[int64]int) (int64, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if versions != nil {
		if err := s.checkDigestMembers(tx, memberIDs, versions); err != nil {
			return 0, err
		}
	}
	var id int64
	if err := tx.QueryRow(`
INSERT INTO exploration_nodes(exploration_id, kind, payload, priority, state, origin)
VALUES ($1, $2, $3, 0, $4, 'compactor') RETURNING id`,
		s.expID, KindDigest, string(raw), StateDigestActive).Scan(&id); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`
INSERT INTO exploration_edges(exploration_id, src_id, rel, dst_id)
SELECT $1, $2, $3, member FROM unnest($4::bigint[]) AS members(member) WHERE member<>$2
ON CONFLICT (exploration_id, src_id, rel, dst_id) DO NOTHING`, s.expID, id, RelCovers, memberIDs); err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// CoveredMembers maps each active-digest member to its digest. Members of no
// active digest are absent. A torn major write can leave two covers edges for
// one member; the lowest digest id wins, deterministically.
func (s *ExplorationStore) CoveredMembers() (map[int64]int64, error) {
	rows, err := s.db.Query(`
SELECT e.dst_id, e.src_id
FROM exploration_edges e
JOIN exploration_nodes d ON d.id=e.src_id AND d.exploration_id=e.exploration_id
WHERE e.exploration_id=$1 AND e.rel=$2 AND d.kind=$3 AND d.state=$4
ORDER BY e.src_id`, s.expID, RelCovers, KindDigest, StateDigestActive)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var member, digest int64
		if err := rows.Scan(&member, &digest); err != nil {
			return nil, err
		}
		if _, seen := out[member]; !seen { // rows arrive by digest id
			out[member] = digest
		}
	}
	return out, rows.Err()
}

// DigestMembers returns the covered member ids, ascending.
func (s *ExplorationStore) DigestMembers(digestID int64) ([]int64, error) {
	rows, err := s.db.Query(`SELECT dst_id FROM exploration_edges
		WHERE exploration_id=$1 AND src_id=$2 AND rel=$3`, s.expID, digestID, RelCovers)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return ids, rows.Err()
}

// SupersedeDigests retires digests and deletes their covers edges atomically, so
// active coverage never counts a member twice during a major rewrite. The nodes
// themselves stay resolvable.
func (s *ExplorationStore) SupersedeDigests(ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err := tx.Exec(`DELETE FROM exploration_edges
			WHERE exploration_id=$1 AND src_id=$2 AND rel=$3`, s.expID, id, RelCovers); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE exploration_nodes SET state=$1 WHERE id=$2 AND exploration_id=$3 AND kind=$4`,
			StateDigestSuperseded, id, s.expID, KindDigest); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// NodeAssets maps each given node to the assets it is anchored to, for grouping
// cold digests by asset.
func (s *ExplorationStore) NodeAssets(ids []int64) (map[int64][]int64, error) {
	out := map[int64][]int64{}
	if len(ids) == 0 {
		return out, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, 0, len(ids)+1)
	args = append(args, s.expID)
	for i, id := range ids {
		placeholders[i] = fmt.Sprintf("$%d", i+2)
		args = append(args, id)
	}
	rows, err := s.db.Query(`SELECT a.node_id, a.asset_id
		FROM exploration_anchors a
		JOIN exploration_nodes n ON n.id=a.node_id
		WHERE n.exploration_id=$1 AND a.node_id IN (`+strings.Join(placeholders, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var node, asset int64
		if err := rows.Scan(&node, &asset); err != nil {
			return nil, err
		}
		out[node] = append(out[node], asset)
	}
	return out, rows.Err()
}
