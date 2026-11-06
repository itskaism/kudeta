// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Finding verification states are machine evidence state; findings.status stays
// the independent human triage decision.
const (
	VerificationLegacy       = "legacy"     // filed before machine verification existed
	VerificationCandidate    = "candidate"  // filed, not yet independently retested
	VerificationRetesting    = "retesting"  // a retest is running
	VerificationReproduced   = "reproduced" // fresh proof passed in this retest
	VerificationFixed        = "fixed"      // healthy control + negative repro passed
	VerificationInconclusive = "inconclusive"
	VerificationFailed       = "failed" // run failed/stopped or receipt invalid
)

// ValidVerificationState reports whether s is a verification state.
func ValidVerificationState(s string) bool {
	switch s {
	case VerificationLegacy, VerificationCandidate, VerificationRetesting,
		VerificationReproduced, VerificationFixed, VerificationInconclusive, VerificationFailed:
		return true
	}
	return false
}

// HeaderAssertion matches one response header. Name is case-insensitive and
// Value is a case-insensitive substring; an empty Value matches presence.
type HeaderAssertion struct {
	Name  string `json:"name"`
	Value string `json:"value,omitempty"`
}

// RetestAssertions is the complete machine-checkable assertion boundary. There
// is deliberately no regex, JSONPath, redirect-following, timing or semantic
// interpretation: a check either matches the captured response bytes/status or
// it does not.
type RetestAssertions struct {
	Status            []int             `json:"status,omitempty"`
	StatusNot         []int             `json:"status_not,omitempty"`
	BodyContains      []string          `json:"body_contains,omitempty"`
	BodyNotContains   []string          `json:"body_not_contains,omitempty"`
	HeaderContains    []HeaderAssertion `json:"header_contains,omitempty"`
	HeaderNotContains []HeaderAssertion `json:"header_not_contains,omitempty"`
}

// Empty reports whether no assertion was supplied.
func (a RetestAssertions) Empty() bool {
	return len(a.Status) == 0 && len(a.StatusNot) == 0 && len(a.BodyContains) == 0 &&
		len(a.BodyNotContains) == 0 && len(a.HeaderContains) == 0 && len(a.HeaderNotContains) == 0
}

// UnsafeOnIncomplete reports assertions that an absent marker could falsely
// satisfy when the captured response was cut short.
func (a RetestAssertions) UnsafeOnIncomplete() bool {
	return len(a.BodyNotContains) > 0 || len(a.HeaderNotContains) > 0
}

// HasNegative reports whether the assertions include a negative check, required
// to call a control a negative reproducer.
func (a RetestAssertions) HasNegative() bool {
	return len(a.StatusNot) > 0 || len(a.BodyNotContains) > 0 || len(a.HeaderNotContains) > 0
}

// Normalize trims values and drops empty needles.
func (a RetestAssertions) Normalize() RetestAssertions {
	trim := func(in []string) []string {
		out := make([]string, 0, len(in))
		for _, v := range in {
			if v = strings.TrimSpace(v); v != "" {
				out = append(out, v)
			}
		}
		return out
	}
	a.BodyContains, a.BodyNotContains = trim(a.BodyContains), trim(a.BodyNotContains)
	headers := func(in []HeaderAssertion) []HeaderAssertion {
		out := make([]HeaderAssertion, 0, len(in))
		for _, h := range in {
			h.Name, h.Value = strings.TrimSpace(h.Name), strings.TrimSpace(h.Value)
			if h.Name != "" {
				out = append(out, h)
			}
		}
		return out
	}
	a.HeaderContains, a.HeaderNotContains = headers(a.HeaderContains), headers(a.HeaderNotContains)
	return a
}

