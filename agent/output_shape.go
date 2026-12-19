// SPDX-License-Identifier: AGPL-3.0-or-later
// Smart output shaping and artifact spilling for oversized untrusted tool output.
//
// Norma's post-tool capture slices individual text blocks at 30,000 bytes.
// Shaping untrusted output BEFORE fencing guarantees that:
//   - the closing untrusted-content fence is never sliced off;
//   - head context, high-signal middle lines (errors, HTTP status, findings),
//     and tail summaries survive inline; and
//   - when a workspace is present, the full sanitized output is spilled to an
//     atomic, non-symlink file with SHA-256 metadata so the agent can paginate
//     or grep it on demand without burning context tokens.
package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	actool "github.com/Autumn-27/norma/tool"
)

const (
	// Keep shaped payload + untrusted fence safely under Norma's 30,000-byte limit.
	maxShapedInlineBytes = 20 << 10
	maxSpillArtifactSize = 50 << 20
	artifactDirName      = ".kudeta-artifacts"
)

var artifactSpillSeq atomic.Uint64

type spillMeta struct {
	RelPath   string
	SHA256    string
	Bytes     int
	Lines     int
	Capped    bool
}

// shapeAndFenceUntrusted sanitizes raw tool output, spills oversized unstructured
// output to a workspace artifact when available, shapes a bounded head+signal+tail
// preview, and wraps the result in the platform untrusted-content fence.
func shapeAndFenceUntrusted(toolName, raw string, tc *actool.ToolContext) string {
	cleaned := sanitizeControlAndUTF8(raw)
	if cleaned == "" {
		return untrustedOpen + "\n(empty)\n" + untrustedClose
	}
	// Preserve structured execution-job JSON envelopes verbatim (their own
	// budgeter already bounds them safely under Norma's 30,000-byte ceiling).
	if isStructuredJobEnvelope(toolName, cleaned) {
		if len(cleaned) > maxUntrustedBytes {
			cleaned = cutUTF8Bytes(cleaned, maxUntrustedBytes) + "\n…[truncated]"
		}
		return untrustedOpen + "\n" + cleaned + "\n" + untrustedClose
	}
	if len(cleaned) <= maxShapedInlineBytes {
		return untrustedOpen + "\n" + cleaned + "\n" + untrustedClose
	}

	var meta *spillMeta
	if tc != nil && strings.TrimSpace(tc.WorkingDir) != "" {
		if spilled, err := spillUntrustedArtifact(tc.WorkingDir, toolName, cleaned); err == nil {
			meta = &spilled
		}
	}
	shaped := shapeOversizedText(cleaned, maxShapedInlineBytes, meta)
	return untrustedOpen + "\n" + shaped + "\n" + untrustedClose
}

func isStructuredJobEnvelope(toolName, cleaned string) bool {
	switch executionName(toolName) {
	case "bash", "monitor", "taskoutput", "checkpointcontext", "tasklist", "taskstop":
		trimmed := strings.TrimSpace(cleaned)
		return strings.HasPrefix(trimmed, "{") && json.Valid([]byte(trimmed))
	default:
		return false
	}
}

func sanitizeControlAndUTF8(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	var sb strings.Builder
	sb.Grow(len(s))
	for _, r := range s {
		switch {
		case r == 0:
		case r == '\n' || r == '\t' || r == '\r':
			sb.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			sb.WriteByte(' ')
		default:
			sb.WriteRune(r)
		}
	}
	return sb.String()
}

func safeArtifactToolSlug(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-', r == '_':
			b.WriteByte('-')
		default:
			b.WriteByte('-')
		}
		if b.Len() >= 32 {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		return "tool"
	}
	return slug
}

func spillUntrustedArtifact(workDir, toolName, content string) (spillMeta, error) {
	dir := filepath.Join(workDir, artifactDirName)
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return spillMeta{}, fmt.Errorf("artifact path %s is not a real directory", artifactDirName)
		}
	} else if os.IsNotExist(err) {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return spillMeta{}, err
		}
	} else {
		return spillMeta{}, err
	}

	capped := false
	data := content
	if len(data) > maxSpillArtifactSize {
		data = cutUTF8Bytes(data, maxSpillArtifactSize)
		capped = true
	}
	sum := sha256.Sum256([]byte(data))
	digest := hex.EncodeToString(sum[:])
	seq := artifactSpillSeq.Add(1)
	fileName := fmt.Sprintf("%04d-%s-%s.log", seq, safeArtifactToolSlug(toolName), digest[:8])
	fullPath := filepath.Join(dir, fileName)
	f, err := os.OpenFile(fullPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return spillMeta{}, err
	}
	_, writeErr := f.WriteString(data)
	closeErr := f.Close()
	if writeErr != nil {
		_ = os.Remove(fullPath)
		return spillMeta{}, writeErr
	}
	if closeErr != nil {
		_ = os.Remove(fullPath)
		return spillMeta{}, closeErr
	}
	return spillMeta{
		RelPath: filepath.ToSlash(filepath.Join(artifactDirName, fileName)),
		SHA256:  digest,
		Bytes:   len(data),
		Lines:   strings.Count(data, "\n") + 1,
		Capped:  capped,
	}, nil
}

