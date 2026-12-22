// SPDX-License-Identifier: AGPL-3.0-or-later

package report

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/itskaism/kudeta/db"
)

const (
	sarifSchemaURI  = "https://json.schemastore.org/sarif-2.1.0.json"
	sarifVersion    = "2.1.0"
	sarifToolName   = "Kudeta"
	sarifToolInfo   = "https://github.com/itskaism/kudeta"
)

type sarifLog struct {
	Schema  string     `json:"$schema"`
	Version string     `json:"version"`
	Runs    []sarifRun `json:"runs"`
}

type sarifRun struct {
	Tool        sarifTool         `json:"tool"`
	Invocations []sarifInvocation `json:"invocations,omitempty"`
	Results     []sarifResult     `json:"results"`
}

type sarifTool struct {
	Driver sarifDriver `json:"driver"`
}

type sarifDriver struct {
	Name           string      `json:"name"`
	InformationURI string      `json:"informationUri"`
	Rules          []sarifRule `json:"rules"`
}

type sarifRule struct {
	ID                   string                  `json:"id"`
	Name                 string                  `json:"name,omitempty"`
	ShortDescription     sarifMessage            `json:"shortDescription"`
	DefaultConfiguration sarifRuleConfiguration  `json:"defaultConfiguration"`
	Properties           map[string]any          `json:"properties,omitempty"`
}

type sarifRuleConfiguration struct {
	Level string `json:"level"`
}

type sarifInvocation struct {
	ExecutionSuccessful bool   `json:"executionSuccessful"`
	EndTimeUTC          string `json:"endTimeUtc,omitempty"`
}

type sarifResult struct {
	RuleID              string            `json:"ruleId"`
	Level               string            `json:"level"`
	Message             sarifMessage      `json:"message"`
	Locations           []sarifLocation   `json:"locations,omitempty"`
	PartialFingerprints map[string]string `json:"partialFingerprints,omitempty"`
	Properties          map[string]any    `json:"properties,omitempty"`
}

type sarifMessage struct {
	Text string `json:"text"`
}

type sarifLocation struct {
	PhysicalLocation sarifPhysicalLocation `json:"physicalLocation"`
}

type sarifPhysicalLocation struct {
	ArtifactLocation sarifArtifactLocation `json:"artifactLocation"`
}

type sarifArtifactLocation struct {
	URI string `json:"uri"`
}

type sarifProofRef struct {
	TrafficID  string `json:"traffic_id,omitempty"`
	SnapshotID string `json:"snapshot_id,omitempty"`
	Status     int    `json:"status,omitempty"`
	RespHash   string `json:"resp_hash,omitempty"`
	URL        string `json:"url,omitempty"`
	Truncated  bool   `json:"response_truncated,omitempty"`
}

var (
	reCWE   = regexp.MustCompile(`(?i)\bCWE-(\d{1,5})\b`)
	reOWASP = regexp.MustCompile(`(?i)\b(?:OWASP(?:\s+Top\s+10)?[\s:/-]*)?(A(?:0[1-9]|10)|API(?:0?[1-9]|10)):(20\d{2})\b`)
	// Match CVSS vector strings first so version prefixes like CVSS:3.1/... are
	// never mistaken for numeric scores.
	reCVSSVector       = regexp.MustCompile(`(?i)\bCVSS[:\s]+[0-9]+(?:\.[0-9]+)?(?:/[A-Za-z0-9._:-]+)+`)
	reCVSSVectorScore  = regexp.MustCompile(`(?i)\bCVSS[:\s]+[0-9]+(?:\.[0-9]+)?(?:/[A-Za-z0-9._:-]+)+\s*(?:[-,|)\]]\s*)*(?:(?:(?:\(\s*)?(?:(?:base|temporal|environmental|overall)\s+)?score\s*[:=]?\s*(10(?:\.0)?|[0-9](?:\.[0-9])?)\b)|(?:\(\s*(?:(?:critical|high|medium|low|none)\s*[,:-]\s*)?(10(?:\.0)?|[0-9]\.[0-9])\s*\)))`)
	reCVSSVersioned    = regexp.MustCompile(`(?i)\bCVSS\s*(?:v\d(?:\.\d)?|2\.0|3\.[01]|4\.0)(?:\s+(?:(?:base|temporal|environmental|overall)\s+)?score)?(?:\s*[:=]\s*|\s*\(\s*|\s+)(10(?:\.0)?|[0-9](?:\.[0-9])?)\b`)
	reCVSSKeywordScore = regexp.MustCompile(`(?i)\bCVSS\s+(?:(?:base|temporal|environmental|overall)\s+)?score(?:\s*[:=]\s*|\s*\(\s*|\s+)(10(?:\.0)?|[0-9](?:\.[0-9])?)\b`)
	reCVSS             = regexp.MustCompile(`(?i)\bCVSS(\s*[:=]\s*|\s*\(\s*|\s+)(10(?:\.0)?|[0-9](?:\.[0-9])?)\b`)
	reTargetURL        = regexp.MustCompile(`https?://[^\s<>"'\x60]+`)
)

