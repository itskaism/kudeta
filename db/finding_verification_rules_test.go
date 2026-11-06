// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func startedRetest(t *testing.T, d *DB, findingID int64) (*FindingRetest, *Conversation) {
	t.Helper()
	r, conv, _, err := d.CreateFindingRetest(t.Context(), findingID, "")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := d.StartFindingRetest(t.Context(), r.ID); err != nil || !ok {
		t.Fatalf("start: %v %v", ok, err)
	}
	// The creation row is still pending in memory; reload the committed run
	// state so StartedAt is the durable freshness bound the tests advance from.
	started, err := d.GetFindingRetest(r.ID)
	if err != nil || started == nil || started.StartedAt == nil {
		t.Fatalf("reload started retest: %+v %v", started, err)
	}
	return started, conv
}

func requireVerificationReceipt(t *testing.T, raw []byte, wantValid bool) {
	t.Helper()
	var receipt struct {
		Valid *bool `json:"valid"`
	}
	if err := json.Unmarshal(raw, &receipt); err != nil || receipt.Valid == nil || *receipt.Valid != wantValid {
		t.Fatalf("receipt valid must be %t: %s (decode error=%v)", wantValid, raw, err)
	}
}

func TestRetestEvidenceBars(t *testing.T) {
	d, findingID, taskID := retestFixtureTask(t)
	r, conv := startedRetest(t, d, findingID)
	started := r.StartedAt.Unix()

	proof := retestRef(t, taskID, r.ID, "proof-1", started+1, 500,
		RetestAssertions{Status: []int{500}, StatusNot: []int{200}})
	baseline := retestRef(t, taskID, r.ID, "base-1", started+2, 200,
		RetestAssertions{Status: []int{200}})

	// fixed needs a baseline.
	if err := d.RecordFindingRetestResult(t.Context(), conv.ID, FindingRetestResult{
		Verdict: "fixed", Summary: "s", Evidence: "e", Proof: []RetestEvidenceRef{proof},
	}); err == nil {
		t.Fatalf("missing baseline accepted: %v", err)
	}
	// fixed needs a negative assertion.
	noNegative := proof
	noNegative.Assertions = RetestAssertions{Status: []int{500}}
	if err := d.RecordFindingRetestResult(t.Context(), conv.ID, FindingRetestResult{
		Verdict: "fixed", Summary: "s", Evidence: "e", Proof: []RetestEvidenceRef{noNegative},
		Baseline: []RetestEvidenceRef{baseline},
	}); err == nil {
		t.Fatalf("no negative accepted: %v", err)
	}
	// fixed needs endpoint comparability.
	otherURL := proof
	otherURL.Snapshot = retestSnap(t, "other", started+3, 500)
	otherURL.TrafficID = "other"
	otherURL.Snapshot.URL = "https://retest.local/other"
	otherURL.Snapshot.ID = TrafficSnapshotID(otherURL.Snapshot)
	if err := d.RecordFindingRetestResult(t.Context(), conv.ID, FindingRetestResult{
		Verdict: "fixed", Summary: "s", Evidence: "e", Proof: []RetestEvidenceRef{otherURL},
		Baseline: []RetestEvidenceRef{baseline},
	}); err == nil {
		t.Fatalf("unrelated endpoint accepted: %v", err)
	}
	// Valid fixed passes and replay is identical.
	in := FindingRetestResult{Verdict: "fixed", Summary: "s", Evidence: "e",
		Proof: []RetestEvidenceRef{proof}, Baseline: []RetestEvidenceRef{baseline}}
	if err := d.RecordFindingRetestResult(t.Context(), conv.ID, in); err != nil {
		t.Fatalf("valid fixed: %v", err)
	}
	staged, err := d.GetFinding(findingID)
	if err != nil || staged == nil || staged.VerificationState != VerificationRetesting || staged.VerifiedAt != nil {
		t.Fatalf("staged receipt must be not-final: %+v", staged)
	}
	requireVerificationReceipt(t, staged.VerificationReceipt, false)
	if err := d.RecordFindingRetestResult(t.Context(), conv.ID, in); err != nil {
		t.Fatalf("identical replay: %v", err)
	}
	if err := d.FinishFindingRetest(r.ID, "completed", ""); err != nil {
		t.Fatal(err)
	}
	f, err := d.GetFinding(findingID)
	if err != nil || f == nil || f.Status != FindingPending || f.VerificationState != VerificationFixed || f.VerifiedAt == nil {
		t.Fatalf("fixed verification without triage overwrite: %+v %v", f, err)
	}
	requireVerificationReceipt(t, f.VerificationReceipt, true)
	if f.EvidenceVersion == 0 {
		t.Fatal("retest proof did not bump the evidence version")
	}
}

