// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"fmt"
	"strings"
	"testing"
)

func buildBloatedPlaywrightSnapshot(url string, items int, wrapperDepth int) string {
	var sb strings.Builder
	sb.WriteString("### Page state\n")
	sb.WriteString("- Page URL: " + url + "\n")
	sb.WriteString("- Page Title: Control Panel\n")
	sb.WriteString("- Page Snapshot:\n")
	sb.WriteString("```yaml\n")
	sb.WriteString("- document [ref=e1]:\n")
	sb.WriteString("  - heading \"Control Panel\" [level=1] [ref=e2]\n")
	sb.WriteString("  - alert [ref=e3]: System status nominal\n")
	sb.WriteString("  - dialog \"Confirm\" [ref=e4]:\n")
	sb.WriteString("    - textbox \"Username\" [ref=e5]\n")
	sb.WriteString("    - combobox \"Role\" [ref=e6]\n")
	sb.WriteString("    - checkbox \"Remember\" [ref=e7]\n")
	ref := 8
	for i := 0; i < items; i++ {
		// Emit empty wrappers that add pure bloat.
		sb.WriteString("  - generic:\n")
		sb.WriteString("    - none:\n")
		sb.WriteString("      - presentation:\n")
		for d := 0; d < wrapperDepth; d++ {
			pad := strings.Repeat("  ", d+1)
			if d%2 == 0 {
				sb.WriteString(pad + "- generic:\n")
			} else {
				sb.WriteString(pad + "- none:\n")
			}
		}
		leafPad := strings.Repeat("  ", wrapperDepth+1)
		sb.WriteString(fmt.Sprintf("%s- link \"Item %d\" [ref=e%d]:\n", leafPad, i, ref))
		sb.WriteString(fmt.Sprintf("%s  - /url: /items/%d\n", leafPad, i))
		ref++
		sb.WriteString(fmt.Sprintf("%s- button \"Action %d\" [ref=e%d]\n", leafPad, i, ref))
		ref++
	}
	sb.WriteString("```\n")
	return sb.String()
}

func TestCompactBrowserSnapshotPrunesEmptyWrappersAndPreservesRefs(t *testing.T) {
	raw := buildBloatedPlaywrightSnapshot("https://example.com/panel", 35, 10)
	if len(raw) <= snapshotCompactTrigger {
		t.Fatalf("expected raw snapshot > %d bytes for test, got %d", snapshotCompactTrigger, len(raw))
	}
	compacted := compactBrowserSnapshot(raw, 16<<10)
	if len(compacted) >= len(raw) {
		t.Fatalf("expected compaction to shrink snapshot: raw=%d compacted=%d", len(raw), len(compacted))
	}
	if len(compacted) > 16<<10 {
		t.Fatalf("compacted snapshot exceeded 16 KiB budget: %d bytes", len(compacted))
	}
	if strings.Contains(compacted, "- none:") || strings.Contains(compacted, "- presentation:") {
		t.Fatalf("empty structural wrappers survived compaction:\n%s", compacted)
	}
	for _, want := range []string{
		`heading "Control Panel" [level=1] [ref=e2]`,
		`alert [ref=e3]: System status nominal`,
		`dialog "Confirm" [ref=e4]`,
		`textbox "Username" [ref=e5]`,
		`combobox "Role" [ref=e6]`,
		`checkbox "Remember" [ref=e7]`,
	} {
		if !strings.Contains(compacted, want) {
			t.Fatalf("compacted snapshot dropped %q", want)
		}
	}
	// Every interactive item ref (e8 .. e77) must survive.
	for ref := 8; ref < 8+35*2; ref++ {
		marker := fmt.Sprintf("[ref=e%d]", ref)
		if !strings.Contains(compacted, marker) {
			t.Fatalf("compacted snapshot dropped interactive handle %s", marker)
		}
	}
}

func TestCompactBrowserSnapshotBudgetPreservesInteractiveRefsOverStaticText(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("- Page URL: https://example.com/docs\n- Page Snapshot:\n```yaml\n")
	sb.WriteString("- document [ref=e1]:\n")
	sb.WriteString("  - heading \"Documentation\" [level=1] [ref=e2]\n")
	for i := 0; i < 160; i++ {
		sb.WriteString(fmt.Sprintf("  - generic [ref=e%d]:\n", 100+i))
		sb.WriteString("    - paragraph: " + strings.Repeat("lorem ipsum static filler content ", 5) + fmt.Sprintf("block-%d\n", i))
	}
	for i := 0; i < 15; i++ {
		sb.WriteString(fmt.Sprintf("  - button \"Submit %d\" [ref=e%d]\n", i, 500+i))
	}
	sb.WriteString("  - generic [ref=e999] [cursor=pointer]: Clickable badge\n")
	sb.WriteString("```\n")

	raw := sb.String()
	if len(raw) < 25<<10 {
		t.Fatalf("expected oversized snapshot > 25 KiB, got %d", len(raw))
	}
	const budget = 10 << 10
	compacted := compactBrowserSnapshot(raw, budget)
	if len(compacted) > budget {
		t.Fatalf("compacted snapshot exceeded %d byte budget: got %d", budget, len(compacted))
	}
	if !strings.Contains(compacted, `heading "Documentation" [level=1] [ref=e2]`) {
		t.Fatal("heading dropped during budget compaction")
	}
	if !strings.Contains(compacted, `[ref=e999] [cursor=pointer]: Clickable badge`) {
		t.Fatal("clickable generic node dropped during budget compaction")
	}
	for i := 0; i < 15; i++ {
		marker := fmt.Sprintf(`button "Submit %d" [ref=e%d]`, i, 500+i)
		if !strings.Contains(compacted, marker) {
			t.Fatalf("interactive button dropped during compaction: %s", marker)
		}
	}
}

