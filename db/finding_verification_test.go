// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"
)

// retestSnap builds a synthetic retained snapshot. Hash bytes are opaque here;
// evidence-layer tests validate real CAS bytes.
func retestSnap(t *testing.T, source string, capturedAt int64, status int) TrafficEvidenceSnapshot {
	t.Helper()
	s := TrafficEvidenceSnapshot{
		SourceTrafficID: source, CapturedAt: capturedAt, URL: "https://retest.local/item",
		Method: "POST", Status: status, ContentType: "text/plain",
		ReqHead: "POST /item HTTP/1.1\n", RespHead: "HTTP 200\n",
		ReqHash: strings.Repeat("a", 64), RespHash: strings.Repeat("b", 64),
		ReqLen: 4, RespLen: 5,
	}.Normalize()
	s.ID = TrafficSnapshotID(s)
	return s
}

func retestRef(t *testing.T, taskID, retestID int64, source string, capturedAt int64, status int, assertions RetestAssertions) RetestEvidenceRef {
	t.Helper()
	return RetestEvidenceRef{
		TrafficID: source, Snapshot: retestSnap(t, source, capturedAt, status), Role: "",
		Assertions: assertions, Passed: true, TaskID: taskID, RetestID: retestID,
		CapturedAt: time.Unix(capturedAt, 0),
	}
}

// recordRetest stages a result with deterministic synthetic refs so identical
// calls replay byte-for-semantics, matching real gateway captures.
func recordRetest(t *testing.T, d *DB, ctx context.Context, convID int64, verdict, summary, evidence string) error {
	t.Helper()
	in := FindingRetestResult{Verdict: verdict, Summary: summary, Evidence: evidence}
	retestID, taskID := int64(1), int64(1)
	base := time.Now()
	if convID != 0 {
		retest, err := d.FindingRetestForConversation(ctx, convID)
		if err != nil {
			return err
		}
		if retest == nil {
			return fmt.Errorf("conversation %d has no retest", convID)
		}
		finding, err := d.GetFinding(retest.FindingID)
		if err != nil {
			return err
		}
		if finding == nil {
			return fmt.Errorf("retest %d references missing finding %d", retest.ID, retest.FindingID)
		}
		retestID = retest.ID
		taskID = 0
		if finding.TaskID != nil {
			taskID = *finding.TaskID
		}
		// A pending retest has no started_at yet; CreatedAt keeps the synthetic
		// refs deterministic until Start supplies the real freshness bound.
		base = retest.CreatedAt
		if retest.StartedAt != nil {
			base = *retest.StartedAt
		}
	}
	if verdict == "reproduced" || verdict == "fixed" {
		in.Proof = append(in.Proof, retestRef(t, taskID, retestID, "proof-"+sourceKey(retestID),
			base.Unix()+1, 500, RetestAssertions{
				Status: []int{500}, StatusNot: []int{200}, BodyContains: []string{"error"},
			}))
		in.Baseline = append(in.Baseline, retestRef(t, taskID, retestID, "baseline-"+sourceKey(retestID),
			base.Unix()+2, 200, RetestAssertions{Status: []int{200}, BodyContains: []string{"ok"}}))
	}
	return d.RecordFindingRetestResult(ctx, convID, in)
}

func sourceKey(id int64) string {
	return strconv.FormatInt(id, 10)
}
