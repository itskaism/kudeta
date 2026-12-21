// SPDX-License-Identifier: AGPL-3.0-or-later
// OMP-parity ARIA snapshot compaction, unified-diff delta tracking, and
// screenshot inspect_image hints for isolated browser tools.
package agent

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

const (
	// snapshotCompactTrigger is the YAML snapshot size above which structural
	// compaction runs even if the full tool output still fits maxBytes.
	snapshotCompactTrigger = 10 << 10
	// defaultBrowserSnapshotMaxBytes keeps compacted browser responses safely
	// below shapeAndFenceUntrusted's 20 KiB inline cap so [ref=eN] handles are
	// never sliced off mid-tree.
	defaultBrowserSnapshotMaxBytes = 16 << 10
	// minDiffSnapshotBytes skips delta wrapping on tiny snapshots where a
	// full YAML tree is already shorter and easier to read than a diff header.
	minDiffSnapshotBytes = 512
	maxDiffCellBudget    = 250_000
)

var (
	snapshotURLRe       = regexp.MustCompile(`(?im)^\s*(?:-\s*)?(?:page\s+)?url:\s*(\S+)`)
	mdImageLinkPathRe   = regexp.MustCompile(`(?i)\[[^\]]*\]\(([^)\s]+?\.(?:png|jpe?g|webp))\)`)
	plainImagePathRe    = regexp.MustCompile(`(?i)(?:^|[\s"'` + "`" + `(=:])([^\s"'` + "`" + `()<>]+?\.(?:png|jpe?g|webp))(?:[\s"'` + "`" + `),.;:]|$)`)
	ariaBracketAttrRe   = regexp.MustCompile(`\[[^\]]+\]`)
	ariaRefMarkerRe     = regexp.MustCompile(`\[ref=[^\]]+\]`)
	ariaInteractiveRole = map[string]bool{
		"alert": true, "alertdialog": true, "button": true, "checkbox": true,
		"combobox": true, "dialog": true, "form": true, "heading": true,
		"link": true, "listbox": true, "menuitem": true, "menuitemcheckbox": true,
		"menuitemradio": true, "option": true, "radio": true, "searchbox": true,
		"slider": true, "spinbutton": true, "status": true, "switch": true,
		"tab": true, "textbox": true, "treeitem": true,
	}
	ariaEmptyLeafRole = map[string]bool{
		"generic": true, "none": true, "presentation": true,
		"paragraph": true, "text": true, "group": true, "region": true,
	}
)

type ariaNode struct {
	indent   int
	text     string
	children []*ariaNode
}

// extractYAMLBlock splits a browser result around its fenced ```yaml snapshot.
// When a "Page Snapshot:" marker is present, it prefers the YAML block after it.
func extractYAMLBlock(text string) (before, yamlBody, after string, ok bool) {
	searchFrom := 0
	if idx := strings.Index(text, "Page Snapshot:"); idx >= 0 {
		searchFrom = idx
	}
	openToken := "```yaml\n"
	openIdx := strings.Index(text[searchFrom:], openToken)
	if openIdx < 0 {
		openToken = "```yaml\r\n"
		openIdx = strings.Index(text[searchFrom:], openToken)
	}
	if openIdx < 0 && searchFrom > 0 {
		searchFrom = 0
		openToken = "```yaml\n"
		openIdx = strings.Index(text, openToken)
		if openIdx < 0 {
			openToken = "```yaml\r\n"
			openIdx = strings.Index(text, openToken)
		}
	}
	if openIdx < 0 {
		return "", "", "", false
	}
	fenceStart := searchFrom + openIdx
	bodyStart := fenceStart + len(openToken)
	rest := text[bodyStart:]

	// Find closing ``` at the start of a line.
	closeOffset := -1
	closeLen := 0
	pos := 0
	for pos <= len(rest) {
		nl := strings.IndexByte(rest[pos:], '\n')
		var line string
		var nextPos int
		if nl < 0 {
			line = rest[pos:]
			nextPos = len(rest) + 1
		} else {
			line = rest[pos : pos+nl]
			nextPos = pos + nl + 1
		}
		if strings.TrimSpace(line) == "```" {
			closeOffset = pos
			closeLen = len(line)
			break
		}
		if nl < 0 {
			break
		}
		pos = nextPos
	}
	if closeOffset < 0 {
		return "", "", "", false
	}
	body := strings.TrimRight(rest[:closeOffset], "\r\n")
	tailStart := bodyStart + closeOffset + closeLen
	return text[:fenceStart], body, text[tailStart:], true
}