// Validate enforces the documented bounds of the assertion boundary.
func (a RetestAssertions) Validate() error {
	if a.Empty() {
		return errors.New("each evidence ref needs at least one response assertion")
	}
	total := len(a.Status) + len(a.StatusNot) + len(a.BodyContains) + len(a.BodyNotContains) +
		len(a.HeaderContains) + len(a.HeaderNotContains)
	if total > 40 {
		return errors.New("at most 40 assertions per evidence ref")
	}
	for _, code := range append(append([]int(nil), a.Status...), a.StatusNot...) {
		if code < 100 || code > 599 {
			return fmt.Errorf("invalid HTTP status assertion %d", code)
		}
	}
	for _, needle := range append(append([]string(nil), a.BodyContains...), a.BodyNotContains...) {
		if len(needle) > 4096 {
			return errors.New("body assertion needles are limited to 4 KiB")
		}
	}
	for _, h := range append(append([]HeaderAssertion(nil), a.HeaderContains...), a.HeaderNotContains...) {
		if len(h.Name) > 256 || len(h.Value) > 4096 {
			return errors.New("header assertion names/values are too long")
		}
	}
	return nil
}

// RetestEvidenceRef is one validated traffic capture prepared for a result. The
// evidence layer fills Snapshot, Passed and the run attribution after checking
// the live capture; the database re-checks provenance and stores the receipt.
type RetestEvidenceRef struct {
	TrafficID         string                  `json:"traffic_id"`
	Snapshot          TrafficEvidenceSnapshot `json:"snapshot"`
	Role              string                  `json:"role"`
	Assertions        RetestAssertions        `json:"assertions"`
	Passed            bool                    `json:"passed"`
	TaskID            int64                   `json:"task_id"`
	RetestID          int64                   `json:"retest_id"`
	CapturedAt        time.Time               `json:"captured_at"`
	ResponseTruncated bool                    `json:"response_truncated,omitempty"`
}

// FindingRetestResult is the complete staged result of one retest.
type FindingRetestResult struct {
	Verdict  string
	Summary  string
	Evidence string
	Proof    []RetestEvidenceRef
	Baseline []RetestEvidenceRef
}

// RetestReceiptRef is the immutable per-representation record of the receipt.
type RetestReceiptRef struct {
	TrafficID         string           `json:"traffic_id"`
	SnapshotID        string           `json:"snapshot_id"`
	Role              string           `json:"role"`
	CapturedAt        time.Time        `json:"captured_at"`
	Method            string           `json:"method"`
	URL               string           `json:"url"`
	Status            int              `json:"status"`
	ReqHash           string           `json:"req_hash"`
	RespHash          string           `json:"resp_hash"`
	Assertions        RetestAssertions `json:"assertions"`
	Passed            bool             `json:"passed"`
	ResponseTruncated bool             `json:"response_truncated,omitempty"`
}

// RetestReceipt binds a verdict to the exact fresh evidence that validated it.
type RetestReceipt struct {
	RetestID   int64              `json:"retest_id"`
	FindingID  int64              `json:"finding_id"`
	TaskID     int64              `json:"task_id"`
	Verdict    string             `json:"verdict"`
	Valid      bool               `json:"valid"`
	Reason     string             `json:"reason,omitempty"`
	VerifiedAt time.Time          `json:"verified_at"`
	Proof      []RetestReceiptRef `json:"proof"`
	Baseline   []RetestReceiptRef `json:"baseline"`
}

// validateResult enforces the verdict bars before any write. fixed requires a
// healthy control plus a comparable negative reproducer; reproduced requires
// proof. Prose alone never satisfies either bar.
func validateResult(in FindingRetestResult) error {
	switch in.Verdict {
	case "reproduced", "fixed", "inconclusive":
	default:
		return errors.New("verdict must be reproduced / fixed / inconclusive")
	}
	in.Summary, in.Evidence = strings.TrimSpace(in.Summary), strings.TrimSpace(in.Evidence)
	if in.Summary == "" || in.Evidence == "" {
		return errors.New("summary and evidence must not be empty; when the result cannot be confirmed, describe the actual checks and the blocking reason")
	}
	if len(in.Summary) > 16000 || len(in.Evidence) > 128000 {
		return errors.New("retest conclusion is too long (summary ≤ 16KB, evidence ≤ 128KB)")
	}
	if len(in.Proof) > 20 || len(in.Baseline) > 20 {
		return errors.New("at most 20 proof and 20 baseline refs")
	}
	if in.Verdict == "inconclusive" {
		return nil
	}
	if len(in.Proof) == 0 {
		return errors.New("reproduced/fixed require at least one proof ref from a fresh capture of this retest")
	}
	if len(in.Baseline) == 0 {
		return errors.New("reproduced/fixed require at least one distinct baseline control ref from this retest")
	}
	healthy := false
	for _, ref := range in.Baseline {
		if ref.Snapshot.Status >= 200 && ref.Snapshot.Status < 400 {
			healthy = true
			break
		}
	}
	if !healthy {
		return errors.New("the baseline control must be healthy (2xx/3xx), so an expired/missing session cannot pass as fixed or reproduced")
	}
	comparable := false
	for _, proof := range in.Proof {
		for _, base := range in.Baseline {
			if sameEndpoint(proof.Snapshot, base.Snapshot) {
				comparable = true
			}
		}
	}
	if !comparable {
		return errors.New("proof and baseline must target the same method and endpoint path (query may differ)")
	}
	if in.Verdict == "fixed" {
		negative := false
		for _, ref := range in.Proof {
			if ref.Assertions.HasNegative() {
				negative = true
				break
			}
		}
		if !negative {
			return errors.New("fixed requires a negative assertion on the proof (e.g. status_not or body_not_contains) showing the original trigger no longer occurs")
		}
	}
	return nil
}

