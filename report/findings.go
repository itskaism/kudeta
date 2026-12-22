// SPDX-License-Identifier: AGPL-3.0-or-later

package report

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/itskaism/kudeta/db"
)

// sortForExport orders a non-nil copy of fs by severity rank, then newest first.
func sortForExport(fs []*db.DBFinding) []*db.DBFinding {
	items := make([]*db.DBFinding, 0, len(fs))
	for _, f := range fs {
		if f != nil {
			items = append(items, f)
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		ri, rj := severityOrder(items[i].Severity), severityOrder(items[j].Severity)
		if ri != rj {
			return ri < rj
		}
		return items[i].CreatedAt.After(items[j].CreatedAt)
	})
	return items
}

// FindingsMarkdown renders a combined summary report: a severity table followed
// by one section per finding.
func FindingsMarkdown(fs []*db.DBFinding, generatedAt time.Time) string {
	items := sortForExport(fs)

	var b strings.Builder
	b.WriteString("# Vulnerability summary report\n\n")
	fmt.Fprintf(&b, "- **Generated at**: %s\n", generatedAt.Format(timestampLayout))
	fmt.Fprintf(&b, "- **Total findings**: %d\n", len(items))
	machine := 0
	unreproduced := 0
	for _, f := range items {
		if f.VerificationState == db.VerificationReproduced || f.VerificationState == db.VerificationFixed {
			machine++
		} else {
			unreproduced++
		}
	}
	fmt.Fprintf(&b, "- **HTTP evidence validated**: %d (separate from triage)\n", machine)
	fmt.Fprintf(&b, "- **Unreproduced / candidate leads**: %d\n\n", unreproduced)

	counts := make(map[string]int, len(items))
	for _, f := range items {
		counts[f.Severity]++
	}
	b.WriteString("## Summary\n\n| Severity | Count |\n| --- | --- |\n")
	for _, row := range [...]struct{ key, label string }{
		{"critical", "Critical"},
		{"high", "High"},
		{"medium", "Medium"},
		{"low", "Low"},
	} {
		fmt.Fprintf(&b, "| %s | %d |\n", row.label, counts[row.key])
	}
	b.WriteString("\n")

	if len(items) == 0 {
		b.WriteString("_No matching findings._\n")
		return b.String()
	}

	b.WriteString("## Finding details\n\n")
	for i, f := range items {
		fmt.Fprintf(&b, "### %d. [%s] %s\n\n", i+1, strings.ToUpper(nz(f.Severity, "info")), findingTitle(f.Name, f.VulnClass))
		if f.VulnClass != "" {
			fmt.Fprintf(&b, "- **Type**: %s\n", f.VulnClass)
		}
		fmt.Fprintf(&b, "- **Triage status**: %s\n", nz(f.Status, "pending"))
		fmt.Fprintf(&b, "- **Verification status (independent retester)**: %s\n", verificationLabel(f))
		if desc := strings.TrimSpace(f.TaskDescription); desc != "" {
			fmt.Fprintf(&b, "- **Task**: %s\n", desc)
		}
		fmt.Fprintf(&b, "- **Found at**: %s\n\n", f.CreatedAt.Format(timestampLayout))
		if summary := strings.TrimSpace(f.Summary); summary != "" {
			fmt.Fprintf(&b, "%s\n\n", summary)
		}
		if evidence := strings.TrimSpace(f.Evidence); evidence != "" {
			fmt.Fprintf(&b, "**Evidence:**\n\n```\n%s\n```\n\n", evidence)
		}
		if detail := strings.TrimSpace(f.Report); detail != "" {
			fmt.Fprintf(&b, "**Detailed report:**\n\n%s\n\n", detail)
		}
		b.WriteString(verificationSection(f))
		b.WriteString(trafficSection(f, false))
		b.WriteString("---\n\n")
	}
	return b.String()
}