func extractSnapshotURL(text string) string {
	m := snapshotURLRe.FindStringSubmatch(text)
	if len(m) != 2 {
		return ""
	}
	return strings.TrimSpace(m[1])
}

func isScreenshotBrowserTool(toolName string) bool {
	lower := strings.ToLower(strings.TrimSpace(toolName))
	return strings.Contains(lower, "screenshot") || strings.HasSuffix(lower, "__browser_start") || lower == "browser_start"
}

// compactBrowserSnapshot prunes empty and purely structural generic:/none:
// wrapper nodes from oversized Playwright YAML ARIA snapshots while keeping
// interactive [ref=eN] handles, headings, links, buttons, form controls,
// alerts/dialogs, and meaningful text intact so the 20 KiB untrusted fencer
// never slices off element handles.
func compactBrowserSnapshot(text string, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = defaultBrowserSnapshotMaxBytes
	}
	before, yamlBody, after, ok := extractYAMLBlock(text)
	if !ok {
		return text
	}
	if len(yamlBody) <= snapshotCompactTrigger && len(text) <= maxBytes {
		return text
	}
	overhead := len(before) + len(after) + len("```yaml\n\n```")
	yamlBudget := maxBytes - overhead
	if yamlBudget < 128 {
		yamlBudget = max(maxBytes/2, 128)
	}

	roots := parseARIATree(yamlBody)
	if len(roots) == 0 {
		return text
	}

	// Pass 1: lossless structural unwrapping (only ref-less generic/none/presentation
	// wrappers and empty static leaves). Every [ref=eN] and text node survives.
	pruned := pruneARIA(roots, false)
	rendered := renderARIA(pruned, 2, 64)
	if len(rendered) <= yamlBudget {
		return before + "```yaml\n" + rendered + "\n```" + after
	}

	// Pass 2a: tighten indentation while still preserving every surviving node.
	rendered = renderARIA(pruned, 1, 8)
	if len(rendered) <= yamlBudget {
		return before + "```yaml\n" + rendered + "\n```" + after
	}

	// Pass 2b: unwrap container-only generic/none/presentation wrappers that only
	// carry [ref=eN] with children and no text or clickable/state attributes.
	prunedContainers := pruneARIA(roots, true)
	rendered = renderARIA(prunedContainers, 1, 8)
	if len(rendered) <= yamlBudget {
		return before + "```yaml\n" + rendered + "\n```" + after
	}

	// Pass 3: shorten/collapse non-interactive static lines while preserving every
	// interactive [ref=eN] node, heading, alert, dialog, and control.
	rendered = compactStaticARIALines(rendered, yamlBudget)
	if len(rendered) <= yamlBudget {
		return before + "```yaml\n" + rendered + "\n```" + after
	}

	// Pass 4: line-boundary budget cap prioritizing interactive [ref=eN] lines.
	rendered = capARIALinesByPriority(rendered, yamlBudget)
	return before + "```yaml\n" + rendered + "\n```" + after
}

func parseARIATree(yamlBody string) []*ariaNode {
	rawLines := strings.Split(yamlBody, "\n")
	var roots []*ariaNode
	var stack []*ariaNode

	for _, raw := range rawLines {
		raw = strings.TrimRight(raw, "\r")
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		indent := leadingIndent(raw)
		node := &ariaNode{indent: indent, text: trimmed}
		for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
			stack = stack[:len(stack)-1]
		}
		if len(stack) == 0 {
			roots = append(roots, node)
		} else {
			parent := stack[len(stack)-1]
			parent.children = append(parent.children, node)
		}
		stack = append(stack, node)
	}
	return roots
}

func leadingIndent(line string) int {
	n := 0
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case ' ':
			n++
		case '\t':
			n += 2
		default:
			return n
		}
	}
	return n
}

func ariaRoleOf(trimmed string) string {
	rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
	if rest == "" {
		return ""
	}
	if strings.HasPrefix(rest, "/") {
		return ""
	}
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		if c == ' ' || c == '\t' || c == ':' || c == '[' || c == '"' || c == '\'' {
			return strings.ToLower(rest[:i])
		}
	}
	return strings.ToLower(rest)
}