func sameEndpoint(a, b TrafficEvidenceSnapshot) bool {
	if !strings.EqualFold(a.Method, b.Method) {
		return false
	}
	au, err := url.Parse(a.URL)
	if err != nil {
		return false
	}
	bu, err := url.Parse(b.URL)
	if err != nil {
		return false
	}
	return strings.EqualFold(au.Host, bu.Host) && au.EscapedPath() == bu.EscapedPath()
}

// validateRefs checks role, distinctness, freshness and attribution, and returns
// the receipt refs in input order.
func validateRefs(retestID, findingID, taskID int64, startedAt time.Time, in FindingRetestResult) (proof, baseline []RetestReceiptRef, err error) {
	seen := map[string]string{}
	collect := func(refs []RetestEvidenceRef, role string) ([]RetestReceiptRef, error) {
		out := make([]RetestReceiptRef, 0, len(refs))
		for _, ref := range refs {
			if ref.Role != "" && ref.Role != role {
				return nil, fmt.Errorf("ref %s role %q does not match its %s list", ref.TrafficID, ref.Role, role)
			}
			if other, dup := seen[ref.Snapshot.ID]; dup {
				return nil, fmt.Errorf("ref %s is reused as both %s and %s", ref.TrafficID, other, role)
			}
			seen[ref.Snapshot.ID] = role
			if ref.TrafficID == "" || ref.Snapshot.ID == "" {
				return nil, errors.New("evidence ref lacks its traffic or snapshot id")
			}
			if ref.RetestID != retestID {
				return nil, fmt.Errorf("ref %s belongs to retest %d, not the current retest %d", ref.TrafficID, ref.RetestID, retestID)
			}
			if ref.TaskID != taskID {
				return nil, fmt.Errorf("ref %s belongs to task %d, not the finding's task %d", ref.TrafficID, ref.TaskID, taskID)
			}
			if ref.CapturedAt.Unix() < startedAt.Unix() {
				return nil, fmt.Errorf("ref %s was captured before this retest started (stale)", ref.TrafficID)
			}
			if ref.ResponseTruncated && ref.Assertions.UnsafeOnIncomplete() {
				return nil, fmt.Errorf("ref %s response capture is truncated; negative body/header assertions cannot be proven", ref.TrafficID)
			}
			if !ref.Passed {
				return nil, fmt.Errorf("ref %s did not satisfy its response assertions", ref.TrafficID)
			}
			if err := ref.Assertions.Validate(); err != nil {
				return nil, fmt.Errorf("ref %s: %w", ref.TrafficID, err)
			}
			if ref.Snapshot.ID != TrafficSnapshotID(ref.Snapshot) {
				return nil, fmt.Errorf("ref %s snapshot hash mismatch", ref.TrafficID)
			}
			out = append(out, RetestReceiptRef{
				TrafficID: ref.TrafficID, SnapshotID: ref.Snapshot.ID, Role: role,
				CapturedAt: ref.CapturedAt, Method: ref.Snapshot.Method, URL: ref.Snapshot.URL,
				Status:  ref.Snapshot.Status,
				ReqHash: ref.Snapshot.ReqHash, RespHash: ref.Snapshot.RespHash,
				Assertions: ref.Assertions, Passed: ref.Passed, ResponseTruncated: ref.ResponseTruncated,
			})
		}
		return out, nil
	}
	if proof, err = collect(in.Proof, "proof"); err != nil {
		return nil, nil, err
	}
	if baseline, err = collect(in.Baseline, "baseline"); err != nil {
		return nil, nil, err
	}
	return proof, baseline, nil
}