// FindingsSARIF renders findings as a SARIF 2.1.0 JSON document.
func FindingsSARIF(fs []*db.DBFinding, now time.Time) ([]byte, error) {
	return FindingsSARIFWithAssets(fs, nil, now)
}

// FindingsSARIFWithAssets renders findings as SARIF 2.1.0 JSON using optional
// resolved asset metadata to enrich target artifact URIs.
func FindingsSARIFWithAssets(fs []*db.DBFinding, assets map[int64]*db.Asset, now time.Time) ([]byte, error) {
	items := sortForExport(fs)

	rules := make([]sarifRule, 0)
	ruleIdx := make(map[string]int)
	results := make([]sarifResult, 0, len(items))

	for _, f := range items {
		if f == nil {
			continue
		}
		structuredCWE := normalizeCWEID(f.CWEID)
		cwe := structuredCWE
		var cwes []string
		if structuredCWE != "" {
			cwes = []string{structuredCWE}
		} else {
			cwe = extractCWE(f.VulnClass, f.Name, f.Summary, f.Report)
			cwes = extractCWEs(f.VulnClass, f.Name, f.Summary, f.Report)
		}
		owasps := extractOWASPs(f.VulnClass, f.Name, f.Summary, f.Report)

		var (
			cvss    float64
			hasCVSS bool
		)
		if f.CVSSScore != nil && !math.IsNaN(*f.CVSSScore) && !math.IsInf(*f.CVSSScore, 0) && *f.CVSSScore >= 0 && *f.CVSSScore <= 10 {
			cvss = *f.CVSSScore
			hasCVSS = true
		} else {
			cvss, hasCVSS = extractCVSS(f.Summary, f.Report, f.Evidence)
		}
		cvssVector := strings.TrimSpace(f.CVSSVector)
		if cvssVector == "" {
			cvssVector = extractCVSSVector(f.Summary, f.Report, f.Evidence)
		}

		ruleID := sarifRuleID(f.VulnClass, cwe)
		level := sarifLevel(f.Severity)
		title := findingTitle(f.Name, f.VulnClass)
		secSev := sarifSecuritySeverity(f.Severity, cvss, hasCVSS)
		tags := sarifRuleTags(cwes, owasps, f.VulnClass)

		if idx, exists := ruleIdx[ruleID]; !exists {
			ruleProps := map[string]any{
				"tags":              tags,
				"security-severity": secSev,
			}
			if cwe != "" {
				ruleProps["cwe_id"] = cwe
			}
			if hasCVSS {
				ruleProps["cvss_score"] = cvss
			}
			if cvssVector != "" {
				ruleProps["cvss_vector"] = cvssVector
			}
			ruleIdx[ruleID] = len(rules)
			rules = append(rules, sarifRule{
				ID:               ruleID,
				Name:             nz(strings.TrimSpace(f.VulnClass), title),
				ShortDescription: sarifMessage{Text: nz(strings.TrimSpace(f.VulnClass), title)},
				DefaultConfiguration: sarifRuleConfiguration{
					Level: level,
				},
				Properties: ruleProps,
			})
		} else {
			if sarifLevelRank(level) < sarifLevelRank(rules[idx].DefaultConfiguration.Level) {
				rules[idx].DefaultConfiguration.Level = level
			}
			if curSev, _ := rules[idx].Properties["security-severity"].(string); higherSecuritySeverity(secSev, curSev) {
				rules[idx].Properties["security-severity"] = secSev
			}
			curTags, _ := rules[idx].Properties["tags"].([]string)
			rules[idx].Properties["tags"] = unionStringSlice(curTags, tags)
			if cwe != "" {
				if curCWE, _ := rules[idx].Properties["cwe_id"].(string); curCWE == "" {
					rules[idx].Properties["cwe_id"] = cwe
				}
			}
			if hasCVSS {
				curScore, hadScore := rules[idx].Properties["cvss_score"].(float64)
				if !hadScore || cvss > curScore {
					rules[idx].Properties["cvss_score"] = cvss
					if cvssVector != "" {
						rules[idx].Properties["cvss_vector"] = cvssVector
					}
				}
			}
			if cvssVector != "" {
				if curVec, _ := rules[idx].Properties["cvss_vector"].(string); curVec == "" {
					rules[idx].Properties["cvss_vector"] = cvssVector
				}
			}
		}

		uris := sarifLocationsForFinding(f, assets)
		locs := make([]sarifLocation, 0, len(uris))
		for _, uri := range uris {
			locs = append(locs, sarifLocation{
				PhysicalLocation: sarifPhysicalLocation{
					ArtifactLocation: sarifArtifactLocation{URI: uri},
				},
			})
		}

		proofRefs := sarifProofRefs(f)
		fingerprints := sarifFingerprints(f, ruleID, title, uris[0], proofRefs)

		msgText := title
		if summary := strings.TrimSpace(f.Summary); summary != "" && !strings.EqualFold(summary, title) {
			msgText = title + ": " + summary
		}

		props := map[string]any{
			"finding_id":         f.ID,
			"severity":           nz(strings.ToLower(strings.TrimSpace(f.Severity)), "info"),
			"status":             nz(strings.TrimSpace(f.Status), db.FindingPending),
			"verification_state": nz(strings.TrimSpace(f.VerificationState), db.VerificationLegacy),
			"proof_refs":         proofRefs,
		}
		if cwe != "" {
			props["cwe"] = cwe
			props["cwe_id"] = cwe
		}
		if hasCVSS {
			props["cvss"] = cvss
			props["cvss_score"] = cvss
		}
		if cvssVector != "" {
			props["cvss_vector"] = cvssVector
		}
		if f.VerifiedAt != nil && !f.VerifiedAt.IsZero() {
			props["verified_at"] = f.VerifiedAt.UTC().Format(time.RFC3339)
		}

		results = append(results, sarifResult{
			RuleID:              ruleID,
			Level:               level,
			Message:             sarifMessage{Text: msgText},
			Locations:           locs,
			PartialFingerprints: fingerprints,
			Properties:          props,
		})
	}

	inv := sarifInvocation{ExecutionSuccessful: true}
	if !now.IsZero() {
		inv.EndTimeUTC = now.UTC().Format(time.RFC3339)
	}
	doc := sarifLog{
		Schema:  sarifSchemaURI,
		Version: sarifVersion,
		Runs: []sarifRun{
			{
				Tool: sarifTool{
					Driver: sarifDriver{
						Name:           sarifToolName,
						InformationURI: sarifToolInfo,
						Rules:          rules,
					},
				},
				Invocations: []sarifInvocation{inv},
				Results:     results,
			},
		},
	}
	return json.MarshalIndent(doc, "", "  ")
}