func TestRetestEvidenceProvenance(t *testing.T) {
	d, findingID, taskID := retestFixtureTask(t)
	r, conv := startedRetest(t, d, findingID)
	started := r.StartedAt.Unix()

	good := retestRef(t, taskID, r.ID, "proof-1", started+1, 500,
		RetestAssertions{StatusNot: []int{200}, BodyContains: []string{"error"}})
	reproBase := retestRef(t, taskID, r.ID, "base-r", started+2, 200, RetestAssertions{Status: []int{200}})
	crossTask := good
	crossTask.TaskID = taskID + 1
	if err := d.RecordFindingRetestResult(t.Context(), conv.ID, FindingRetestResult{
		Verdict: "reproduced", Summary: "s", Evidence: "e",
		Proof: []RetestEvidenceRef{crossTask}, Baseline: []RetestEvidenceRef{reproBase},
	}); err == nil {
		t.Fatalf("cross-task accepted: %v", err)
	}
	stale := good
	stale.CapturedAt = time.Unix(started-30, 0)
	if err := d.RecordFindingRetestResult(t.Context(), conv.ID, FindingRetestResult{
		Verdict: "reproduced", Summary: "s", Evidence: "e",
		Proof: []RetestEvidenceRef{stale}, Baseline: []RetestEvidenceRef{reproBase},
	}); err == nil {
		t.Fatalf("stale accepted: %v", err)
	}
	failedAssertion := good
	failedAssertion.Passed = false
	if err := d.RecordFindingRetestResult(t.Context(), conv.ID, FindingRetestResult{
		Verdict: "reproduced", Summary: "s", Evidence: "e",
		Proof: []RetestEvidenceRef{failedAssertion}, Baseline: []RetestEvidenceRef{reproBase},
	}); err == nil {
		t.Fatalf("failed assertion accepted: %v", err)
	}
	truncated := good
	truncated.ResponseTruncated = true
	truncated.Assertions = RetestAssertions{BodyNotContains: []string{"error"}}
	if err := d.RecordFindingRetestResult(t.Context(), conv.ID, FindingRetestResult{
		Verdict: "reproduced", Summary: "s", Evidence: "e",
		Proof: []RetestEvidenceRef{truncated}, Baseline: []RetestEvidenceRef{reproBase},
	}); err == nil {
		t.Fatalf("negative assertion on truncated capture accepted: %v", err)
	}
	tampered := good
	tampered.Snapshot.ID = strings.Repeat("0", 64)
	if err := d.RecordFindingRetestResult(t.Context(), conv.ID, FindingRetestResult{
		Verdict: "reproduced", Summary: "s", Evidence: "e",
		Proof: []RetestEvidenceRef{tampered}, Baseline: []RetestEvidenceRef{reproBase},
	}); err == nil {
		t.Fatalf("tampered snapshot accepted: %v", err)
	}
	// The same healthy capture cannot be both proof and baseline.
	same := retestRef(t, taskID, r.ID, "same", started+3, 200,
		RetestAssertions{StatusNot: []int{500}})
	if err := d.RecordFindingRetestResult(t.Context(), conv.ID, FindingRetestResult{
		Verdict: "fixed", Summary: "s", Evidence: "e",
		Proof: []RetestEvidenceRef{same}, Baseline: []RetestEvidenceRef{same},
	}); err == nil {
		t.Fatalf("reused ref accepted: %v", err)
	}
	// Reproduced needs proof.
	if err := d.RecordFindingRetestResult(t.Context(), conv.ID, FindingRetestResult{
		Verdict: "reproduced", Summary: "s", Evidence: "e",
	}); err == nil {
		t.Fatalf("prose-only reproduced accepted: %v", err)
	}
	if err := d.RecordFindingRetestResult(t.Context(), conv.ID, FindingRetestResult{
		Verdict: "reproduced", Summary: "s", Evidence: "e", Proof: []RetestEvidenceRef{good},
	}); err == nil {
		t.Fatalf("reproduced without baseline accepted: %v", err)
	}
	otherPath := retestRef(t, taskID, r.ID, "base-other", started+4, 200, RetestAssertions{Status: []int{200}})
	otherPath.Snapshot.URL = "https://retest.local/health"
	otherPath.Snapshot.ID = TrafficSnapshotID(otherPath.Snapshot)
	if err := d.RecordFindingRetestResult(t.Context(), conv.ID, FindingRetestResult{
		Verdict: "reproduced", Summary: "s", Evidence: "e",
		Proof: []RetestEvidenceRef{good}, Baseline: []RetestEvidenceRef{otherPath},
	}); err == nil {
		t.Fatalf("reproduced accepted an unrelated baseline: %v", err)
	}
	if err := d.RecordFindingRetestResult(t.Context(), conv.ID, FindingRetestResult{
		Verdict: "reproduced", Summary: "s", Evidence: "e",
		Proof: []RetestEvidenceRef{good}, Baseline: []RetestEvidenceRef{reproBase},
	}); err != nil {
		t.Fatalf("valid reproduced: %v", err)
	}
	if err := d.FinishFindingRetest(r.ID, "completed", ""); err != nil {
		t.Fatal(err)
	}
	f, err := d.GetFinding(findingID)
	if err != nil || f == nil || f.VerificationState != VerificationReproduced || f.Status != FindingPending {
		t.Fatalf("reproduced should confirm machine state but keep triage: %+v", f)
	}
	if f.VerificationRetestID == nil || *f.VerificationRetestID != r.ID {
		t.Fatalf("retest binding missing: %+v", f)
	}
}

