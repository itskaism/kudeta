// SPDX-License-Identifier: AGPL-3.0-or-later

package report

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"log"
	"math"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/itskaism/kudeta/db"
)

type htmlReportData struct {
	GeneratedAt   string
	TotalCount    int
	VerifiedCount int
	CriticalCount int
	HighCount     int
	MediumCount   int
	LowCount      int
	InfoCount     int
	Findings      []htmlFindingView
}

type htmlAssetView struct {
	Type  string
	Label string
}

type htmlVerificationRefView struct {
	Kind       string
	TrafficID  string
	SnapshotID string
	Status     int
	RespHash   string
	Truncated  bool
}

type htmlTrafficRefView struct {
	ID     int64
	Role   string
	Method string
	URL    string
	Status int
	Note   string
}

type htmlFindingView struct {
	Index                 int
	ID                    int64
	Title                 string
	SeverityClass         string
	SeverityLabel         string
	CVSSScore             string
	CVSSVector            string
	CWEID                 string
	VulnClass             string
	TriageStatus          string
	VerificationState     string
	VerificationLabel     string
	VerificationValidated bool
	TaskDescription       string
	FoundAt               string
	Assets                []htmlAssetView
	Summary               string
	Evidence              string
	Report                string
	ReceiptValid          bool
	ReceiptReason         string
	ReceiptRefs           []htmlVerificationRefView
	EvidenceVersion       int64
	EvidenceStale         bool
	TrafficRefs           []htmlTrafficRefView
}