func sarifLevel(severity string) string {
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "critical", "high":
		return "error"
	case "medium":
		return "warning"
	default:
		return "note"
	}
}

func sarifLevelRank(level string) int {
	switch level {
	case "error":
		return 0
	case "warning":
		return 1
	default:
		return 2
	}
}

func sarifSecuritySeverity(severity string, cvss float64, hasCVSS bool) string {
	if hasCVSS {
		return strconv.FormatFloat(cvss, 'f', 1, 64)
	}
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "critical":
		return "9.5"
	case "high":
		return "8.0"
	case "medium":
		return "5.5"
	case "low":
		return "2.5"
	default:
		return "1.0"
	}
}

func normalizeCWEID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if m := reCWE.FindStringSubmatch(s); len(m) == 2 {
		return "CWE-" + m[1]
	}
	if len(s) <= 5 {
		allDigits := true
		for i := 0; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				allDigits = false
				break
			}
		}
		if allDigits {
			return "CWE-" + s
		}
	}
	return strings.ToUpper(s)
}

func extractCVSSVector(fields ...string) string {
	for _, field := range fields {
		if m := reCVSSVector.FindString(field); m != "" {
			return strings.TrimRight(strings.TrimSpace(m), ".,;:!?)}\\]'\"`")
		}
	}
	return ""
}

func extractCWE(fields ...string) string {
	for _, field := range fields {
		if m := reCWE.FindStringSubmatch(field); len(m) == 2 {
			return "CWE-" + m[1]
		}
	}
	return ""
}

func extractCWEs(fields ...string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, field := range fields {
		for _, m := range reCWE.FindAllStringSubmatch(field, -1) {
			if len(m) != 2 {
				continue
			}
			cwe := "CWE-" + m[1]
			if !seen[cwe] {
				seen[cwe] = true
				out = append(out, cwe)
			}
		}
	}
	return out
}