func TestRetestNonPromotion(t *testing.T) {
	for _, tc := range []struct {
		name     string
		verdict  string
		terminal string
		want     string
	}{
		{"inconclusive", "inconclusive", "completed", VerificationInconclusive},
		{"no-verdict", "", "completed", VerificationFailed},
		{"failed", "", "failed", VerificationFailed},
		{"fixed-then-stopped", "fixed", "stopped", VerificationFailed},
		{"reproduced-then-failed", "reproduced", "failed", VerificationFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, findingID := retestFixture(t)
			r, conv := startedRetest(t, d, findingID)
			switch tc.verdict {
			case "fixed":
				if err := recordRetest(t, d, t.Context(), conv.ID, "fixed", "s", "e"); err != nil {
					t.Fatal(err)
				}
			case "reproduced":
				if err := recordRetest(t, d, t.Context(), conv.ID, "reproduced", "s", "e"); err != nil {
					t.Fatal(err)
				}
			case "inconclusive":
				if err := d.RecordFindingRetestResult(t.Context(), conv.ID, FindingRetestResult{
					Verdict: "inconclusive", Summary: "s", Evidence: "e",
				}); err != nil {
					t.Fatal(err)
				}
			}
			if err := d.FinishFindingRetest(r.ID, tc.terminal, ""); err != nil {
				t.Fatal(err)
			}
			f, err := d.GetFinding(findingID)
			if err != nil || f == nil || f.VerificationState != tc.want || f.Status != FindingPending || f.VerifiedAt != nil {
				t.Fatalf("finding=%+v want state=%s pending/unverified", f, tc.want)
			}
		})
	}
}

func TestFindingVerificationDefaults(t *testing.T) {
	d, findingID, _ := retestFixtureTask(t)
	f, err := d.GetFinding(findingID)
	if err != nil || f == nil || f.VerificationState != VerificationCandidate {
		t.Fatalf("new finding must be candidate: %+v %v", f, err)
	}
	if _, err := d.Exec(`UPDATE findings SET verification_state='legacy' WHERE id=$1`, findingID); err != nil {
		t.Fatal(err)
	}
	f, err = d.GetFinding(findingID)
	if err != nil || f == nil || f.VerificationState != VerificationLegacy {
		t.Fatalf("legacy row relabelled: %+v %v", f, err)
	}
}