// evaluateReceipt recomputes whether a staged verdict meets its bar.
func evaluateReceipt(r RetestReceipt) (bool, string) {
	switch r.Verdict {
	case "reproduced":
		if len(r.Proof) == 0 {
			return false, "reproduced verdict has no proof"
		}
		if len(r.Baseline) == 0 {
			return false, "reproduced verdict has no baseline control"
		}
		healthy, proofed, comparable := false, false, false
		for _, base := range r.Baseline {
			if base.Passed && base.Status >= 200 && base.Status < 400 {
				healthy = true
			}
		}
		for _, proof := range r.Proof {
			if proof.Passed {
				proofed = true
				for _, base := range r.Baseline {
					if sameReceiptEndpoint(proof, base) {
						comparable = true
					}
				}
			}
		}
		if !proofed {
			return false, "reproduced verdict proof is not passing"
		}
		if !healthy {
			return false, "reproduced verdict baseline is not healthy"
		}
		if !comparable {
			return false, "reproduced verdict proof and baseline do not target the same endpoint"
		}
		return true, ""
	case "fixed":
		if len(r.Baseline) == 0 {
			return false, "fixed verdict has no healthy baseline"
		}
		healthy, negative, comparable := false, false, false
		for _, base := range r.Baseline {
			if base.Passed && base.Status >= 200 && base.Status < 400 {
				healthy = true
			}
		}
		for _, proof := range r.Proof {
			if proof.Passed && proof.Assertions.HasNegative() {
				negative = true
			}
			if proof.Passed {
				for _, base := range r.Baseline {
					if sameReceiptEndpoint(proof, base) {
						comparable = true
					}
				}
			}
		}
		if !healthy {
			return false, "fixed verdict has no healthy baseline response"
		}
		if !negative {
			return false, "fixed verdict proof has no negative assertion"
		}
		if !comparable {
			return false, "fixed verdict proof and baseline do not target the same endpoint"
		}
		return true, ""
	default:
		return false, "verdict does not claim a machine-checkable result"
	}
}

func sameReceiptEndpoint(a, b RetestReceiptRef) bool {
	if !strings.EqualFold(a.Method, b.Method) {
		return false
	}
	au, aerr := url.Parse(a.URL)
	bu, berr := url.Parse(b.URL)
	return aerr == nil && berr == nil && strings.EqualFold(au.Host, bu.Host) && au.EscapedPath() == bu.EscapedPath()
}

// ReceiptFrom builds the staged receipt. Valid stays false until the run
// completes; only FinishFindingRetest can finalize it.
func ReceiptFrom(retestID, findingID, taskID int64, verdict string, proof, baseline []RetestReceiptRef) RetestReceipt {
	return RetestReceipt{RetestID: retestID, FindingID: findingID, TaskID: taskID,
		Verdict: verdict, VerifiedAt: time.Now().UTC(), Proof: proof, Baseline: baseline}
}

// SetFindingVerificationTx writes the machine verification state under the
// caller's finding lock.
func SetFindingVerificationTx(tx *sql.Tx, findingID int64, state, reason string, receipt *RetestReceipt) error {
	if !ValidVerificationState(state) {
		return errors.New("invalid verification state")
	}
	var raw []byte
	if receipt != nil {
		raw, _ = json.Marshal(receipt)
	}
	_, err := tx.Exec(`UPDATE findings SET verification_state=$2,
verification_receipt=COALESCE($3::jsonb,verification_receipt),
verified_at=CASE WHEN $2 IN ('reproduced','fixed') THEN now() ELSE NULL END
WHERE id=$1`, findingID, state, nullBytes(raw))
	return err
}

func nullBytes(raw []byte) any {
	if len(raw) == 0 {
		return nil
	}
	return string(raw)
}

// RecordFindingRetestResult is the evidence-layer entry point; see
// (*DB).RecordFindingRetestResult in finding_retests.go for the transaction.
var _ = context.Background