func extractOWASPs(fields ...string) []string {
	var out []string
	seen := make(map[string]bool)
	for _, field := range fields {
		for _, m := range reOWASP.FindAllStringSubmatch(field, -1) {
			if len(m) != 3 {
				continue
			}
			tag := strings.ToLower(m[1]) + "-" + m[2]
			if !seen[tag] {
				seen[tag] = true
				out = append(out, tag)
			}
		}
	}
	return out
}

func extractCVSS(fields ...string) (float64, bool) {
	for _, field := range fields {
		if score, ok := extractCVSSFromText(field); ok {
			return score, true
		}
	}
	return 0, false
}

func extractCVSSFromText(field string) (float64, bool) {
	if field == "" {
		return 0, false
	}
	if score, ok := firstValidCVSSMatch(field, reCVSSVectorScore, []int{1, 2}); ok {
		return score, true
	}
	cleaned := reCVSSVector.ReplaceAllString(field, " ")
	if score, ok := firstValidCVSSMatch(cleaned, reCVSSVersioned, []int{1}); ok {
		return score, true
	}
	if score, ok := firstValidCVSSMatch(cleaned, reCVSSKeywordScore, []int{1}); ok {
		return score, true
	}
	for _, loc := range reCVSS.FindAllStringSubmatchIndex(cleaned, -1) {
		if len(loc) < 6 || loc[2] < 0 || loc[4] < 0 {
			continue
		}
		sep := cleaned[loc[2]:loc[3]]
		raw := cleaned[loc[4]:loc[5]]
		if !validCVSSScoreBoundary(cleaned, loc[5]) {
			continue
		}
		// Reject bare "CVSS 3.1" or "CVSS 4.0" version references without ":"/"="/score.
		if strings.TrimSpace(sep) == "" && isCVSSVersionLiteral(raw) {
			continue
		}
		if score, ok := parseCVSSScore(raw); ok {
			return score, true
		}
	}
	return 0, false
}

func firstValidCVSSMatch(s string, re *regexp.Regexp, groups []int) (float64, bool) {
	for _, loc := range re.FindAllStringSubmatchIndex(s, -1) {
		for _, g := range groups {
			startIdx, endIdx := g*2, g*2+1
			if endIdx >= len(loc) || loc[startIdx] < 0 {
				continue
			}
			if !validCVSSScoreBoundary(s, loc[endIdx]) {
				continue
			}
			if score, ok := parseCVSSScore(s[loc[startIdx]:loc[endIdx]]); ok {
				return score, true
			}
		}
	}
	return 0, false
}

func validCVSSScoreBoundary(s string, end int) bool {
	if end >= len(s) {
		return true
	}
	if s[end] == '/' {
		return false
	}
	if s[end] == '.' && end+1 < len(s) && s[end+1] >= '0' && s[end+1] <= '9' {
		return false
	}
	return true
}

func isCVSSVersionLiteral(raw string) bool {
	switch raw {
	case "2.0", "3.0", "3.1", "4.0":
		return true
	default:
		return false
	}
}

func parseCVSSScore(raw string) (float64, bool) {
	score, err := strconv.ParseFloat(raw, 64)
	if err != nil || score < 0 || score > 10 {
		return 0, false
	}
	return score, true
}

func higherSecuritySeverity(candidate, current string) bool {
	candVal, err := strconv.ParseFloat(candidate, 64)
	if err != nil {
		return false
	}
	curVal, err := strconv.ParseFloat(current, 64)
	if err != nil {
		return true
	}
	return candVal > curVal
}