func TestCompactBrowserSnapshotLeavesSmallAndNonYAMLUnchanged(t *testing.T) {
	small := "- Page URL: https://example.com\n- Page Snapshot:\n```yaml\n- generic:\n  - button \"OK\" [ref=e1]\n```\n"
	if got := compactBrowserSnapshot(small, 16<<10); got != small {
		t.Fatalf("small snapshot should remain untouched, got:\n%s", got)
	}
	plain := "Clicked element e1 successfully."
	if got := compactBrowserSnapshot(plain, 16<<10); got != plain {
		t.Fatalf("non-YAML output should remain untouched, got: %q", got)
	}
}

func TestDiffBrowserSnapshotUnchangedDeltaAndFallback(t *testing.T) {
	var baseLines []string
	baseLines = append(baseLines, `- document [ref=e1]:`)
	baseLines = append(baseLines, `  - heading "Orders" [level=1] [ref=e2]`)
	for i := 1; i <= 40; i++ {
		baseLines = append(baseLines, fmt.Sprintf(`  - button "Order #%02d" [ref=e%d]`, i, i+10))
	}
	baseLines = append(baseLines, `  - status [ref=e99]: Idle`)
	base := strings.Join(baseLines, "\n")

	t.Run("identical same URL", func(t *testing.T) {
		got, ok := diffBrowserSnapshot("https://example.com/orders", base, "https://example.com/orders", base)
		if !ok {
			t.Fatal("expected unchanged notice")
		}
		if !strings.Contains(got, "Snapshot unchanged") || !strings.Contains(got, "[ref=eN]") || !strings.Contains(got, "https://example.com/orders") {
			t.Fatalf("unexpected unchanged notice: %s", got)
		}
	})

	t.Run("small edit emits unified delta", func(t *testing.T) {
		modified := strings.Replace(base, `- status [ref=e99]: Idle`, `- status [ref=e99]: Saved`, 1)
		got, ok := diffBrowserSnapshot("https://example.com/orders", base, "https://example.com/orders", modified)
		if !ok {
			t.Fatal("expected unified delta for small change")
		}
		if !strings.Contains(got, "Snapshot delta (unchanged lines omitted; full interactive refs preserved") {
			t.Fatalf("missing delta header: %s", got)
		}
		if !strings.Contains(got, "-  - status [ref=e99]: Idle") || !strings.Contains(got, "+  - status [ref=e99]: Saved") {
			t.Fatalf("missing changed lines in unified diff:\n%s", got)
		}
		if len(got)*100 >= len(modified)*60 {
			t.Fatalf("delta should be < 60%% of full snapshot: delta=%d full=%d", len(got), len(modified))
		}
	})

	t.Run("large rewrite falls back to full snapshot", func(t *testing.T) {
		var rewritten []string
		for i := 1; i <= 42; i++ {
			rewritten = append(rewritten, fmt.Sprintf(`  - link "Completely new item %02d" [ref=e%d]`, i, i+200))
		}
		got, ok := diffBrowserSnapshot("https://example.com/orders", base, "https://example.com/orders", strings.Join(rewritten, "\n"))
		if ok || got != "" {
			t.Fatalf("expected full snapshot fallback for large rewrite, got ok=%v %q", ok, got)
		}
	})

	t.Run("URL change falls back to full snapshot", func(t *testing.T) {
		got, ok := diffBrowserSnapshot("https://example.com/orders", base, "https://example.com/settings", base)
		if ok || got != "" {
			t.Fatalf("URL change must not emit unchanged/delta, got ok=%v %q", ok, got)
		}
	})
}

func TestAppendScreenshotInspectHint(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		wantPath string
	}{
		{
			name:     "playwright markdown link",
			input:    "### Result\n- [Screenshot of viewport](browser-abc123/control.png)",
			wantPath: "browser-abc123/control.png",
		},
		{
			name:     "playwright prose path",
			input:    "Took the full page screenshot and saved it as /workspace/browser-xyz/login.webp.",
			wantPath: "/workspace/browser-xyz/login.webp",
		},
		{
			name:     "nodriver screenshot json",
			input:    `{"ok":true,"path":"/workspace/browser-xyz/12345.jpg","bytes":2048,"url":"https://example.com"}`,
			wantPath: "/workspace/browser-xyz/12345.jpg",
		},
		{
			name:     "nodriver start json",
			input:    `{"ok":true,"url":"https://example.com","title":"Home","screenshot":"/workspace/browser-xyz/start.png","screenshot_bytes":4096}`,
			wantPath: "/workspace/browser-xyz/start.png",
		},
		{
			name:     "remote image URL ignored",
			input:    "Loaded remote hero image https://cdn.example.com/banner.png successfully.",
			wantPath: "",
		},
		{
			name:     "nodriver error json ignored",
			input:    `{"ok":false,"error":"capture failed","path":"/workspace/browser-xyz/bad.png"}`,
			wantPath: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := appendScreenshotInspectHint(tc.input)
			if tc.wantPath == "" {
				if got != tc.input {
					t.Fatalf("expected no hint, got: %s", got)
				}
				return
			}
			want := fmt.Sprintf(`Visual verification: call inspect_image(path=%q) to inspect this screenshot.`, tc.wantPath)
			if !strings.Contains(got, want) {
				t.Fatalf("missing hint %q in:\n%s", want, got)
			}
			// Idempotent on second pass.
			if again := appendScreenshotInspectHint(got); again != got {
				t.Fatalf("hint was not idempotent:\n%s", again)
			}
		})
	}
}