var findingsHTMLTmpl = template.Must(template.New("findings-executive-html").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Kudeta Executive Security Report</title>
<style>
  :root {
    --bg: #f8fafc;
    --surface: #ffffff;
    --surface-muted: #f1f5f9;
    --border: #e2e8f0;
    --border-strong: #cbd5e1;
    --text: #0f172a;
    --text-muted: #475569;
    --header-bg: #0f172a;
    --header-text: #f8fafc;
    --accent: #0ea5e9;
    --crit-bg: #fee2e2;
    --crit-fg: #991b1b;
    --crit-bd: #ef4444;
    --high-bg: #ffedd5;
    --high-fg: #9a3412;
    --high-bd: #f97316;
    --med-bg: #fef9c3;
    --med-fg: #854d0e;
    --med-bd: #eab308;
    --low-bg: #dbeafe;
    --low-fg: #1e40af;
    --low-bd: #3b82f6;
    --info-bg: #f1f5f9;
    --info-fg: #334155;
    --info-bd: #94a3b8;
    --ok-bg: #dcfce7;
    --ok-fg: #166534;
    --ok-bd: #22c55e;
  }
  * { box-sizing: border-box; }
  html, body {
    margin: 0;
    padding: 0;
    background: var(--bg);
    color: var(--text);
    font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
    font-size: 14px;
    line-height: 1.55;
    -webkit-font-smoothing: antialiased;
  }
  .report-shell {
    max-width: 1040px;
    margin: 28px auto;
    padding: 0 20px 40px;
  }
  .exec-header {
    background: var(--header-bg);
    color: var(--header-text);
    border-radius: 12px;
    padding: 28px 32px;
    border-top: 4px solid var(--accent);
    margin-bottom: 22px;
  }
  .brand-row {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
    margin-bottom: 10px;
  }
  .brand-tag {
    display: inline-block;
    font-size: 11px;
    font-weight: 700;
    letter-spacing: 0.14em;
    text-transform: uppercase;
    color: #38bdf8;
    background: rgba(56, 189, 248, 0.14);
    border: 1px solid rgba(56, 189, 248, 0.35);
    padding: 3px 10px;
    border-radius: 999px;
  }
  .gen-ts {
    font-size: 12px;
    color: #cbd5e1;
  }
  .exec-title {
    margin: 0 0 6px;
    font-size: 26px;
    font-weight: 700;
    letter-spacing: -0.02em;
  }
  .exec-subtitle {
    margin: 0;
    font-size: 13px;
    color: #cbd5e1;
  }
  .kpi-row {
    display: grid;
    grid-template-columns: repeat(2, minmax(0, 1fr));
    gap: 14px;
    margin-bottom: 16px;
  }
  .kpi-card {
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: 10px;
    padding: 16px 20px;
  }
  .kpi-label {
    font-size: 11px;
    font-weight: 600;
    text-transform: uppercase;
    letter-spacing: 0.06em;
    color: var(--text-muted);
    margin-bottom: 4px;
  }
  .kpi-value {
    font-size: 28px;
    font-weight: 700;
    line-height: 1.15;
  }
  .kpi-note {
    font-size: 12px;
    color: var(--text-muted);
    margin-top: 4px;
  }
  .sev-grid {
    display: grid;
    grid-template-columns: repeat(4, minmax(0, 1fr));
    gap: 12px;
    margin-bottom: 26px;
  }
  .sev-card {
    background: var(--surface);
    border: 1px solid var(--border);
    border-left: 4px solid var(--info-bd);
    border-radius: 10px;
    padding: 14px 16px;
  }
  .sev-card.sev-critical { border-left-color: var(--crit-bd); }
  .sev-card.sev-high { border-left-color: var(--high-bd); }
  .sev-card.sev-medium { border-left-color: var(--med-bd); }
  .sev-card.sev-low { border-left-color: var(--low-bd); }
  .sev-card-label {
    font-size: 11px;
    font-weight: 700;
    text-transform: uppercase;
    letter-spacing: 0.06em;
    color: var(--text-muted);
  }
  .sev-card-count {
    font-size: 24px;
    font-weight: 700;
    margin-top: 4px;
  }
  .section-heading {
    margin: 0 0 14px;
    font-size: 17px;
    font-weight: 700;
    color: var(--text);
    display: flex;
    align-items: baseline;
    justify-content: space-between;
    gap: 12px;
  }
  .section-sub {
    font-size: 12px;
    font-weight: 500;
    color: var(--text-muted);
  }
  .empty-state {
    background: var(--surface);
    border: 1px dashed var(--border-strong);
    border-radius: 10px;
    padding: 36px 24px;
    text-align: center;
    color: var(--text-muted);
    font-size: 14px;
  }
  .finding-card {
    background: var(--surface);
    border: 1px solid var(--border);
    border-radius: 10px;
    margin-bottom: 18px;
    overflow: hidden;
  }
  .finding-head {
    padding: 16px 20px;
    background: #fcfdff;
    border-bottom: 1px solid var(--border);
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
  }
  .finding-title-group {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 10px;
    min-width: 0;
  }
  .finding-title {
    margin: 0;
    font-size: 16px;
    font-weight: 700;
    color: var(--text);
    word-break: break-word;
  }
  .finding-id {
    font-size: 12px;
    font-weight: 600;
    color: var(--text-muted);
    font-family: "SFMono-Regular", Consolas, "Liberation Mono", Menlo, monospace;
  }
  .badge {
    display: inline-block;
    font-size: 11px;
    font-weight: 700;
    letter-spacing: 0.05em;
    text-transform: uppercase;
    padding: 3px 9px;
    border-radius: 999px;
    border: 1px solid transparent;
    white-space: nowrap;
  }
  .badge-critical { background: var(--crit-bg); color: var(--crit-fg); border-color: var(--crit-bd); }
  .badge-high { background: var(--high-bg); color: var(--high-fg); border-color: var(--high-bd); }
  .badge-medium { background: var(--med-bg); color: var(--med-fg); border-color: var(--med-bd); }
  .badge-low { background: var(--low-bg); color: var(--low-fg); border-color: var(--low-bd); }
  .badge-info { background: var(--info-bg); color: var(--info-fg); border-color: var(--info-bd); }
  .badge-verified { background: var(--ok-bg); color: var(--ok-fg); border-color: var(--ok-bd); }
  .badge-cvss { background: #f3e8ff; color: #6b21a8; border-color: #c084fc; }
  .badge-cwe { background: #e0f2fe; color: #075985; border-color: #38bdf8; }
  .badge-vector {
    background: var(--surface);
    color: var(--text);
    border-color: var(--border-strong);
    border-radius: 6px;
    font-weight: 600;
    text-transform: none;
    letter-spacing: 0;
    white-space: normal;
    word-break: break-all;
  }
  .finding-body {
    padding: 18px 20px;
  }
  .meta-grid {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(200px, 1fr));
    gap: 10px 16px;
    padding: 12px 14px;
    background: var(--surface-muted);
    border-radius: 8px;
    margin-bottom: 16px;
    font-size: 12.5px;
  }
  .meta-label {
    display: block;
    font-size: 11px;
    font-weight: 600;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: var(--text-muted);
    margin-bottom: 2px;
  }
  .meta-val {
    color: var(--text);
    word-break: break-word;
  }
  .block {
    margin-top: 14px;
  }
  .block:first-child {
    margin-top: 0;
  }
  .block-title {
    margin: 0 0 6px;
    font-size: 12px;
    font-weight: 700;
    text-transform: uppercase;
    letter-spacing: 0.05em;
    color: var(--text-muted);
  }
  .asset-list {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
  }
  .asset-chip {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    padding: 3px 9px;
    border-radius: 6px;
    background: var(--surface-muted);
    border: 1px solid var(--border);
    font-size: 12px;
    font-family: "SFMono-Regular", Consolas, "Liberation Mono", Menlo, monospace;
    word-break: break-all;
  }
  .asset-type {
    font-size: 10px;
    font-weight: 700;
    text-transform: uppercase;
    color: var(--text-muted);
  }
  .prose-block {
    margin: 0;
    white-space: pre-wrap;
    word-break: break-word;
    color: var(--text);
  }
  .evidence-pre {
    margin: 0;
    padding: 12px 14px;
    background: #0f172a;
    color: #e2e8f0;
    border-radius: 8px;
    overflow-x: auto;
    font-family: "SFMono-Regular", Consolas, "Liberation Mono", Menlo, monospace;
    font-size: 12px;
    line-height: 1.5;
    white-space: pre-wrap;
    word-break: break-word;
  }
  .report-detail {
    padding: 12px 14px;
    background: #fcfdff;
    border: 1px solid var(--border);
    border-radius: 8px;
    white-space: pre-wrap;
    word-break: break-word;
    font-size: 13px;
  }
  .ref-list {
    margin: 0;
    padding-left: 18px;
    font-size: 12.5px;
  }
  .ref-list li {
    margin-bottom: 5px;
    word-break: break-word;
  }
  .mono {
    font-family: "SFMono-Regular", Consolas, "Liberation Mono", Menlo, monospace;
    font-size: 12px;
  }
  .stale-note {
    margin: 0 0 8px;
    padding: 6px 10px;
    background: var(--med-bg);
    color: var(--med-fg);
    border: 1px solid var(--med-bd);
    border-radius: 6px;
    font-size: 12px;
  }
  .report-footer {
    margin-top: 28px;
    padding-top: 14px;
    border-top: 1px solid var(--border);
    font-size: 12px;
    color: var(--text-muted);
    display: flex;
    flex-wrap: wrap;
    justify-content: space-between;
    gap: 8px;
  }
  @media (max-width: 680px) {
    .kpi-row { grid-template-columns: 1fr; }
    .sev-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
    .exec-header { padding: 20px; }
  }
  @media print {
    @page {
      size: A4;
      margin: 14mm;
    }
    html, body {
      background: #ffffff;
      color: #000000;
      font-size: 11px;
      -webkit-print-color-adjust: exact;
      print-color-adjust: exact;
    }
    .report-shell {
      max-width: none;
      margin: 0;
      padding: 0;
    }
    .exec-header {
      border-radius: 6px;
      padding: 18px 20px;
      margin-bottom: 14px;
    }
    .finding-card {
      break-inside: avoid;
      page-break-inside: avoid;
      margin-bottom: 12px;
    }
    .evidence-pre {
      background: #f8fafc;
      color: #0f172a;
      border: 1px solid #cbd5e1;
      white-space: pre-wrap;
      word-break: break-word;
    }
  }
</style>
</head>
<body>
<div class="report-shell">
  <header class="exec-header">
    <div class="brand-row">
      <span class="brand-tag">Kudeta Security</span>
      <span class="gen-ts">Generated at {{.GeneratedAt}}</span>
    </div>
    <h1 class="exec-title">Executive Vulnerability Report</h1>
    <p class="exec-subtitle">Self-contained assessment summary with independent HTTP verification and captured traffic references.</p>
  </header>

  <section class="kpi-row" aria-label="Executive totals">
    <div class="kpi-card">
      <div class="kpi-label">Total Findings</div>
      <div class="kpi-value">{{.TotalCount}}</div>
      <div class="kpi-note">Ordered by severity, newest first</div>
    </div>
    <div class="kpi-card">
      <div class="kpi-label">HTTP Evidence Validated</div>
      <div class="kpi-value">{{.VerifiedCount}}</div>
      <div class="kpi-note">Independent retester reproduced or fixed (separate from triage)</div>
    </div>
  </section>

  <section class="sev-grid" aria-label="Severity breakdown">
    <div class="sev-card sev-critical">
      <div class="sev-card-label">Critical</div>
      <div class="sev-card-count">{{.CriticalCount}}</div>
    </div>
    <div class="sev-card sev-high">
      <div class="sev-card-label">High</div>
      <div class="sev-card-count">{{.HighCount}}</div>
    </div>
    <div class="sev-card sev-medium">
      <div class="sev-card-label">Medium</div>
      <div class="sev-card-count">{{.MediumCount}}</div>
    </div>
    <div class="sev-card sev-low">
      <div class="sev-card-label">Low</div>
      <div class="sev-card-count">{{.LowCount}}</div>
    </div>
  </section>

  <main>
    <h2 class="section-heading">
      <span>Finding Details</span>
      {{if gt .InfoCount 0}}<span class="section-sub">Includes {{.InfoCount}} informational/other</span>{{end}}
    </h2>

    {{if not .Findings}}
    <div class="empty-state">No matching findings.</div>
    {{else}}
    {{range .Findings}}
    <article class="finding-card">
      <div class="finding-head">
        <div class="finding-title-group">
          <span class="badge badge-{{.SeverityClass}}">{{.SeverityLabel}}</span>
          <h3 class="finding-title">{{.Index}}. {{.Title}}</h3>
          {{if .CVSSScore}}<span class="badge badge-cvss">CVSS {{.CVSSScore}}</span>{{end}}
          {{if .CWEID}}<span class="badge badge-cwe">{{.CWEID}}</span>{{end}}
          {{if .VerificationValidated}}<span class="badge badge-verified">Validated</span>{{end}}
        </div>
        <span class="finding-id">Finding #{{.ID}}</span>
      </div>

      <div class="finding-body">
        <div class="meta-grid">
          {{if .VulnClass}}
          <div>
            <span class="meta-label">Vulnerability Class</span>
            <span class="meta-val">{{.VulnClass}}</span>
          </div>
          {{end}}
          {{if .CVSSVector}}
          <div>
            <span class="meta-label">CVSS Vector</span>
            <span class="badge badge-vector mono">{{.CVSSVector}}</span>
          </div>
          {{end}}
          <div>
            <span class="meta-label">Triage Status</span>
            <span class="meta-val">{{.TriageStatus}}</span>
          </div>
          <div>
            <span class="meta-label">Verification (Independent Retester)</span>
            <span class="meta-val">{{.VerificationLabel}}</span>
          </div>
          {{if .TaskDescription}}
          <div>
            <span class="meta-label">Task</span>
            <span class="meta-val">{{.TaskDescription}}</span>
          </div>
          {{end}}
          <div>
            <span class="meta-label">Found At</span>
            <span class="meta-val">{{.FoundAt}}</span>
          </div>
        </div>

        {{if .Assets}}
        <div class="block">
          <h4 class="block-title">Anchored Assets</h4>
          <div class="asset-list">
            {{range .Assets}}
            <span class="asset-chip">{{if .Type}}<span class="asset-type">{{.Type}}</span>{{end}}<span>{{.Label}}</span></span>
            {{end}}
          </div>
        </div>
        {{end}}

        {{if .Summary}}
        <div class="block">
          <h4 class="block-title">Summary</h4>
          <p class="prose-block">{{.Summary}}</p>
        </div>
        {{end}}

        {{if .Evidence}}
        <div class="block">
          <h4 class="block-title">Evidence / PoC</h4>
          <pre class="evidence-pre"><code>{{.Evidence}}</code></pre>
        </div>
        {{end}}

        {{if .Report}}
        <div class="block">
          <h4 class="block-title">Detailed Report</h4>
          <div class="report-detail">{{.Report}}</div>
        </div>
        {{end}}

        {{if or .ReceiptRefs .ReceiptReason}}
        <div class="block">
          <h4 class="block-title">{{if .ReceiptValid}}Validated HTTP Observations{{else}}Retest Observations (Not Finalized){{end}}</h4>
          <ul class="ref-list">
            {{range .ReceiptRefs}}
            <li>
              <span class="mono">{{.Kind}}</span>
              traffic <span class="mono">{{.TrafficID}}</span> /
              snapshot <span class="mono">{{.SnapshotID}}</span> /
              HTTP {{.Status}} /
              resp-sha256 <span class="mono">{{.RespHash}}</span>{{if .Truncated}} (truncated capture: positive assertions only){{end}}
            </li>
            {{end}}
            {{if .ReceiptReason}}
            <li>Verdict: {{.ReceiptReason}}</li>
            {{end}}
          </ul>
        </div>
        {{end}}

        {{if or .TrafficRefs .EvidenceStale}}
        <div class="block">
          <h4 class="block-title">Related Traffic Evidence (Version {{.EvidenceVersion}}, Bindings {{len .TrafficRefs}})</h4>
          {{if .EvidenceStale}}
          <p class="stale-note">Evidence changed after the detailed report was written; review updated captures.</p>
          {{end}}
          {{if .TrafficRefs}}
          <ul class="ref-list">
            {{range .TrafficRefs}}
            <li>
              <strong>Evidence #{{.ID}} ({{.Role}})</strong>:
              <span class="mono">{{.Method}} {{.URL}}</span>
              (HTTP {{.Status}}){{if .Note}} - {{.Note}}{{end}}
            </li>
            {{end}}
          </ul>
          {{end}}
        </div>
        {{end}}
      </div>
    </article>
    {{end}}
    {{end}}
  </main>

  <footer class="report-footer">
    <span>Kudeta Executive Vulnerability Report</span>
    <span>Generated at {{.GeneratedAt}}</span>
  </footer>
</div>
</body>
</html>
`))

// FindingsHTML renders a self-contained HTML5 executive report from findings.
func FindingsHTML(fs []*db.DBFinding, generatedAt time.Time) []byte {
	return FindingsHTMLWithAssets(fs, nil, generatedAt)
}

// FindingsHTMLWithAssets renders a self-contained HTML5 executive report with
// resolved anchored asset metadata and print-to-PDF CSS rules.
func FindingsHTMLWithAssets(fs []*db.DBFinding, assets map[int64]*db.Asset, generatedAt time.Time) []byte {
	items := sortForExport(fs)
	if generatedAt.IsZero() {
		generatedAt = time.Now().UTC()
	}

	data := htmlReportData{
		GeneratedAt: generatedAt.Format(timestampLayout),
		TotalCount:  len(items),
		Findings:    make([]htmlFindingView, 0, len(items)),
	}

	for i, f := range items {
		sevClass, sevLabel := normalizeHTMLSeverity(f.Severity)
		switch sevClass {
		case "critical":
			data.CriticalCount++
		case "high":
			data.HighCount++
		case "medium":
			data.MediumCount++
		case "low":
			data.LowCount++
		default:
			data.InfoCount++
		}

		validated := f.VerificationState == db.VerificationReproduced || f.VerificationState == db.VerificationFixed
		if validated {
			data.VerifiedCount++
		}

		receiptValid, receiptReason, receiptRefs := parseHTMLVerificationReceipt(f.VerificationReceipt)
		trafficRefs := make([]htmlTrafficRefView, 0, len(f.TrafficBindings))
		for _, b := range f.TrafficBindings {
			trafficRefs = append(trafficRefs, htmlTrafficRefView{
				ID:     b.ID,
				Role:   nz(strings.TrimSpace(b.Role), "supporting"),
				Method: strings.TrimSpace(b.Snapshot.Method),
				URL:    strings.TrimSpace(b.Snapshot.URL),
				Status: b.Snapshot.Status,
				Note:   strings.TrimSpace(b.Note),
			})
		}

		foundAt := ""
		if !f.CreatedAt.IsZero() {
			foundAt = f.CreatedAt.Format(timestampLayout)
		}

		cvssScore := ""
		if f.CVSSScore != nil && !math.IsNaN(*f.CVSSScore) && !math.IsInf(*f.CVSSScore, 0) && *f.CVSSScore >= 0 && *f.CVSSScore <= 10 {
			cvssScore = strconv.FormatFloat(*f.CVSSScore, 'f', 1, 64)
		}

		data.Findings = append(data.Findings, htmlFindingView{
			Index:                 i + 1,
			ID:                    f.ID,
			Title:                 findingTitle(f.Name, f.VulnClass),
			SeverityClass:         sevClass,
			SeverityLabel:         sevLabel,
			CVSSScore:             cvssScore,
			CVSSVector:            strings.TrimSpace(f.CVSSVector),
			CWEID:                 strings.TrimSpace(f.CWEID),
			VulnClass:             strings.TrimSpace(f.VulnClass),
			TriageStatus:          nz(strings.TrimSpace(f.Status), db.FindingPending),
			VerificationState:     nz(strings.TrimSpace(f.VerificationState), db.VerificationLegacy),
			VerificationLabel:     verificationLabel(f),
			VerificationValidated: validated,
			TaskDescription:       strings.TrimSpace(f.TaskDescription),
			FoundAt:               foundAt,
			Assets:                resolveHTMLAssets(f.AssetIDs, assets),
			Summary:               strings.TrimSpace(f.Summary),
			Evidence:              strings.TrimSpace(f.Evidence),
			Report:                strings.TrimSpace(f.Report),
			ReceiptValid:          receiptValid,
			ReceiptReason:         receiptReason,
			ReceiptRefs:           receiptRefs,
			EvidenceVersion:       f.EvidenceVersion,
			EvidenceStale:         strings.TrimSpace(f.Report) != "" && f.EvidenceVersion != f.ReportEvidenceVersion,
			TrafficRefs:           trafficRefs,
		})
	}

	return renderFindingsHTML(findingsHTMLTmpl, data)
}

func renderFindingsHTML(tmpl *template.Template, data htmlReportData) []byte {
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		log.Printf("[report] findings html template execute: %v", err)
		return []byte(`<!DOCTYPE html><html lang="en"><head><meta charset="utf-8"><title>Kudeta Executive Security Report</title></head><body><p>Failed to render executive HTML report.</p></body></html>`)
	}
	return buf.Bytes()
}

func normalizeHTMLSeverity(sev string) (className, label string) {
	switch strings.ToLower(strings.TrimSpace(sev)) {
	case "critical":
		return "critical", "CRITICAL"
	case "high":
		return "high", "HIGH"
	case "medium":
		return "medium", "MEDIUM"
	case "low":
		return "low", "LOW"
	default:
		return "info", "INFO"
	}
}

func resolveHTMLAssets(assetIDs []int64, assets map[int64]*db.Asset) []htmlAssetView {
	if len(assetIDs) == 0 {
		return nil
	}
	seen := make(map[int64]bool, len(assetIDs))
	out := make([]htmlAssetView, 0, len(assetIDs))
	for _, id := range assetIDs {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		if a := assets[id]; a != nil {
			out = append(out, htmlAssetView{
				Type:  strings.TrimSpace(a.Type),
				Label: htmlAssetLabel(a),
			})
			continue
		}
		out = append(out, htmlAssetView{
			Type:  "asset",
			Label: "#" + strconv.FormatInt(id, 10),
		})
	}
	return out
}

func htmlAssetLabel(a *db.Asset) string {
	switch {
	case a.URL != "":
		if a.Method != "" {
			return strings.TrimSpace(a.Method) + " " + strings.TrimSpace(a.URL)
		}
		return strings.TrimSpace(a.URL)
	case a.Domain != "":
		if a.Port != nil && *a.Port > 0 {
			return net.JoinHostPort(strings.TrimSpace(a.Domain), strconv.Itoa(*a.Port))
		}
		return strings.TrimSpace(a.Domain)
	case a.IP != "":
		if a.Port != nil && *a.Port > 0 {
			return net.JoinHostPort(strings.TrimSpace(a.IP), strconv.Itoa(*a.Port))
		}
		return strings.TrimSpace(a.IP)
	case a.AppName != "":
		return strings.TrimSpace(a.AppName)
	case a.BundleID != "":
		return strings.TrimSpace(a.BundleID)
	case a.ServiceName != "":
		return strings.TrimSpace(a.ServiceName)
	case a.RootDomain != "":
		return strings.TrimSpace(a.RootDomain)
	default:
		return fmt.Sprintf("#%d", a.ID)
	}
}

func parseHTMLVerificationReceipt(raw json.RawMessage) (valid bool, reason string, refs []htmlVerificationRefView) {
	if len(raw) == 0 {
		return false, "", nil
	}
	var receipt struct {
		Valid  bool   `json:"valid"`
		Reason string `json:"reason"`
		Proof  []struct {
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
	if json.Unmarshal(raw, &receipt) != nil {
		return false, "", nil
	}
	for _, r := range receipt.Proof {
		refs = append(refs, htmlVerificationRefView{
			Kind:       "proof",
			TrafficID:  r.TrafficID,
			SnapshotID: r.SnapshotID,
			Status:     r.Status,
			RespHash:   r.RespHash,
			Truncated:  r.Truncated,
		})
	}
	for _, r := range receipt.Baseline {
		refs = append(refs, htmlVerificationRefView{
			Kind:       "baseline",
			TrafficID:  r.TrafficID,
			SnapshotID: r.SnapshotID,
			Status:     r.Status,
			RespHash:   r.RespHash,
			Truncated:  r.Truncated,
		})
	}
	return receipt.Valid, strings.TrimSpace(receipt.Reason), refs
}