func unionStringSlice(existing, incoming []string) []string {
	out := append([]string(nil), existing...)
	seen := make(map[string]bool, len(out))
	for _, item := range out {
		seen[item] = true
	}
	for _, item := range incoming {
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

func sarifRuleID(vulnClass, cwe string) string {
	vc := strings.TrimSpace(vulnClass)
	if vc != "" {
		if m := reCWE.FindStringSubmatch(vc); len(m) == 2 && strings.EqualFold(vc, "CWE-"+m[1]) {
			return "CWE-" + m[1]
		}
		if slug := slugifyRule(vc); slug != "" {
			return "kudeta/" + slug
		}
	}
	if cwe != "" {
		return cwe
	}
	return "kudeta/uncategorized"
}

func slugifyRule(s string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

func sarifRuleTags(cwes, owasps []string, vulnClass string) []string {
	tags := []string{"security"}
	for _, cwe := range cwes {
		if cwe != "" {
			tags = append(tags, "external/cwe/"+strings.ToLower(cwe))
		}
	}
	for _, owasp := range owasps {
		if owasp != "" {
			tags = append(tags, "external/owasp/"+owasp)
		}
	}
	if slug := slugifyRule(vulnClass); slug != "" {
		tags = append(tags, slug)
	}
	return unionStringSlice(nil, tags)
}

func sarifLocationsForFinding(f *db.DBFinding, assets map[int64]*db.Asset) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(raw string) {
		uri := strings.TrimRight(strings.TrimSpace(raw), ".,;:!?)}\\]'\"`")
		if uri == "" || seen[uri] {
			return
		}
		seen[uri] = true
		out = append(out, uri)
	}
	for _, b := range f.TrafficBindings {
		if b.Snapshot.URL != "" {
			add(b.Snapshot.URL)
		}
	}
	if len(assets) > 0 {
		for _, aid := range f.AssetIDs {
			a := assets[aid]
			if a == nil {
				continue
			}
			switch {
			case a.URL != "":
				add(a.URL)
			case a.Domain != "":
				if strings.Contains(a.Domain, "://") {
					add(a.Domain)
				} else {
					add("https://" + a.Domain)
				}
			case a.IP != "":
				host := a.IP
				if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
					host = "[" + host + "]"
				}
				if a.Port != nil && *a.Port > 0 {
					add(fmt.Sprintf("http://%s:%d", host, *a.Port))
				} else {
					add("http://" + host)
				}
			case a.BundleID != "":
				add("app://" + a.BundleID)
			case a.AppName != "":
				add("app://" + url.PathEscape(a.AppName))
			}
		}
	}
	for _, field := range []string{f.Evidence, f.Summary, f.Report} {
		for _, match := range reTargetURL.FindAllString(field, 4) {
			add(match)
		}
	}
	if len(out) == 0 {
		out = append(out, fmt.Sprintf("kudeta://finding/%d", f.ID))
	}
	return out
}

func sarifProofRefs(f *db.DBFinding) []sarifProofRef {
	out := make([]sarifProofRef, 0)
	seen := make(map[string]bool)

	var receipt struct {
		Proof []struct {
			TrafficID  string `json:"traffic_id"`
			SnapshotID string `json:"snapshot_id"`
			Status     int    `json:"status"`
			RespHash   string `json:"resp_hash"`
			Truncated  bool   `json:"response_truncated"`
		} `json:"proof"`
	}
	if len(f.VerificationReceipt) > 0 {
		if json.Unmarshal(f.VerificationReceipt, &receipt) == nil {
			for _, ref := range receipt.Proof {
				key := ref.SnapshotID + "|" + ref.TrafficID
				if seen[key] {
					continue
				}
				seen[key] = true
				out = append(out, sarifProofRef{
					TrafficID:  ref.TrafficID,
					SnapshotID: ref.SnapshotID,
					Status:     ref.Status,
					RespHash:   ref.RespHash,
					Truncated:  ref.Truncated,
				})
			}
		}
	}
	for _, b := range f.TrafficBindings {
		if b.Role != "proof" && b.Role != "" {
			continue
		}
		key := b.SnapshotID + "|" + b.Snapshot.SourceTrafficID
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, sarifProofRef{
			TrafficID:  b.Snapshot.SourceTrafficID,
			SnapshotID: b.SnapshotID,
			Status:     b.Snapshot.Status,
			RespHash:   b.Snapshot.RespHash,
			URL:        b.Snapshot.URL,
		})
	}
	return out
}

func sarifFingerprints(f *db.DBFinding, ruleID, title, primaryURI string, proofRefs []sarifProofRef) map[string]string {
	fp := make(map[string]string, 3)
	sum := sha256.Sum256([]byte(ruleID + "\x00" + title + "\x00" + primaryURI + "\x00" + strings.TrimSpace(f.Summary)))
	fp["kudeta/findingFingerprint/v1"] = hex.EncodeToString(sum[:])

	if ev := strings.TrimSpace(f.Evidence); ev != "" {
		evSum := sha256.Sum256([]byte(ev))
		fp["kudeta/evidenceSha256/v1"] = hex.EncodeToString(evSum[:])
	}
	var proofHashes []string
	for _, ref := range proofRefs {
		if ref.RespHash != "" {
			proofHashes = append(proofHashes, ref.RespHash)
		}
	}
	if len(proofHashes) > 0 {
		sort.Strings(proofHashes)
		pSum := sha256.Sum256([]byte(strings.Join(proofHashes, ",")))
		fp["kudeta/proofRespSha256/v1"] = hex.EncodeToString(pSum[:])
	}
	return fp
}