func TestAutoRetestDedupAndQueue(t *testing.T) {
	d, findingID, _ := retestFixtureTask(t)
	var first *FindingRetest
	for range 5 {
		r, _, created, err := d.CreateAutoFindingRetest(t.Context(), findingID)
		if err != nil {
			t.Fatal(err)
		}
		if created && first != nil {
			t.Fatal("duplicate automatic retest created")
		}
		if created {
			first = r
		}
	}
	rows, err := d.ListFindingRetests(findingID)
	if err != nil || len(rows) != 1 || rows[0].Origin != "auto" {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
	pending, err := d.ListPendingAutoRetests(t.Context(), 10)
	if err != nil || len(pending) != 1 || pending[0].ID != first.ID {
		t.Fatalf("pending=%+v err=%v", pending, err)
	}
	if _, err := d.StartFindingRetest(t.Context(), first.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := d.CountRunningAutoRetests(t.Context()); err != nil || n != 1 {
		t.Fatalf("running=%d err=%v", n, err)
	}
	if err := d.RecoverFindingRetests(); err != nil {
		t.Fatal(err)
	}
	f, err := d.GetFinding(findingID)
	if err != nil || f == nil || f.VerificationState != VerificationFailed {
		t.Fatalf("restart recovery should fail the run: %+v %v", f, err)
	}
}

var _ = errors.Is

func TestRetestDedupeReturnsConversation(t *testing.T) {
	d, findingID := retestFixture(t)
	_, first, created, err := d.CreateFindingRetest(t.Context(), findingID, "")
	if err != nil || !created || first == nil {
		t.Fatalf("create: %v %v", first, err)
	}
	_, again, created, err := d.CreateFindingRetest(t.Context(), findingID, "")
	if err != nil || created || again == nil || again.ID != first.ID {
		t.Fatalf("rejoin must resolve the stored conversation: %+v created=%v err=%v", again, created, err)
	}
}

func TestClaimAutoCapAndPendingSurvivesRecover(t *testing.T) {
	d, findingID, taskID := retestFixtureTask(t)
	ids := []int64{findingID}
	for range 2 {
		id, err := d.AddFinding(taskID, 0, "retest", "queued", SeverityLow, "s", "e", "w", nil)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		t.Cleanup(func() { _, _ = d.DeleteFinding(id) })
	}
	for _, id := range ids {
		if _, _, _, err := d.CreateAutoFindingRetest(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	first, err := d.ClaimPendingAutoRetest(t.Context(), 2)
	if err != nil || first == nil {
		t.Fatalf("first claim: %+v %v", first, err)
	}
	second, err := d.ClaimPendingAutoRetest(t.Context(), 2)
	if err != nil || second == nil {
		t.Fatalf("second claim: %+v %v", second, err)
	}
	if third, err := d.ClaimPendingAutoRetest(t.Context(), 2); err != nil || third != nil {
		t.Fatalf("cap exceeded: %+v %v", third, err)
	}
	if err := d.RecoverFindingRetests(); err != nil {
		t.Fatal(err)
	}
	pending, err := d.ListPendingAutoRetests(t.Context(), 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("pending should survive restart: %+v %v", pending, err)
	}
}

func TestDeletingRunningRetestConversationInvalidatesFinding(t *testing.T) {
	d, findingID := retestFixture(t)
	r, conv := startedRetest(t, d, findingID)
	if err := recordRetest(t, d, t.Context(), conv.ID, "reproduced", "s", "e"); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteConversation(conv.ID); err != nil {
		t.Fatal(err)
	}
	f, err := d.GetFinding(findingID)
	if err != nil || f == nil || f.VerificationState != VerificationFailed || f.VerifiedAt != nil {
		t.Fatalf("finding not invalidated: %+v %v", f, err)
	}
	requireVerificationReceipt(t, f.VerificationReceipt, false)
	var status string
	if err := d.QueryRow(`SELECT status FROM finding_retests WHERE id=$1`, r.ID).Scan(&status); err != nil || status != "stopped" {
		t.Fatalf("retest status=%q err=%v", status, err)
	}
}

// A terminal seal must invalidate the staged receipt on the retest and the
// finding, and the terminal row must stay put on any later replay.
func TestRetestTerminalSealInvalidatesReceipt(t *testing.T) {
	for _, tc := range []struct {
		name     string
		terminal string
		failConv bool
		recover  bool
	}{
		{"stopped", "stopped", false, false},
		{"failed-via-conversation", "failed", true, false},
		{"recovered", "stopped", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, findingID := retestFixture(t)
			r, conv := startedRetest(t, d, findingID)
			if err := recordRetest(t, d, t.Context(), conv.ID, "reproduced", "s", "e"); err != nil {
				t.Fatal(err)
			}
			staged, err := d.GetFinding(findingID)
			if err != nil || staged == nil || staged.VerifiedAt != nil {
				t.Fatalf("staged receipt must be provisional: %+v %v", staged, err)
			}
			requireVerificationReceipt(t, staged.VerificationReceipt, false)
			switch {
			case tc.failConv:
				if err := d.FailPendingRetestForConversation(conv.ID, "runner failed"); err != nil {
					t.Fatal(err)
				}
			case tc.recover:
				if err := d.RecoverFindingRetests(); err != nil {
					t.Fatal(err)
				}
			default:
				if err := d.StopPendingRetestForConversation(conv.ID, "user stopped"); err != nil {
					t.Fatal(err)
				}
			}
			sealed, err := d.GetFindingRetest(r.ID)
			if err != nil || sealed == nil {
				t.Fatalf("sealed retest: %+v %v", sealed, err)
			}
			if sealed.Status != tc.terminal || sealed.FinishedAt == nil || sealed.Error == "" || sealed.Verdict != "reproduced" {
				t.Fatalf("terminal seal: %+v", sealed)
			}
			var receipt struct {
				Valid  *bool  `json:"valid"`
				Reason string `json:"reason"`
			}
			if err := json.Unmarshal(sealed.Receipt, &receipt); err != nil || receipt.Valid == nil || *receipt.Valid || receipt.Reason == "" {
				t.Fatalf("retest receipt not invalidated: %s", sealed.Receipt)
			}
			f, err := d.GetFinding(findingID)
			if err != nil || f == nil || f.VerificationState != VerificationFailed || f.VerifiedAt != nil || f.Status != FindingPending {
				t.Fatalf("finding not invalidated or triage changed: %+v %v", f, err)
			}
			requireVerificationReceipt(t, f.VerificationReceipt, false)
			// A terminal row rejects a later completion replay unchanged.
			before := append([]byte(nil), sealed.Receipt...)
			if err := d.FinishFindingRetest(r.ID, "completed", ""); err != nil {
				t.Fatal(err)
			}
			if ok, err := d.StartFindingRetest(t.Context(), r.ID); err != nil || ok {
				t.Fatalf("terminal restart: %v %v", ok, err)
			}
			after, err := d.GetFindingRetest(r.ID)
			if err != nil || after == nil || after.Status != tc.terminal || !bytes.Equal(before, after.Receipt) {
				t.Fatalf("terminal overwritten: %+v %v", after, err)
			}
		})
	}
}

func TestClaimPendingAutoRetestNullAndStartedAt(t *testing.T) {
	d, findingID, taskID := retestFixtureTask(t)
	if r, err := d.ClaimPendingAutoRetest(t.Context(), 0); err != nil || r != nil {
		t.Fatalf("no-limit claim: %+v %v", r, err)
	}
	if r, err := d.ClaimPendingAutoRetest(t.Context(), 2); err != nil || r != nil {
		t.Fatalf("empty claim: %+v %v", r, err)
	}
	if _, _, _, err := d.CreateFindingRetest(t.Context(), findingID, ""); err != nil {
		t.Fatal(err)
	}
	if r, err := d.ClaimPendingAutoRetest(t.Context(), 2); err != nil || r != nil {
		t.Fatalf("manual retest claimed: %+v %v", r, err)
	}
	other, err := d.AddFinding(taskID, 0, "retest", "auto queued", SeverityLow, "s", "e", "w", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DeleteFinding(other) })
	if _, _, _, err := d.CreateAutoFindingRetest(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	claimed, err := d.ClaimPendingAutoRetest(t.Context(), 1)
	if err != nil || claimed == nil || claimed.Status != "running" || claimed.StartedAt == nil {
		t.Fatalf("claim contract: %+v %v", claimed, err)
	}
	if again, err := d.ClaimPendingAutoRetest(t.Context(), 1); err != nil || again != nil {
		t.Fatalf("cap after claim: %+v %v", again, err)
	}
}

// A stop that lands before the runner's start claim seals the pending row, and
// the late claimant must not flip it back to running.
func TestStopPendingRetestBeforeStart(t *testing.T) {
	d, findingID := retestFixture(t)
	r, conv, _, err := d.CreateFindingRetest(t.Context(), findingID, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.StopPendingRetestForConversation(conv.ID, "user stopped"); err != nil {
		t.Fatal(err)
	}
	if ok, err := d.StartFindingRetest(t.Context(), r.ID); err != nil || ok {
		t.Fatalf("late start: %v %v", ok, err)
	}
	sealed, err := d.GetFindingRetest(r.ID)
	if err != nil || sealed == nil || sealed.Status != "stopped" || sealed.StartedAt != nil {
		t.Fatalf("pending stop: %+v %v", sealed, err)
	}
	var receipt struct {
		Valid *bool `json:"valid"`
	}
	if err := json.Unmarshal(sealed.Receipt, &receipt); err != nil || receipt.Valid == nil || *receipt.Valid {
		t.Fatalf("receipt not invalidated: %s", sealed.Receipt)
	}
	if err := d.StopPendingRetestForConversation(conv.ID, "again"); err != nil {
		t.Fatalf("repeat stop: %v", err)
	}
}
