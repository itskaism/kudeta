// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/db"
)

// Cold digests fold old graph nodes out of the live overview. The overview
// shows digest bodies; expand_digest restores one digest's member list; member
// detail stays in node_detail.

// digestMemberEntry renders the compact member view used by expand_digest,
// matching the recent_facts/recent_done_intents middle level. store is the
// digest's owning store, which may be a read-only source task.
func (t *ToolSet) digestMemberEntry(store *db.ExplorationStore, id int64) map[string]any {
	node, _ := store.GetNode(id)
	if node == nil {
		return map[string]any{"id": id, "missing": true}
	}
	entry := compactNode(node)
	entry["state"] = node.State
	var payload map[string]any
	if json.Unmarshal(node.Payload, &payload) == nil {
		if confidence, ok := payload["confidence"].(string); ok && confidence != "" {
			entry["confidence"] = confidence
		}
	}
	return entry
}

// coldDigestsRecent flattens a store's active digests for the overview. Order
// follows the freshest member descending because node ids are monotonic, so a
// digest near the live frontier ranks first. Digests beyond cap are returned as
// ids so they remain reachable through expand_digest.
func coldDigestsRecent(store *db.ExplorationStore, cap int) (shown []map[string]any, moreIDs []int64) {
	digests, err := store.ActiveDigests()
	if err != nil || len(digests) == 0 {
		return nil, nil
	}
	type digestView struct {
		id        int64
		entry     map[string]any
		freshness int64
	}
	items := make([]digestView, 0, len(digests))
	for _, digest := range digests {
		var payload struct {
			Body string `json:"body"`
		}
		_ = json.Unmarshal(digest.Payload, &payload)
		members, _ := store.DigestMembers(digest.ID)
		var freshness int64
		if len(members) > 0 {
			freshness = members[len(members)-1]
		}
		items = append(items, digestView{
			id:        digest.ID,
			entry:     map[string]any{"id": digest.ID, "body": payload.Body, "member_count": len(members)},
			freshness: freshness,
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].freshness > items[j].freshness })
	for i, item := range items {
		if i < cap {
			shown = append(shown, item.entry)
			continue
		}
		moreIDs = append(moreIDs, item.id)
	}
	return shown, moreIDs
}

// hiddenMembersFor builds a fold predicate for a store: a member disappears
// only while it is covered by an active digest and still cold. A revived member
// is hot again and must render. Stores without digests hide nothing.
func hiddenMembersFor(store *db.ExplorationStore) func(int64) bool {
	covered, err := store.CoveredMembers()
	if err != nil || len(covered) == 0 {
		return func(int64) bool { return false }
	}
	graph, _, err := loadColdGraph(store)
	if err != nil {
		return func(int64) bool { return false }
	}
	hot := graph.hotSet()
	return func(id int64) bool {
		_, isCovered := covered[id]
		return isCovered && !hot[id]
	}
}

// resolveDigest searches the current task first, then each direct source task.
// It returns the digest, its owning store, and the source task id (0 = local).
func (t *ToolSet) resolveDigest(id int64) (*db.Node, *db.ExplorationStore, int64) {
	if node, _ := t.ts.GetNode(id); node != nil && node.Kind == db.KindDigest {
		return node, t.ts, 0
	}
	sources, _ := t.ts.DirectSourceStores()
	for _, source := range sources {
		if node, _ := source.Store.GetNode(id); node != nil && node.Kind == db.KindDigest {
			return node, source.Store, source.Task.TaskID
		}
	}
	return nil, nil, 0
}

// expandDigest restores a digest's folded members as a compact list. It is a
// separate tool from node_detail because the result is a list; member detail
// still comes from node_detail.
func (t *ToolSet) expandDigest() actool.CoreTool {
	return t.writeExpTool("expand_digest",
		"Expand a cold digest: returns the compact list of its folded members (id/summary/state/confidence), same shape as the overview's recent_facts/recent_done_intents. For a member's full detail/evidence use node_detail(member_id).",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"id": map[string]any{"type": "integer", "description": "digest node id (from the overview's cold_digests)"},
			},
			"required": []any{"id"},
		},
		func(_ context.Context, raw json.RawMessage) (actool.Result, error) {
			var input struct {
				ID int64 `json:"id"`
			}
			_ = json.Unmarshal(raw, &input)
			node, store, sourceTaskID := t.resolveDigest(input.ID)
			if node == nil {
				return jsonResult(map[string]any{"error": fmt.Sprintf("#%d is not a digest node (not found in this task or in directly related tasks)", input.ID)})
			}
			var payload struct {
				Body string `json:"body"`
			}
			_ = json.Unmarshal(node.Payload, &payload)
			memberIDs, _ := store.DigestMembers(input.ID)
			members := make([]map[string]any, 0, len(memberIDs))
			for _, memberID := range memberIDs {
				entry := t.digestMemberEntry(store, memberID)
				if sourceTaskID > 0 {
					entry["inherited"] = true
					entry["source_task_id"] = sourceTaskID
				}
				members = append(members, entry)
			}
			out := map[string]any{"id": input.ID, "state": node.State, "body": payload.Body, "members": members}
			if sourceTaskID > 0 {
				out["inherited"] = true
				out["source_task_id"] = sourceTaskID
			}
			return jsonResult(out)
		})
}