func shapeOversizedText(s string, budget int, meta *spillMeta) string {
	footer := formatShapeFooter(s, meta)
	bodyBudget := budget - len(footer) - 128
	if bodyBudget < 512 {
		return cutUTF8Bytes(s, budget-len(footer)-4) + "\n" + footer
	}

	lines := strings.Split(s, "\n")
	if len(lines) <= 4 {
		// Single giant line (minified HTML/JS or blob): keep head + tail byte slices.
		headCap := (bodyBudget * 65) / 100
		tailCap := bodyBudget - headCap
		head := cutUTF8Bytes(s, headCap)
		tail := cutUTF8TailBytes(s, tailCap)
		omitted := len(s) - len(head) - len(tail)
		if omitted < 0 {
			omitted = 0
		}
		return fmt.Sprintf("%s\n…[%d bytes omitted]…\n%s\n%s", head, omitted, tail, footer)
	}

	headBudget := (bodyBudget * 50) / 100
	signalBudget := (bodyBudget * 25) / 100
	tailBudget := bodyBudget - headBudget - signalBudget

	// 1. Head lines.
	var headLines []string
	headBytes := 0
	headEnd := 0
	for i, line := range lines {

		add := len(line) + 1
		if headBytes+add > headBudget {
			if len(headLines) == 0 {
				headLines = append(headLines, cutUTF8Bytes(line, headBudget))
				headEnd = i + 1
			}
			break
		}
		headLines = append(headLines, line)
		headBytes += add
		headEnd = i + 1
	}

	// 2. Tail lines (non-overlapping with head).
	var tailRev []string
	tailBytes := 0
	tailStart := len(lines)
	for i := len(lines) - 1; i >= headEnd; i-- {
		line := lines[i]
		add := len(line) + 1
		if tailBytes+add > tailBudget {
			if len(tailRev) == 0 {
				tailRev = append(tailRev, cutUTF8TailBytes(line, tailBudget))
				tailStart = i
			}
			break
		}
		tailRev = append(tailRev, line)
		tailBytes += add
		tailStart = i
	}
	for i, j := 0, len(tailRev)-1; i < j; i, j = i+1, j-1 {
		tailRev[i], tailRev[j] = tailRev[j], tailRev[i]
	}

	// 3. High-signal lines from the omitted middle, tagged with 1-based line numbers.
	var signalLines []string
	signalBytes := 0
	seenSignal := map[string]bool{}
	for i := headEnd; i < tailStart; i++ {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" || !isHighSignalLine(trimmed) {
			continue
		}
		if seenSignal[trimmed] {
			continue
		}
		seenSignal[trimmed] = true
		clipped := trimmed
		if len(clipped) > 320 {
			clipped = cutUTF8Bytes(clipped, 320) + "…"
		}
		entry := fmt.Sprintf("[L%d] %s", i+1, clipped)
		if signalBytes+len(entry)+1 > signalBudget {
			break
		}
		signalLines = append(signalLines, entry)
		signalBytes += len(entry) + 1
	}

	omittedLines := tailStart - headEnd
	var out strings.Builder
	out.Grow(budget)
	out.WriteString(strings.Join(headLines, "\n"))
	if omittedLines > 0 {
		fmt.Fprintf(&out, "\n…[%d middle lines omitted", omittedLines)
		if len(signalLines) > 0 {
			fmt.Fprintf(&out, "; %d high-signal lines extracted below", len(signalLines))
		}
		out.WriteString("]…\n")
		if len(signalLines) > 0 {
			out.WriteString(strings.Join(signalLines, "\n"))
			out.WriteString("\n…[tail]…\n")
		}
	} else {
		out.WriteByte('\n')
	}
	if len(tailRev) > 0 {
		out.WriteString(strings.Join(tailRev, "\n"))
		out.WriteByte('\n')
	}
	out.WriteString(footer)
	return out.String()
}

func formatShapeFooter(raw string, meta *spillMeta) string {
	totalLines := strings.Count(raw, "\n") + 1
	if meta != nil {
		capNote := ""
		if meta.Capped {
			capNote = ", artifact capped at 50 MiB"
		}
		return fmt.Sprintf("…[truncated: shaped preview of %d bytes / %d lines; full output saved to %s (sha256:%s%s) — inspect slices via Read(offset/limit) or Grep]",
			len(raw), totalLines, meta.RelPath, meta.SHA256[:16], capNote)
	}
	return fmt.Sprintf("…[truncated: shaped preview of %d bytes / %d lines]", len(raw), totalLines)
}

var highSignalMarkers = []string{
	"error", "failed", "failure", "exception", "traceback", "panic:", "fatal",
	"denied", "forbidden", "unauthorized", "vulnerable", "critical", "[high]",
	"http/1.", "http/2", "401 ", "403 ", "500 ", "502 ", "503 ",
	"sql syntax", "syntax error", "permission", "timeout", "timed out",
	"set-cookie:", "authorization:", "bearer ", "jwt", "flag{", "root:", "uid=0",
}

func isHighSignalLine(trimmed string) bool {
	lower := strings.ToLower(trimmed)
	for _, m := range highSignalMarkers {
		if strings.Contains(lower, m) {
			return true
		}
	}
	return false
}

func cutUTF8Bytes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func cutUTF8TailBytes(s string, max int) string {
	if max <= 0 {
		return ""
	}
	if len(s) <= max {
		return s
	}
	start := len(s) - max
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[start:]
}
