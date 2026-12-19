// SPDX-License-Identifier: AGPL-3.0-or-later
// Unified owner-scoped session index combining standalone conversations and
// tasks for the OMP-style single-workspace rail.

package server

import (
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/itskaism/kudeta/db"
)

// UnifiedSessionItem is one row in the unified left rail. Kind + ID uniquely
// identify the owner so numeric conversation IDs and task IDs never collide.
type UnifiedSessionItem struct {
	Key                       string `json:"key"`
	Kind                      string `json:"kind"` // "conversation" | "task"
	ID                        string `json:"id"`
	Title                     string `json:"title"`
	Status                    string `json:"status"`
	AgentKey                  string `json:"agent_key,omitempty"`
	Pinned                    bool   `json:"pinned"`
	Archived                  bool   `json:"archived"`
	Running                   bool   `json:"running"`
	ActiveAgents              int    `json:"active_agents"`
	PendingApprovals          int    `json:"pending_approvals"`
	PendingQuestions          int    `json:"pending_questions"`
	FindingsCount             int    `json:"findings_count"`
	AuthorizedScopeConfigured *bool  `json:"authorized_scope_configured,omitempty"`
	UpdatedAt                 string `json:"updated_at"`
	CreatedAt                 string `json:"created_at"`
}

func (s *Server) listUnifiedSessions(w http.ResponseWriter, r *http.Request) {
	pg := s.m.PG()
	identity := operatorFrom(r)
	scoped := identity != nil && identity.Role != db.RoleAdmin

	var degraded []string
	items := make([]UnifiedSessionItem, 0, 32)

	// 1. Collect task-level summary maps in O(1) SQL round-trips (never N+1).
	pendingApprovalsByTask := map[string]int{}
	pendingApprovalsByConv := map[int64]int{}
	pendingQuestionsByTask := map[int64]int{}
	pendingQuestionsByConv := map[int64]int{}
	activeAgentsByExp := map[int64]int{}
	pinnedScopeByExp := map[int64]bool{}
	metrics := map[int64]db.TaskSessionMetric{}

	if pg != nil {
		if m, err := pg.TaskSessionMetricsAll(); err != nil {
			log.Printf("[sessions] task metrics query failed: %v", err)
			degraded = append(degraded, "task_metrics")
		} else {
			metrics = m
		}
		if rows, err := pg.Query(`SELECT COALESCE(task_id,''), COALESCE(conversation_id,0), COUNT(*) FROM intercept_pending WHERE status='pending' GROUP BY task_id, conversation_id`); err != nil {
			log.Printf("[sessions] pending approvals query failed: %v", err)
			degraded = append(degraded, "approvals")
		} else {
			for rows.Next() {
				var tid string
				var cid int64
				var cnt int
				if rows.Scan(&tid, &cid, &cnt) == nil {
					if tid != "" {
						pendingApprovalsByTask[tid] += cnt
					}
					if cid > 0 {
						pendingApprovalsByConv[cid] += cnt
					}
				}
			}
			_ = rows.Close()
		}
		if rows, err := pg.Query(`SELECT COALESCE(task_id,0), COALESCE(conversation_id,0), COUNT(*) FROM operator_questions WHERE state='pending' GROUP BY task_id, conversation_id`); err != nil {
			log.Printf("[sessions] pending questions query failed: %v", err)
			degraded = append(degraded, "operator_questions")
		} else {
			for rows.Next() {
				var tid, cid int64
				var cnt int
				if rows.Scan(&tid, &cid, &cnt) == nil {
					if tid > 0 {
						pendingQuestionsByTask[tid] += cnt
					}
					if cid > 0 {
						pendingQuestionsByConv[cid] += cnt
					}
				}
			}
			_ = rows.Close()
		}
		if rows, err := pg.Query(`SELECT exploration_id, COUNT(*) FROM runtime_agents WHERE agent_key='worker' AND state IN ('running','queued') GROUP BY exploration_id`); err != nil {
			log.Printf("[sessions] active agents query failed: %v", err)
			degraded = append(degraded, "runtime_agents")
		} else {
			for rows.Next() {
				var expID int64
				var cnt int
				if rows.Scan(&expID, &cnt) == nil {
					activeAgentsByExp[expID] = cnt
				}
			}
			_ = rows.Close()
		}
		if rows, err := pg.Query(`SELECT exploration_id FROM task_scopes WHERE btrim(source) <> ''`); err != nil {
			log.Printf("[sessions] task scopes query failed: %v", err)
			degraded = append(degraded, "task_scopes")
		} else {
			for rows.Next() {
				var expID int64
				if rows.Scan(&expID) == nil {
					pinnedScopeByExp[expID] = true
				}
			}
			_ = rows.Close()
		}
	}

	// 2. Append owner-scoped tasks.
	for _, t := range s.m.List() {
		if scoped && !s.operatorOwns(identity, t) {
			continue
		}
		status := s.resolvedTaskStatus(t)
		metric := metrics[t.ExpID]
		var lastSec int64
		if !metric.LastActivity.IsZero() {
			lastSec = metric.LastActivity.Unix()
		}
		if s.engine != nil {
			if live := s.engine.LastActivity(t.ID); live > lastSec {
				lastSec = live
			}
		}
		if lastSec <= 0 {
			lastSec = t.CreatedAt
		}
		title := strings.TrimSpace(t.Name)
		if title == "" {
			title = strings.TrimSpace(t.Description)
		}
		if title == "" {
			title = strings.TrimSpace(t.Goal)
		}
		if title == "" {
			title = "Task #" + t.ID
		}
		tidNum, _ := strconv.ParseInt(t.ID, 10, 64)
		hasScope := pinnedScopeByExp[t.ExpID]
		items = append(items, UnifiedSessionItem{
			Key:                       "task:" + t.ID,
			Kind:                      "task",
			ID:                        t.ID,
			Title:                     title,
			Status:                    status,
			Pinned:                    t.PinnedAt > 0,
			Archived:                  false,
			Running:                   status == "running",
			ActiveAgents:              activeAgentsByExp[t.ExpID],
			PendingApprovals:          pendingApprovalsByTask[t.ID],
			PendingQuestions:          pendingQuestionsByTask[tidNum],
			FindingsCount:             metric.Findings,
			AuthorizedScopeConfigured: &hasScope,
			UpdatedAt:                 time.Unix(lastSec, 0).UTC().Format(time.RFC3339),
			CreatedAt:                 time.Unix(t.CreatedAt, 0).UTC().Format(time.RFC3339),
		})
	}

	// 3. Append standalone conversations for admins only. Standalone
	// conversations have no per-operator ownership and stay admin-only across
	// the HTTP surface.
	if pg != nil && !scoped {

		threads, err := pg.ListConversations()
		if err != nil {
			log.Printf("[sessions] conversations query failed: %v", err)
			degraded = append(degraded, "conversations")
		} else {
			s.chatMu.Lock()
			for _, th := range threads {
				running := s.chatBusy[s.convBusyKey(th.ID)]
				status := "idle"
				if running {
					status = "running"
				}
				title := strings.TrimSpace(th.Title)
				if title == "" {
					title = "Conversation #" + strconv.FormatInt(th.ID, 10)
				}
				idStr := strconv.FormatInt(th.ID, 10)
				items = append(items, UnifiedSessionItem{
					Key:              "conversation:" + idStr,
					Kind:             "conversation",
					ID:               idStr,
					Title:            title,
					Status:           status,
					AgentKey:         th.AgentKey,
					Pinned:           th.Pinned,
					Archived:         false,
					Running:          running,
					ActiveAgents:     boolToInt(running),
					PendingApprovals: pendingApprovalsByConv[th.ID],
					PendingQuestions: pendingQuestionsByConv[th.ID],
					UpdatedAt:        th.UpdatedAt.UTC().Format(time.RFC3339),
					CreatedAt:        th.CreatedAt.UTC().Format(time.RFC3339),
				})
			}
			s.chatMu.Unlock()
		}
	}

	// Sort pinned first, then most recently updated descending, then key for stability.
	sort.Slice(items, func(i, j int) bool {
		if items[i].Pinned != items[j].Pinned {
			return items[i].Pinned
		}
		if items[i].UpdatedAt != items[j].UpdatedAt {
			return items[i].UpdatedAt > items[j].UpdatedAt
		}
		return items[i].Key < items[j].Key
	})

	resp := map[string]any{"sessions": items}
	if len(degraded) > 0 {
		resp["degraded"] = degraded
	}
	writeJSON(w, http.StatusOK, resp)
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