// SingleFindingMarkdown renders one finding as a standalone document.
func SingleFindingMarkdown(f *db.DBFinding, generatedAt time.Time) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# [%s] %s\n\n", strings.ToUpper(nz(f.Severity, "info")), findingTitle(f.Name, f.VulnClass))
	if f.VulnClass != "" {
		fmt.Fprintf(&b, "- **Type**: %s\n", f.VulnClass)
	}
	fmt.Fprintf(&b, "- **Severity**: %s\n", nz(f.Severity, "info"))
	fmt.Fprintf(&b, "- **Triage status**: %s\n", nz(f.Status, "pending"))
	fmt.Fprintf(&b, "- **Verification status (independent retester)**: %s\n", verificationLabel(f))
	if desc := strings.TrimSpace(f.TaskDescription); desc != "" {
		fmt.Fprintf(&b, "- **Task**: %s\n", desc)
	}
	fmt.Fprintf(&b, "- **Found at**: %s\n", f.CreatedAt.Format(timestampLayout))
	fmt.Fprintf(&b, "- **Generated at**: %s\n\n", generatedAt.Format(timestampLayout))

	if summary := strings.TrimSpace(f.Summary); summary != "" {
		fmt.Fprintf(&b, "## Summary\n\n%s\n\n", summary)
	}
	if evidence := strings.TrimSpace(f.Evidence); evidence != "" {
		fmt.Fprintf(&b, "## Evidence\n\n```\n%s\n```\n\n", evidence)
	}
	if detail := strings.TrimSpace(f.Report); detail != "" {
		fmt.Fprintf(&b, "## Detailed report\n\n%s\n", detail)
	}
	b.WriteString(verificationSection(f))
	b.WriteString(trafficSection(f, true))
	return b.String()
}

// verificationLabel renders machine evidence state separately from human triage.
func verificationLabel(f *db.DBFinding) string {
	at := ""
	if f.VerifiedAt != nil {
		at = " · " + f.VerifiedAt.Format(timestampLayout)
	}
	retest := ""
	if f.VerificationRetestID != nil {
		retest = fmt.Sprintf(" · retest #%d", *f.VerificationRetestID)
	}
	switch f.VerificationState {
	case db.VerificationReproduced:
		return "independent retester: reproduced; HTTP assertions validated" + retest + at
	case db.VerificationFixed:
		return "independent retester: fixed; healthy control and negative HTTP assertions validated" + retest + at
	case db.VerificationRetesting:
		return "retest in progress, no finalized assessment"
	case db.VerificationInconclusive:
		return "inconclusive, no validated conclusion"
	case db.VerificationFailed:
		return "retest failed or stopped, no current validated conclusion"
	case db.VerificationCandidate:
		return "candidate, pending independent retest"
	default:
		return "legacy, no independent HTTP evidence validation"
	}
}

