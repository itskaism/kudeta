// SPDX-License-Identifier: AGPL-3.0-or-later
package evidence

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/traffic"
)

// RetestRefInput is one model-selected traffic id plus the checks it must meet.
type RetestRefInput struct {
	TrafficID  string
	Assertions db.RetestAssertions
}

// RecordRetestResult validates fresh, attributed gateway captures against the
// retest's own run, copies them into the evidence CAS, evaluates every response
// assertion, and stages the result. Prose alone never reaches the database.
func (s *Store) RecordRetestResult(ctx context.Context, conversationID int64, verdict, summary, evidence string, proof, baseline []RetestRefInput) error {
	if s.Traffic == nil {
		return errors.New("traffic recording store unavailable")
	}
	retest, err := s.DB.FindingRetestForConversation(ctx, conversationID)
	if err != nil {
		return err
	}
	if retest == nil {
		return errors.New("the current session is not associated with a retest")
	}
	if retest.Status != "running" || retest.StartedAt == nil {
		return db.ErrRetestNotRunning
	}
	finding, err := s.DB.GetFinding(retest.FindingID)
	if err != nil {
		return err
	}
	if finding == nil {
		return db.ErrFindingNotFound
	}
	if (finding.TaskID == nil || *finding.TaskID <= 0) && verdict != "inconclusive" {
		return errors.New("retest evidence requires a finding with an owning task")
	}
	proofRefs, err := normalizeRetestRefs(proof, "proof")
	if err != nil {
		return err
	}
	baseRefs, err := normalizeRetestRefs(baseline, "baseline")
	if err != nil {
		return err
	}
	all := append(append([]RetestRefInput(nil), proofRefs...), baseRefs...)
	if verdict == "reproduced" || verdict == "fixed" {
		if len(proofRefs) == 0 {
			return errors.New("reproduced/fixed need at least one proof ref captured in this retest")
		}
	}
	if (verdict == "fixed" || verdict == "reproduced") && len(baseRefs) == 0 {
		return errors.New("reproduced/fixed need at least one distinct healthy baseline control captured in this retest")
	}
	for _, ref := range all {
		if err := ref.Assertions.Validate(); err != nil {
			return fmt.Errorf("%s: %w", ref.TrafficID, err)
		}
	}
	seen := map[string]bool{}
	for _, ref := range all {
		if seen[ref.TrafficID] {
			return fmt.Errorf("traffic %s is reused in both roles", ref.TrafficID)
		}
		seen[ref.TrafficID] = true
	}

	// Attribution comes from the gateway observer, never from the model.
	byID := map[string]RetestRefInput{}
	ids := make([]string, 0, len(all))
	for _, ref := range all {
		meta, err := s.Traffic.ObservedExchange(ctx, retest.ID, ref.TrafficID)
		if err != nil {
			return fmt.Errorf("traffic %s does not belong to the current retest: %w", ref.TrafficID, err)
		}
		if finding.TaskID == nil || meta.TaskID != *finding.TaskID {
			return fmt.Errorf("traffic %s belongs to task %d, not the finding's task %d", ref.TrafficID, meta.TaskID, *finding.TaskID)
		}
		if meta.CapturedAt.Unix() < retest.StartedAt.Unix() {
			return fmt.Errorf("traffic %s was captured before this retest started (stale)", ref.TrafficID)
		}
		byID[ref.TrafficID] = ref
		ids = append(ids, ref.TrafficID)
	}

	prepared := make(map[string]db.RetestEvidenceRef, len(ids))
	err = s.Traffic.ReadEvidence(ctx, ids, func(e traffic.EvidenceExchange) error {
		ref, ok := byID[e.ID]
		if !ok {
			return nil
		}
		reqBody, err := io.ReadAll(e.Request)
		if err != nil {
			return err
		}
		respBody, err := io.ReadAll(e.Response)
		if err != nil {
			return err
		}
		reqSum, respSum := sha256.Sum256(reqBody), sha256.Sum256(respBody)
		reqHash, respHash := hex.EncodeToString(reqSum[:]), hex.EncodeToString(respSum[:])
		meta, err := s.Traffic.ObservedExchange(ctx, retest.ID, e.ID)
		if err != nil {
			return err
		}
		if meta.ReqHash != "" && meta.ReqHash != reqHash {
			return fmt.Errorf("traffic %s request hash changed", e.ID)
		}
		if meta.RespHash != "" && meta.RespHash != respHash {
			return fmt.Errorf("traffic %s response hash changed", e.ID)
		}
		if meta.ReqLen != e.ReqLen || meta.RespLen != e.RespLen {
			return fmt.Errorf("traffic %s captured length changed", e.ID)
		}
		if meta.ResponseTruncated && ref.Assertions.UnsafeOnIncomplete() {
			return fmt.Errorf("traffic %s response capture is truncated; negative body/header assertions cannot be proven", e.ID)
		}
		storedReq, err := s.writeBody(bytes.NewReader(reqBody), int64(len(reqBody)), reqHash)
		if err != nil {
			return err
		}
		storedResp, err := s.writeBody(bytes.NewReader(respBody), int64(len(respBody)), respHash)
		if err != nil {
			return err
		}
		if err := checkAssertions(ref.Assertions, e.Status, e.RespHead, respBody); err != nil {
			return fmt.Errorf("traffic %s: %w", e.ID, err)
		}
		snapshot := db.TrafficEvidenceSnapshot{
			SourceTrafficID: e.ID, CapturedAt: meta.CapturedAt.Unix(), URL: e.URL,
			Method: e.Method, Status: e.Status, ContentType: e.ContentType,
			ReqHead: e.ReqHead, RespHead: e.RespHead,
			ReqHash: storedReq, RespHash: storedResp, ReqLen: int64(len(reqBody)), RespLen: int64(len(respBody)),
		}.Normalize()
		snapshot.ID = db.TrafficSnapshotID(snapshot)
		prepared[e.ID] = db.RetestEvidenceRef{
			TrafficID: e.ID, Snapshot: snapshot, Role: refRole(e.ID, proofRefs),
			Assertions: ref.Assertions, Passed: true,
			TaskID: meta.TaskID, RetestID: meta.RetestID, CapturedAt: meta.CapturedAt,
			ResponseTruncated: meta.ResponseTruncated,
		}
		return nil
	})
	if err != nil {
		return err
	}

	in := db.FindingRetestResult{Verdict: verdict, Summary: summary, Evidence: evidence}
	for _, ref := range proofRefs {
		item, ok := prepared[ref.TrafficID]
		if !ok {
			return fmt.Errorf("traffic %s could not be prepared", ref.TrafficID)
		}
		in.Proof = append(in.Proof, item)
	}
	for _, ref := range baseRefs {
		item, ok := prepared[ref.TrafficID]
		if !ok {
			return fmt.Errorf("traffic %s could not be prepared", ref.TrafficID)
		}
		in.Baseline = append(in.Baseline, item)
	}
	return s.DB.RecordFindingRetestResult(ctx, conversationID, in)
}

