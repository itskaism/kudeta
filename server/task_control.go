// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/guard"
)

const maxBatchControlIDs = 100

type taskControlResult struct {
	ID     string `json:"id"`
	Paused bool   `json:"paused"`
	Queued bool   `json:"queued"`
	Status string `json:"status"`
}

type intentControlResult struct {
	ID      int64             `json:"id"`
	State   string            `json:"state"`
	Deleted *db.IntentCleanup `json:"deleted,omitempty"`
}

// parsedTaskID keeps an invalid request entry in the response even though it
// has no canonical form.
type parsedTaskID struct {
	id    string
	valid bool
}

// normalizeBatchTaskIDs trims and canonicalizes ids while preserving request
// order. Canonical duplicates collapse; invalid duplicates collapse by their
// raw text and remain visible as invalid.
func normalizeBatchTaskIDs(raw []string) []parsedTaskID {
	seen := map[string]bool{}
	seenInvalid := map[string]bool{}
	result := make([]parsedTaskID, 0, len(raw))
	for _, item := range raw {
		trimmed := strings.TrimSpace(item)
		id, valid := canonicalTaskID(trimmed)
		if !valid {
			if seenInvalid[trimmed] {
				continue
			}
			seenInvalid[trimmed] = true
			result = append(result, parsedTaskID{id: trimmed})
			continue
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		result = append(result, parsedTaskID{id: id, valid: true})
	}
	return result
}

type batchControlItem struct {
	ID     string `json:"id"`
	OK     bool   `json:"ok"`
	Status string `json:"status,omitempty"`
	Queued bool   `json:"queued,omitempty"`
	Error  string `json:"error,omitempty"`
}

// resumeAdmissionMode keeps a task's original admission path: an explicit
// bootstrap queue mode wins, and a never-started task without goals is also a
// bootstrap.
func (s *Server) resumeAdmissionMode(t *Task) string {
	if t == nil {
		return "resume"
	}
	lifecycle := t.lifecycleSnapshot()
	if lifecycle.QueueMode == "bootstrap" {
		return "bootstrap"
	}
	if lifecycle.FirstRunAt == 0 {
		if goals, err := t.Store.ListByKind(db.KindGoal, 1); err == nil && len(goals) == 0 {
			return "bootstrap"
		}
	}
	return "resume"
}

// applyTaskControl serves both single and batch pause/resume. Only paused
// tasks may be resumed; rerun and follow-up paths admit directly instead.
func (s *Server) applyTaskControl(t *Task, action string) (taskControlResult, error) {
	return s.applyTaskControlWithCause(t, action, agent.AbortPausedByUser)
}

func (s *Server) applyTaskControlWithCause(t *Task, action string, pauseCause error) (taskControlResult, error) {
	if t == nil {
		return taskControlResult{}, fmt.Errorf("task not found")
	}
	result := taskControlResult{ID: t.ID}

	switch action {
	case "pause":
		s.concMu.Lock()
		defer s.concMu.Unlock()

		current, exists := s.m.Task(t.ID)
		if !exists || current != t || s.engine.IsDeleting(t.ID) {
			return result, fmt.Errorf(errTaskCtrlDeleting)
		}
		if !s.engine.beginTaskOperation(t.ID) {
			return result, fmt.Errorf(errTaskCtrlDeleting)
		}
		defer s.engine.decInflight(t.ID)

		lifecycle := t.lifecycleSnapshot()
		if isTerminalStatus(lifecycle.Status) {
			return result, fmt.Errorf(errTaskCtrlTerminalPause)
		}
		if lifecycle.Paused {
			return result, fmt.Errorf(errTaskCtrlAlreadyPaused)
		}

		wasQueued := lifecycle.Queued
		engineWasPaused := s.engine.IsPaused(t.ID)
		if pauseCause == nil {
			pauseCause = agent.AbortPausedByUser
		}
		s.engine.Pause(t.ID, pauseCause)
		if err := s.m.ApplyTaskPause(t.ID); err != nil {
			if !engineWasPaused && !wasQueued {
				s.engine.Resume(t)
			}
			return result, err
		}
		// Only cancel a chat turn after the pause is durable, so a failed request
		// compensates fully instead of dropping the conversation turn.
		s.cancelTaskChat(t.ID, agent.AbortChatPausedWithTask)
		result.Paused, result.Status = true, "paused"
		go s.reconcileConcurrency()

	case "resume":
		if st := guard.GlobalToolFreeze(); st.Active {
			return result, fmt.Errorf("emergency stop is active; lift it before resuming tasks")
		}
		queued, err := s.admitPausedTask(t)
		if err != nil {
			return result, err
		}
		result.Queued = queued
		result.Status = map[bool]string{true: "queued", false: "running"}[queued]

	default:
		return result, fmt.Errorf("action must be pause|resume")
	}

	log.Printf("[task] #%s %s", t.ID, map[string]string{"pause": "paused", "resume": "resumed"}[action])
	return result, nil
}

// intentSummaryOf captures the pre-delete summary so the cancellation notice
// still has content after a hard delete removed the node.
func intentSummaryOf(node *db.Node) string {
	if node == nil {
		return ""
	}
	var payload map[string]any
	if json.Unmarshal(node.Payload, &payload) == nil {
		if summary, ok := payload["summary"].(string); ok {
			return summary
		}
	}
	return ""
}

func (s *Server) applyIntentControl(ctx context.Context, t *Task, iid int64, action, reason, mode string) (intentControlResult, error) {
	result := intentControlResult{ID: iid}
	node, err := t.Store.GetNode(iid)
	if err != nil {
		return result, err
	}
	if node == nil {
		if inherited, sourceErr := t.Store.GetNodeWithSources(iid); sourceErr == nil && inherited != nil && inherited.Inherited {
			return result, fmt.Errorf(errIntentCtrlInheritedReadonly)
		}
		return result, fmt.Errorf("intent not found")
	}
	if node.Kind != db.KindIntent {
		return result, fmt.Errorf("node is not an intent")
	}

	switch action {
	case "pause":
		if node.State != "running" {
			return result, fmt.Errorf(errIntentCtrlOnlyRunningPause)
		}
		if err := s.engine.ControlWork(ctx, iid, "pause"); err != nil {
			return result, err
		}
		result.State = "paused"

	case "resume":
		if node.State != "paused" {
			return result, fmt.Errorf(errIntentCtrlOnlyPausedResume)
		}
		changed, err := t.Store.CompareAndSetIntentState(iid, "paused", "open")
		if err != nil {
			return result, err
		}
		if !changed {
			return result, fmt.Errorf(errIntentCtrlStateConflictFmt, db.ErrIntentStateConflict)
		}
		t.Notify()
		result.State = "open"

	case "cancel":
		// Soft delete keeps the node and marks it deleted with the reason. Hard
		// delete removes the intent and exclusively supported descendants. Both
		// notify the planner through the cancelled trigger.
		if node.State != "running" && node.State != "paused" && node.State != "open" {
			return result, fmt.Errorf(errIntentCtrlOnlyDeletable)
		}
		reason = strings.TrimSpace(reason)
		if reason == "" {
			return result, fmt.Errorf(errIntentCtrlReasonRequired)
		}
		if node.State == "running" {
			if err := s.engine.ControlWork(ctx, iid, "cancel"); err != nil {
				return result, err
			}
		}

		summary := intentSummaryOf(node)
		if mode == "hard" {
			cleanup, err := t.Store.CancelIntent(iid)
			if err != nil {
				return result, err
			}
			s.cancelWorkerSide(t.ID, t.ExpID, iid)
			t.NotifyCancelled(iid, summary, reason)
			result.Deleted = &cleanup
			result.State = ""
		} else {
			if _, err := t.Store.SoftDeleteIntent(iid, reason); err != nil {
				return result, err
			}
			s.cancelWorkerSide(t.ID, t.ExpID, iid)
			t.NotifyCancelled(iid, summary, reason)
			result.State = db.StateIntentDeleted
		}

	default:
		return result, fmt.Errorf("action must be pause|resume|cancel")
	}
	return result, nil
}

func (s *Server) controlTasksBatch(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
	var request struct {
		TaskIDs []string `json:"task_ids"`
		Action  string   `json:"action"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeErr(w, http.StatusBadRequest, "bad json: "+err.Error())
		return
	}
	if request.Action != "pause" && request.Action != "resume" {
		writeErr(w, http.StatusBadRequest, "action must be pause|resume")
		return
	}
	taskIDs := normalizeBatchTaskIDs(request.TaskIDs)
	if len(taskIDs) == 0 || len(taskIDs) > maxBatchControlIDs {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf(errTaskCtrlBatchSizeFmt, maxBatchControlIDs))
		return
	}

	items := make([]batchControlItem, 0, len(taskIDs))
	for _, parsed := range taskIDs {
		item := batchControlItem{ID: parsed.id}
		if !parsed.valid {
			item.Error = "bad task id"
			items = append(items, item)
			continue
		}
		task, ok := s.m.Task(parsed.id)
		if !ok {
			item.Error = "task not found"
			items = append(items, item)
			continue
		}
		result, err := s.applyTaskControl(task, request.Action)
		if err != nil {
			item.Error = err.Error()
		} else {
			item.OK, item.Status, item.Queued = true, result.Status, result.Queued
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}
