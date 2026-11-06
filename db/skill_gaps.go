// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import "context"

// SkillGap is one requested-but-unavailable skill, aggregated by skill, agent
// and task category. Only miss rows feed this backlog.
type SkillGap struct {
	Skill      string `json:"skill"`
	AgentKey   string `json:"agent_key"`
	CategoryID int64  `json:"category_id"`
	Misses     int    `json:"misses"`
	Hits       int    `json:"hits"`
	LastSeen   int64  `json:"last_seen"`
}

// SkillGaps returns aggregated misses, highest first. Hits describe the same
// key so callers can derive a miss rate.
func (d *DB) SkillGaps(ctx context.Context, limit int) ([]SkillGap, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := d.QueryContext(ctx, `
		SELECT su.skill, COALESCE(su.agent_key,''), COALESCE(t.category_id,0),
		       COUNT(*) FILTER (WHERE NOT su.found) AS misses,
		       COUNT(*) FILTER (WHERE su.found) AS hits,
		       EXTRACT(EPOCH FROM MAX(su.ts))::bigint
		FROM skill_usage su
		LEFT JOIN tasks t ON t.id=su.task_id
		GROUP BY 1,2,3
		HAVING COUNT(*) FILTER (WHERE NOT su.found) > 0
		ORDER BY misses DESC, 6 DESC, 1
		LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SkillGap{}
	for rows.Next() {
		var gap SkillGap
		if err := rows.Scan(&gap.Skill, &gap.AgentKey, &gap.CategoryID, &gap.Misses,
			&gap.Hits, &gap.LastSeen); err != nil {
			return nil, err
		}
		out = append(out, gap)
	}
	return out, rows.Err()
}