func refRole(id string, proof []RetestRefInput) string {
	for _, ref := range proof {
		if ref.TrafficID == id {
			return "proof"
		}
	}
	return "baseline"
}

func normalizeRetestRefs(in []RetestRefInput, role string) ([]RetestRefInput, error) {
	out := make([]RetestRefInput, 0, len(in))
	seen := map[string]bool{}
	for _, ref := range in {
		ref.TrafficID = strings.TrimSpace(ref.TrafficID)
		if ref.TrafficID == "" {
			return nil, fmt.Errorf("%s ref has an empty traffic_id", role)
		}
		ref.Assertions = ref.Assertions.Normalize()
		if seen[ref.TrafficID] {
			return nil, fmt.Errorf("%s list repeats traffic_id %s; keep one assertion set", role, ref.TrafficID)
		}
		seen[ref.TrafficID] = true
		out = append(out, ref)
	}
	return out, nil
}

func containsFold(haystack, needle string) bool {
	return strings.Contains(strings.ToLower(haystack), strings.ToLower(needle))
}

// checkAssertions is the whole supported boundary: status membership, header
// presence/value substrings and raw response-body substrings. Case-insensitive.
func checkAssertions(a db.RetestAssertions, status int, responseHead string, body []byte) error {
	if !a.Empty() {
		if len(a.Status) > 0 {
			found := false
			for _, code := range a.Status {
				if code == status {
					found = true
				}
			}
			if !found {
				return fmt.Errorf("status %d does not match %v", status, a.Status)
			}
		}
		for _, code := range a.StatusNot {
			if code == status {
				return fmt.Errorf("status %d is excluded by status_not", status)
			}
		}
	}
	if !utf8.Valid(body) && len(a.BodyNotContains) > 0 {
		return errors.New("response body is not valid UTF-8; negative body assertions fail closed")
	}
	lowerText := strings.ToLower(string(body))
	for _, needle := range a.BodyContains {
		if !strings.Contains(lowerText, strings.ToLower(needle)) {
			return fmt.Errorf("response body does not contain %q", needle)
		}
	}
	for _, needle := range a.BodyNotContains {
		if strings.Contains(lowerText, strings.ToLower(needle)) {
			return fmt.Errorf("response body still contains %q", needle)
		}
	}
	headers := parseResponseHead(responseHead)
	for _, h := range a.HeaderContains {
		if !headerMatch(headers, h) {
			return fmt.Errorf("response header %s does not contain %q", h.Name, h.Value)
		}
	}
	for _, h := range a.HeaderNotContains {
		if headerMatch(headers, h) {
			return fmt.Errorf("response header %s still contains %q", h.Name, h.Value)
		}
	}
	return nil
}

type headerPair struct{ name, value string }

func parseResponseHead(head string) []headerPair {
	var out []headerPair
	for _, line := range strings.Split(head, "\n") {
		if name, value, ok := strings.Cut(line, ":"); ok {
			out = append(out, headerPair{name: strings.TrimSpace(name), value: strings.TrimSpace(value)})
		}
	}
	return out
}

func headerMatch(headers []headerPair, want db.HeaderAssertion) bool {
	matched := false
	for _, h := range headers {
		if !strings.EqualFold(h.name, want.Name) {
			continue
		}
		if want.Value == "" || containsFold(h.value, want.Value) {
			matched = true
			break
		}
	}
	return matched
}

// retestStarted is exposed for callers that need to pre-filter captures.
func retestStarted(retest *db.FindingRetest) time.Time {
	if retest == nil || retest.StartedAt == nil {
		return time.Time{}
	}
	return *retest.StartedAt
}

var _ = bytes.MinRead