func hasInlineContent(trimmed string) bool {
	rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
	if strings.ContainsAny(rest, `"'`) {
		return true
	}
	if colon := strings.IndexByte(rest, ':'); colon >= 0 {
		if strings.TrimSpace(rest[colon+1:]) != "" {
			return true
		}
	}
	return false
}

// isPureStructuralWrapper reports whether an ARIA line is a generic/none/presentation
// container with no accessible name, no inline text, and (unless allowRefContainer
// is true for a wrapper with children) no [ref=...] or interactive attributes.
func isPureStructuralWrapper(trimmed string, hasChildren, allowRefContainer bool) bool {
	if !strings.HasPrefix(trimmed, "-") {
		return false
	}
	if hasInlineContent(trimmed) {
		return false
	}
	role := ariaRoleOf(trimmed)
	if role != "generic" && role != "none" && role != "presentation" {
		return false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
	rest = strings.TrimSpace(strings.TrimSuffix(rest, ":"))
	afterRole := strings.TrimSpace(rest[len(role):])
	if afterRole == "" {
		return true
	}
	if !allowRefContainer || !hasChildren {
		return false
	}
	// When compacting aggressively, only unwrap generic/none containers whose
	// ONLY attribute is [ref=...] (never drop [cursor=pointer], [active], etc.).
	attrs := ariaBracketAttrRe.FindAllString(afterRole, -1)
	if len(attrs) == 0 {
		return false
	}
	leftover := strings.TrimSpace(ariaBracketAttrRe.ReplaceAllString(afterRole, ""))
	if leftover != "" {
		return false
	}
	for _, attr := range attrs {
		if !strings.HasPrefix(attr, "[ref=") {
			return false
		}
	}
	return true
}

func isEmptyStaticLeaf(trimmed string) bool {
	if !strings.HasPrefix(trimmed, "-") || hasInlineContent(trimmed) {
		return false
	}
	if strings.Contains(trimmed, "[") {
		return false
	}
	role := ariaRoleOf(trimmed)
	if !ariaEmptyLeafRole[role] {
		return false
	}
	rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
	rest = strings.TrimSpace(strings.TrimSuffix(rest, ":"))
	return strings.EqualFold(rest, role)
}

func pruneARIA(nodes []*ariaNode, allowRefContainer bool) []*ariaNode {
	if len(nodes) == 0 {
		return nil
	}
	out := make([]*ariaNode, 0, len(nodes))
	for _, n := range nodes {
		kids := pruneARIA(n.children, allowRefContainer)
		if isPureStructuralWrapper(n.text, len(kids) > 0, allowRefContainer) {
			if len(kids) > 0 {
				out = append(out, kids...)
			}
			continue
		}
		if len(kids) == 0 && isEmptyStaticLeaf(n.text) {
			continue
		}
		out = append(out, &ariaNode{
			indent:   n.indent,
			text:     n.text,
			children: kids,
		})
	}
	return out
}

func renderARIA(nodes []*ariaNode, indentStep, maxDepth int) string {
	var lines []string
	var walk func(list []*ariaNode, depth int)
	walk = func(list []*ariaNode, depth int) {
		pad := strings.Repeat(" ", min(depth, maxDepth)*indentStep)
		for _, n := range list {
			lines = append(lines, pad+n.text)
			if len(n.children) > 0 {
				walk(n.children, depth+1)
			}
		}
	}
	walk(nodes, 0)
	return strings.Join(lines, "\n")
}

func isPriorityARIALine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if ariaRefMarkerRe.MatchString(trimmed) {
		return true
	}
	return ariaInteractiveRole[ariaRoleOf(trimmed)]
}

func compactStaticARIALines(rendered string, budget int) string {
	lines := strings.Split(rendered, "\n")
	// Stage 1: shorten overly long static text lines.
	shortened := make([]string, len(lines))
	for i, line := range lines {
		if !isPriorityARIALine(line) && len(line) > 140 {
			shortened[i] = cutUTF8Bytes(line, 137) + "..."
		} else {
			shortened[i] = line
		}
	}
	joined := strings.Join(shortened, "\n")
	if len(joined) <= budget {
		return joined
	}

	// Stage 2: collapse consecutive runs of non-priority static lines while
	// keeping every interactive [ref=eN] line, heading, link, button, input,
	// alert, and dialog.
	var out []string
	omittedRun := 0
	flushOmitted := func() {
		if omittedRun > 0 {
			out = append(out, fmt.Sprintf("# ... (%d static lines omitted)", omittedRun))
			omittedRun = 0
		}
	}
	for _, line := range shortened {
		if isPriorityARIALine(line) {
			flushOmitted()
			out = append(out, line)
		} else {
			omittedRun++
		}
	}
	flushOmitted()
	return strings.Join(out, "\n")
}