// verificationSection lists the receipt's exact proof/baseline refs so an export
// keeps the provenance behind a machine state.
func verificationSection(f *db.DBFinding) string {
	var receipt struct {
		Valid    bool      `json:"valid"`
		Reason   string    `json:"reason"`
		Verified time.Time `json:"verified_at"`
		Proof    []struct {
			TrafficID  string `json:"traffic_id"`
			SnapshotID string `json:"snapshot_id"`
			Status     int    `json:"status"`
			RespHash   string `json:"resp_hash"`
			Truncated  bool   `json:"response_truncated"`
		} `json:"proof"`
		Baseline []struct {
			TrafficID  string `json:"traffic_id"`
			SnapshotID string `json:"snapshot_id"`
			Status     int    `json:"status"`
			RespHash   string `json:"resp_hash"`
			Truncated  bool   `json:"response_truncated"`
		} `json:"baseline"`
	}
	if len(f.VerificationReceipt) > 0 {
		_ = json.Unmarshal(f.VerificationReceipt, &receipt)
	}
	var b strings.Builder
	if len(receipt.Proof) > 0 || len(receipt.Baseline) > 0 {
		if receipt.Valid {
			b.WriteString("**Validated HTTP observations:**\n\n")
		} else {
			b.WriteString("**Retest observations, not finalized or invalid:**\n\n")
		}
		for _, ref := range receipt.Proof {
			fmt.Fprintf(&b, "- proof `%s` → snapshot `%s` · HTTP %d · resp-sha256 `%s`%s\n", ref.TrafficID, ref.SnapshotID, ref.Status, ref.RespHash, truncatedTag(ref.Truncated))
		}
		for _, ref := range receipt.Baseline {
			fmt.Fprintf(&b, "- baseline `%s` → snapshot `%s` · HTTP %d · resp-sha256 `%s`%s\n", ref.TrafficID, ref.SnapshotID, ref.Status, ref.RespHash, truncatedTag(ref.Truncated))
		}
		if receipt.Reason != "" {
			fmt.Fprintf(&b, "- Verdict: %s\n", receipt.Reason)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func truncatedTag(v bool) string {
	if v {
		return " · truncated capture (positive assertions only)"
	}
	return ""
}

var unsafeFilenameChars = regexp.MustCompile(`[^\p{Han}\p{L}\p{N}._-]+`)

// FindingFilename derives a safe .md name for the one-file-per-finding export.
func FindingFilename(f *db.DBFinding) string {
	name := fmt.Sprintf("%s_%s_#%d", nz(f.Severity, "info"), findingTitle(f.Name, f.VulnClass), f.ID)
	name = unsafeFilenameChars.ReplaceAllString(name, "_")
	name = strings.Trim(name, "._")
	if name == "" {
		name = fmt.Sprintf("finding_%d", f.ID)
	}
	name = path.Base(name)
	if len(name) > 120 {
		name = name[:120]
	}
	return name + ".md"
}

// FindingsCSV renders findings as BOM-prefixed UTF-8 CSV for spreadsheet tools.
func FindingsCSV(fs []*db.DBFinding) []byte {
	items := sortForExport(fs)

	var buf bytes.Buffer
	buf.WriteString("\xEF\xBB\xBF")
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"ID", "Name", "Type", "Severity", "Status", "Task", "Found at", "Summary", "Traffic evidence count", "Traffic evidence IDs"})
	for _, f := range items {
		_ = w.Write([]string{
			fmt.Sprintf("%d", f.ID),
			findingTitle(f.Name, f.VulnClass),
			f.VulnClass,
			nz(f.Severity, "info"),
			nz(f.Status, "pending"),
			f.TaskDescription,
			f.CreatedAt.Format(timestampLayout),
			strings.TrimSpace(f.Summary),
			fmt.Sprint(len(f.TrafficBindings)),
			trafficIDs(f),
		})
	}
	w.Flush()
	return buf.Bytes()
}

func trafficIDs(f *db.DBFinding) string {
	ids := make([]string, 0, len(f.TrafficBindings))
	for _, b := range f.TrafficBindings {
		ids = append(ids, fmt.Sprint(b.ID))
	}
	return strings.Join(ids, ",")
}

// trafficSection renders the related-traffic block, or "" when there is nothing
// to report. Stale means a report exists but the evidence moved on.
func trafficSection(f *db.DBFinding, attachments bool) string {
	stale := f.Report != "" && f.EvidenceVersion != f.ReportEvidenceVersion
	if len(f.TrafficBindings) == 0 && !stale {
		return ""
	}
	var out strings.Builder
	out.WriteString("\n## Related traffic evidence\n\n")
	fmt.Fprintf(&out, "Evidence version: %d, binding count: %d.\n\n", f.EvidenceVersion, len(f.TrafficBindings))
	if stale {
		out.WriteString("Evidence changed, so the detailed report needs an update.\n\n")
	}
	for i, b := range f.TrafficBindings {
		fmt.Fprintf(&out, "%d. **Evidence #%d · %s**: `%s %s`, status code %d\n", i+1, b.ID, b.Role,
			b.Snapshot.Method, strings.ReplaceAll(b.Snapshot.URL, "`", "%60"), b.Snapshot.Status)
		if b.Note != "" {
			fmt.Fprintf(&out, "   %s\n", strings.ReplaceAll(b.Note, "\n", "\n   "))
		}
		if attachments {
			fmt.Fprintf(&out, "   [Request message](evidence/%d/%d/request.http) · [Response message](evidence/%d/%d/response.http)\n",
				f.ID, b.ID, f.ID, b.ID)
		}
	}
	out.WriteString("\n")
	return out.String()
}
