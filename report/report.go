// SPDX-License-Identifier: AGPL-3.0-or-later

// Package report renders task reports and finding exports from canonical findings.
package report

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/itskaism/kudeta/db"
)

const timestampLayout = "2006-01-02 15:04:05"

// Input bundles one task's canonical findings and scoped asset counts.
type Input struct {
	Title       string
	Goal        string
	GeneratedAt time.Time
	AssetCounts map[string]int
	Findings    []*db.DBFinding
}

// severityRank orders findings for output. Unknown severities rank 0, ahead of
// every known one.
var severityRank = map[string]int{
	"critical": 0,
	"high":     1,
	"medium":   2,
	"low":      3,
	"":         4,
}

func severityOrder(severity string) int { return severityRank[severity] }

// Markdown renders a task report without treating graph registration as confirmation.
func Markdown(in Input) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# 침투 테스트 보고서: %s\n\n", nz(in.Title, "이름 없는 작업"))
	fmt.Fprintf(&b, "- **작업 목표**: %s\n", nz(in.Goal, "(지정되지 않음)"))
	fmt.Fprintf(&b, "- **생성 시각**: %s\n\n", in.GeneratedAt.Format(timestampLayout))

	b.WriteString("## 요약\n\n")
	fmt.Fprintf(&b, "- 등록된 발견: **%d**건\n", len(in.Findings))
	validated := 0
	for _, f := range in.Findings {
		if f.VerificationState == db.VerificationReproduced || f.VerificationState == db.VerificationFixed {
			validated++
		}
	}
	fmt.Fprintf(&b, "- HTTP 증거 검증 완료: **%d**건 (triage와 별개)\n", validated)
	b.WriteString("- Retest verdicts are independent-agent assessments of checked HTTP observations, not a guarantee of vulnerability semantics.\n")
	b.WriteString("- 자산: ")
	types := make([]string, 0, len(in.AssetCounts))
	for typ := range in.AssetCounts {
		types = append(types, typ)
	}
	sort.Strings(types)
	for i, typ := range types {
		if i > 0 {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%s %d", typ, in.AssetCounts[typ])
	}
	b.WriteString("\n\n")

	b.WriteString("## 취약점\n\n")
	if len(in.Findings) == 0 {
		b.WriteString("_등록된 발견이 없습니다._\n\n")
		return b.String()
	}

	for i, f := range sortForExport(in.Findings) {
		fmt.Fprintf(&b, "### %d. [%s] %s\n\n", i+1, strings.ToUpper(nz(f.Severity, "info")), findingTitle(f.Name, f.VulnClass))
		fmt.Fprintf(&b, "- **처리 상태 (triage)**: %s\n", nz(f.Status, "pending"))
		fmt.Fprintf(&b, "- **검증 상태 (independent retester)**: %s\n\n", verificationLabel(f))
		fmt.Fprintf(&b, "%s\n\n", f.Summary)
		if f.Evidence != "" {
			fmt.Fprintf(&b, "**PoC / 증거:**\n\n```\n%s\n```\n\n", f.Evidence)
		}
		if detail := strings.TrimSpace(f.Report); detail != "" {
			fmt.Fprintf(&b, "**상세 보고서:**\n\n%s\n\n", detail)
		}
		b.WriteString(verificationSection(f))
		b.WriteString(trafficSection(f, false))
	}
	return b.String()
}

// findingTitle prefers the readable name, then the vulnerability class.
func findingTitle(name, class string) string { return nz(name, nz(class, "미분류")) }

// nz substitutes d when s is blank; otherwise s is returned unchanged.
func nz(s, d string) string {
	if strings.TrimSpace(s) == "" {
		return d
	}
	return s
}