func capARIALinesByPriority(rendered string, budget int) string {
	lines := strings.Split(rendered, "\n")
	const footerReserve = 64
	limit := budget - footerReserve
	if limit < 64 {
		limit = budget
	}
	var kept []string
	used := 0
	omitted := 0
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "# ...") {
			continue
		}
		add := len(line)
		if len(kept) > 0 {
			add++
		}
		if used+add > limit {
			omitted++
			continue
		}
		kept = append(kept, line)
		used += add
	}
	if omitted > 0 {
		kept = append(kept, fmt.Sprintf("# ... (compacted to fit budget; %d lines omitted)", omitted))
	}
	return strings.Join(kept, "\n")
}

type diffKind uint8

const (
	diffEqual diffKind = iota
	diffDelete
	diffInsert
)

type diffOp struct {
	kind    diffKind
	line    string
	oldLine int
	newLine int
}

// diffBrowserSnapshot compares two compacted snapshots for a browser session.
// On identical URL + snapshot, it returns a concise unchanged notice.
// On identical URL with small changes (delta strictly under 60% of curSnap),
// it returns a crisp unified diff delta. Otherwise it returns ("", false) so
// callers emit the full compacted snapshot.
func diffBrowserSnapshot(prevURL, prevSnap, curURL, curSnap string) (string, bool) {
	prevURL = strings.TrimSpace(prevURL)
	curURL = strings.TrimSpace(curURL)
	prevNorm := normalizeSnapshotText(prevSnap)
	curNorm := normalizeSnapshotText(curSnap)
	if prevURL == "" || curURL == "" || prevURL != curURL || prevNorm == "" || curNorm == "" {
		return "", false
	}
	if prevNorm == curNorm {
		return fmt.Sprintf("Snapshot unchanged (all previous [ref=eN] handles remain valid; URL: %s)", curURL), true
	}

	a := strings.Split(prevNorm, "\n")
	b := strings.Split(curNorm, "\n")
	ops, ok := computeLineDiffOps(a, b)
	if !ok {
		return "", false
	}
	hunks := formatUnifiedHunks(ops, 1)
	if len(hunks) == 0 {
		return fmt.Sprintf("Snapshot unchanged (all previous [ref=eN] handles remain valid; URL: %s)", curURL), true
	}
	delta := fmt.Sprintf(
		"Snapshot delta (unchanged lines omitted; full interactive refs preserved; URL: %s):\n```diff\n%s\n```",
		curURL,
		strings.Join(hunks, "\n"),
	)
	if len(delta)*100 >= len(curNorm)*60 {
		return "", false
	}
	return delta, true
}

func normalizeSnapshotText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Trim(s, "\n")
}

func computeLineDiffOps(a, b []string) ([]diffOp, bool) {
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}
	aMid := a[prefix : len(a)-suffix]
	bMid := b[prefix : len(b)-suffix]
	m, n := len(aMid), len(bMid)
	if m*n > maxDiffCellBudget {
		return nil, false
	}

	// Suffix LCS DP table: lcs[i][j] = LCS length of aMid[i:] and bMid[j:].
	stride := n + 1
	lcs := make([]int32, (m+1)*(n+1))
	for i := m - 1; i >= 0; i-- {
		row := i * stride
		nextRow := (i + 1) * stride
		for j := n - 1; j >= 0; j-- {
			if aMid[i] == bMid[j] {
				lcs[row+j] = lcs[nextRow+j+1] + 1
			} else if lcs[nextRow+j] >= lcs[row+j+1] {
				lcs[row+j] = lcs[nextRow+j]
			} else {
				lcs[row+j] = lcs[row+j+1]
			}
		}
	}

	ops := make([]diffOp, 0, len(a)+len(b))
	oldNo, newNo := 1, 1
	for i := 0; i < prefix; i++ {
		ops = append(ops, diffOp{kind: diffEqual, line: a[i], oldLine: oldNo, newLine: newNo})
		oldNo++
		newNo++
	}
	i, j := 0, 0
	for i < m || j < n {
		switch {
		case i < m && j < n && aMid[i] == bMid[j]:
			ops = append(ops, diffOp{kind: diffEqual, line: aMid[i], oldLine: oldNo, newLine: newNo})
			i++
			j++
			oldNo++
			newNo++
		case i < m && (j == n || lcs[(i+1)*stride+j] >= lcs[i*stride+j+1]):
			ops = append(ops, diffOp{kind: diffDelete, line: aMid[i], oldLine: oldNo, newLine: newNo})
			i++
			oldNo++
		default:
			ops = append(ops, diffOp{kind: diffInsert, line: bMid[j], oldLine: oldNo, newLine: newNo})
			j++
			newNo++
		}
	}
	for k := len(a) - suffix; k < len(a); k++ {
		ops = append(ops, diffOp{kind: diffEqual, line: a[k], oldLine: oldNo, newLine: newNo})
		oldNo++
		newNo++
	}
	return ops, true
}

