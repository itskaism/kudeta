// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
)

func retestFixture(t *testing.T) (*DB, int64) {
	t.Helper()
	d, findingID, _ := retestFixtureTask(t)
	return d, findingID
}

func retestFixtureTask(t *testing.T) (*DB, int64, int64) {
	t.Helper()
	d := openFindingsDB(t)
	task, err := d.CreateTask("retest evidence", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	findingID, err := d.AddFinding(task.ID, 0, "retest", "test vulnerability", SeverityHigh,
		"original summary", "original evidence", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM conversations WHERE id IN
(SELECT conversation_id FROM finding_retests WHERE finding_id=$1)`, findingID)
		_, _ = d.DeleteFinding(findingID)
		_ = d.DeleteTask(task.ID)
		d.Close()
	})
	return d, findingID, task.ID
}

func TestRetestDedupSnapshotAndHistory(t *testing.T) {
	d, findingID := retestFixture(t)

	var wg sync.WaitGroup
	var mu sync.Mutex
	created := 0
	ids := make([]int64, 0, 8)
	for range 8 {
		wg.Go(func() {
			r, c, isNew, err := d.CreateFindingRetest(t.Context(), findingID, "  fixed in v2  ")
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			ids = append(ids, r.ID)
			if isNew {
				created++
				if c == nil {
					t.Error("created without conversation")
				}
			}
		})
	}
	wg.Wait()
	if created != 1 || len(ids) != 8 {
		t.Fatalf("created=%d ids=%v", created, ids)
	}
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("duplicate active retests: %v", ids)
		}
	}
	history, err := d.ListFindingRetests(findingID)
	if err != nil || len(history) != 1 {
		t.Fatalf("history=%v err=%v", history, err)
	}
	if history[0].Snapshot != nil {
		t.Fatal("history leaked the snapshot")
	}
	if history[0].Notes != "fixed in v2" {
		t.Fatalf("notes not trimmed: %q", history[0].Notes)
	}
	full, err := d.FindingRetestForConversation(t.Context(), *history[0].ConversationID)
	if err != nil || full == nil || !strings.Contains(string(full.Snapshot), "original evidence") {
		t.Fatalf("snapshot=%+v err=%v", full, err)
	}
	var messages int
	if err := d.QueryRow(`SELECT count(*) FROM conversation_activities
WHERE conversation_id=$1 AND kind='user'`, *history[0].ConversationID).Scan(&messages); err != nil || messages != 1 {
		t.Fatalf("messages=%d err=%v", messages, err)
	}
	if _, err := d.Exec(`UPDATE findings SET evidence='changed' WHERE id=$1`, findingID); err != nil {
		t.Fatal(err)
	}
	again, err := d.FindingRetestForConversation(t.Context(), *history[0].ConversationID)
	if err != nil || again == nil {
		t.Fatalf("reload snapshot: %+v %v", again, err)
	}
	if strings.Contains(string(again.Snapshot), "changed") {
		t.Fatal("snapshot is not immutable")
	}
}

func TestRetestVerdictAndFinishRules(t *testing.T) {
	d, findingID := retestFixture(t)
	ctx := t.Context()
	r, conv, created, err := d.CreateFindingRetest(ctx, findingID, "verify")
	if err != nil || !created {
		t.Fatalf("create: %v", err)
	}
	if err := recordRetest(t, d, ctx, conv.ID, "fixed", "summary", "proof"); !errors.Is(err, ErrRetestNotRunning) {
		t.Fatalf("pending accepted a result: %v", err)
	}
	if ok, err := d.StartFindingRetest(ctx, r.ID); err != nil || !ok {
		t.Fatalf("start: %v", err)
	}
	if ok, err := d.StartFindingRetest(ctx, r.ID); err != nil || ok {
		t.Fatalf("second start: %v", err)
	}
	if err := recordRetest(t, d, ctx, 0, "fixed", "s", "p"); !errors.Is(err, ErrRetestNotRunning) {
		t.Fatalf("unknown conversation: %v", err)
	}
	for range 2 {
		if err := recordRetest(t, d, ctx, conv.ID, "fixed", "checks pass", "control works"); err != nil {
			t.Fatalf("identical replay: %v", err)
		}
	}
	if err := recordRetest(t, d, ctx, conv.ID, "reproduced", "other", "p"); !errors.Is(err, ErrRetestNotRunning) {
		t.Fatalf("different verdict: %v", err)
	}
	if err := d.FinishFindingRetest(r.ID, "bogus", ""); err == nil {
		t.Fatal("bad terminal accepted")
	}
	if err := d.FinishFindingRetest(r.ID, "completed", ""); err != nil {
		t.Fatal(err)
	}
	if err := recordRetest(t, d, ctx, conv.ID, "fixed", "s", "p"); !errors.Is(err, ErrRetestNotRunning) {
		t.Fatalf("sealed result accepted: %v", err)
	}
	f, err := d.GetFinding(findingID)
	if err != nil || f.Status != FindingPending || f.VerificationState != VerificationFixed || f.Evidence != "original evidence" {
		t.Fatalf("triage preserved/machine verified: %+v %v", f, err)
	}
	if err := d.FinishFindingRetest(r.ID, "completed", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetFindingStatus(findingID, FindingIgnored); err != nil {
		t.Fatal(err)
	}
	if err := d.FinishFindingRetest(r.ID, "completed", ""); err != nil {
		t.Fatal(err)
	}
	f, err = d.GetFinding(findingID)
	if err != nil || f == nil || f.Status != FindingIgnored {
		t.Fatalf("replay overrode triage: %+v %v", f, err)
	}
}

func TestRetestConclusionMatrix(t *testing.T) {
	for _, tc := range []struct{ verdict, terminal, want string }{
		{"fixed", "completed", FindingInProgress},
		{"fixed", "failed", FindingInProgress},
		{"fixed", "stopped", FindingInProgress},
		{"reproduced", "completed", FindingInProgress},
		{"inconclusive", "completed", FindingInProgress},
		{"", "completed", FindingInProgress},
	} {
		t.Run(tc.verdict+"/"+tc.terminal, func(t *testing.T) {
			d, findingID := retestFixture(t)
			if _, err := d.SetFindingStatus(findingID, FindingInProgress); err != nil {
				t.Fatal(err)
			}
			r, conv, _, err := d.CreateFindingRetest(t.Context(), findingID, "matrix")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := d.StartFindingRetest(t.Context(), r.ID); err != nil {
				t.Fatal(err)
			}
			if tc.verdict != "" {
				if err := recordRetest(t, d, t.Context(), conv.ID, tc.verdict, "summary", "proof"); err != nil {
					t.Fatal(err)
				}
			}
			if f, err := d.GetFinding(findingID); err != nil || f == nil || f.Status != FindingInProgress {
				t.Fatalf("staged verdict changed triage: %+v %v", f, err)
			}
			if err := d.FinishFindingRetest(r.ID, tc.terminal, "reason"); err != nil {
				t.Fatal(err)
			}
			f, err := d.GetFinding(findingID)
			if err != nil || f.Status != tc.want || f.Evidence != "original evidence" {
				t.Fatalf("finding=%+v err=%v want=%s", f, err, tc.want)
			}
			if tc.terminal == "stopped" {
				var reason string
				if err := d.QueryRow(`SELECT error FROM finding_retests WHERE id=$1`, r.ID).Scan(&reason); err != nil || reason != "reason" {
					t.Fatalf("reason=%q err=%v", reason, err)
				}
			}
		})
	}
}

func TestRetestDeletionRecoveryAndActiveList(t *testing.T) {
	d, findingID := retestFixture(t)
	r, conv, _, err := d.CreateFindingRetest(t.Context(), findingID, "delete")
	if err != nil {
		t.Fatal(err)
	}
	active, err := d.ListActiveFindingRetests(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range active {
		if item.ID == r.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("active list missing %d: %+v", r.ID, active)
	}
	if err := d.FailPendingRetestForConversation(conv.ID, "runner failed"); err != nil {
		t.Fatal(err)
	}
	history, _ := d.ListFindingRetests(findingID)
	if len(history) != 1 || history[0].Status != "failed" || history[0].Error != "runner failed" || history[0].FinishedAt == nil {
		t.Fatalf("failed seal: %+v", history)
	}
	active, _ = d.ListActiveFindingRetests(t.Context())
	for _, item := range active {
		if item.ID == r.ID {
			t.Fatalf("failed retest still active: %+v", item)
		}
	}

	next, conv2, created, err := d.CreateFindingRetest(t.Context(), findingID, "restart")
	if err != nil || !created {
		t.Fatalf("restart: %v", err)
	}
	if _, err := d.StartFindingRetest(t.Context(), next.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.RecoverFindingRetests(); err != nil {
		t.Fatal(err)
	}
	full, err := d.FindingRetestForConversation(t.Context(), conv2.ID)
	if err != nil || full == nil {
		t.Fatalf("recover load: %+v %v", full, err)
	}
	if full.Status != "stopped" || full.FinishedAt == nil || full.Error != retestServiceRestartReason {
		t.Fatalf("recover: %+v", full)
	}
	if err := d.FinishFindingRetest(next.ID, "completed", ""); err != nil {
		t.Fatal(err)
	}
	full, err = d.FindingRetestForConversation(t.Context(), conv2.ID)
	if err != nil || full == nil || full.Status != "stopped" {
		t.Fatalf("terminal replay overwrote the stop: %+v %v", full, err)
	}

	if err := d.DeleteConversation(conv.ID); err != nil {
		t.Fatal(err)
	}
	history, _ = d.ListFindingRetests(findingID)
	if len(history) != 2 || history[1].ID != r.ID || history[1].ConversationID != nil {
		t.Fatalf("delete released the conversation: %+v", history)
	}
	if _, err := d.DeleteFinding(findingID); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := d.QueryRow(`SELECT count(*) FROM finding_retests WHERE id IN ($1,$2)`, r.ID, next.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("cascade: %d %v", count, err)
	}
	_ = d.DeleteConversation(conv2.ID)
}

func TestRetestValidation(t *testing.T) {
	d, findingID := retestFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, _, err := d.CreateFindingRetest(ctx, findingID, ""); err == nil {
		t.Fatal("cancelled creation succeeded")
	}
	for _, args := range [][3]string{
		{"unknown", "summary", "proof"},
		{"fixed", "  ", "proof"},
		{"fixed", "summary", ""},
		{"fixed", strings.Repeat("x", 16001), "proof"},
		{"fixed", "summary", strings.Repeat("x", 128001)},
	} {
		if err := recordRetest(t, d, t.Context(), 0, args[0], args[1], args[2]); err == nil {
			t.Fatalf("invalid result accepted: %v", args)
		}
	}
	r, conv, _, err := d.CreateFindingRetest(t.Context(), findingID, "snapshot")
	if err != nil {
		t.Fatal(err)
	}
	full, err := d.FindingRetestForConversation(t.Context(), conv.ID)
	var snapshot map[string]json.RawMessage
	if err != nil || full == nil || json.Unmarshal(full.Snapshot, &snapshot) != nil || len(snapshot["finding"]) == 0 || len(snapshot["assets"]) == 0 {
		t.Fatalf("snapshot: %v %v", full, err)
	}
	if r.Notes != "snapshot" {
		t.Fatal("notes lost")
	}
	if digest := full.InitialMessage(); !strings.Contains(digest, "Additional notes") {
		t.Fatalf("initial message: %q", digest)
	}
	if _, err := d.DeleteFinding(findingID); err != nil {
		t.Fatal(err)
	}
	if err := d.FinishFindingRetest(r.ID, "completed", ""); err != nil {
		t.Fatalf("deleted finding must be a silent no-op: %v", err)
	}
}