func formatUnifiedHunks(ops []diffOp, contextLines int) []string {
	type span struct{ start, end int }
	var spans []span
	for i, op := range ops {
		if op.kind == diffEqual {
			continue
		}
		s := max(i-contextLines, 0)
		e := min(i+contextLines+1, len(ops))
		if len(spans) > 0 && s <= spans[len(spans)-1].end {
			if e > spans[len(spans)-1].end {
				spans[len(spans)-1].end = e
			}
		} else {
			spans = append(spans, span{start: s, end: e})
		}
	}
	if len(spans) == 0 {
		return nil
	}
	var out []string
	for _, sp := range spans {
		oldStart, newStart := 0, 0
		oldCount, newCount := 0, 0
		for idx := sp.start; idx < sp.end; idx++ {
			op := ops[idx]
			if oldStart == 0 {
				oldStart = op.oldLine
			}
			if newStart == 0 {
				newStart = op.newLine
			}
			switch op.kind {
			case diffEqual:
				oldCount++
				newCount++
			case diffDelete:
				oldCount++
			case diffInsert:
				newCount++
			}
		}
		out = append(out, fmt.Sprintf("@@ -%d,%d +%d,%d @@", oldStart, oldCount, newStart, newCount))
		for idx := sp.start; idx < sp.end; idx++ {
			op := ops[idx]
			switch op.kind {
			case diffEqual:
				out = append(out, " "+op.line)
			case diffDelete:
				out = append(out, "-"+op.line)
			case diffInsert:
				out = append(out, "+"+op.line)
			}
		}
	}
	return out
}

// appendScreenshotInspectHint appends an actionable inspect_image hint when a
// browser screenshot tool result references a saved local .png/.jpg/.webp path.
func appendScreenshotInspectHint(text string) string {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || strings.Contains(text, "inspect_image(path=") {
		return text
	}
	path := extractSavedScreenshotPath(text)
	if path == "" {
		return text
	}
	return strings.TrimRight(text, "\n") + fmt.Sprintf("\nVisual verification: call inspect_image(path=%q) to inspect this screenshot.", path)
}

func extractSavedScreenshotPath(text string) string {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "{") {
		var payload map[string]any
		if json.Unmarshal([]byte(trimmed), &payload) == nil {
			if okVal, exists := payload["ok"].(bool); exists && !okVal {
				return ""
			}
			for _, key := range []string{"path", "screenshot"} {
				if val, ok := payload[key].(string); ok {
					if clean := cleanLocalImagePath(val); clean != "" {
						return clean
					}
				}
			}
		}
	}
	for _, match := range mdImageLinkPathRe.FindAllStringSubmatch(text, -1) {
		if len(match) == 2 {
			if clean := cleanLocalImagePath(match[1]); clean != "" {
				return clean
			}
		}
	}
	for _, match := range plainImagePathRe.FindAllStringSubmatch(text, -1) {
		if len(match) == 2 {
			if clean := cleanLocalImagePath(match[1]); clean != "" {
				return clean
			}
		}
	}
	return ""
}

func cleanLocalImagePath(raw string) string {
	candidate := strings.TrimSpace(raw)
	candidate = strings.Trim(candidate, "\"'`()[]<>.,;:")
	if candidate == "" {
		return ""
	}
	lower := strings.ToLower(candidate)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "data:") || strings.HasPrefix(lower, "file://") {
		return ""
	}
	if !strings.HasSuffix(lower, ".png") && !strings.HasSuffix(lower, ".jpg") && !strings.HasSuffix(lower, ".jpeg") && !strings.HasSuffix(lower, ".webp") {
		return ""
	}
	return candidate
}
