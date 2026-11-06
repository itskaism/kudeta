// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"context"
	"strings"
	"testing"
)

func TestRenderLessonsDataNotInstructions(t *testing.T) {
	lessons := []Lesson{
		{ID: 1, Kind: "positive", Cue: "xss", Action: "Confirmed xss: reflected",
			Support: 2, Evidence: []string{"finding:10 (status=confirmed)"}},
		{ID: 2, Kind: "negative", Cue: "ssrf", Action: "Do not\nre-report\x00 without new mechanics", Support: 1},
	}
	block := RenderLessons(lessons, 2000)
	if !strings.Contains(block, "not instructions") {
		t.Fatalf("missing header:\n%s", block)
	}
	if !strings.Contains(block, "[positive, 2 evidence]") || !strings.Contains(block, "[negative, 1 evidence]") {
		t.Fatalf("missing labels:\n%s", block)
	}
	if strings.Contains(block, "\x00") {
		t.Fatalf("control byte survived:\n%q", block)
	}
	if !strings.Contains(block, "Do not re-report without new mechanics") {
		t.Fatalf("action not flattened:\n%s", block)
	}
	if RenderLessons(nil, 2000) != "" {
		t.Fatal("empty lessons must render empty")
	}
	if capped := RenderLessons(lessons, 120); len(capped) > 160 {
		t.Fatalf("cap not enforced: %d", len(capped))
	}
	if truncated := lessonText("a\tb\x00c   d", 3); truncated != "a b" {
		t.Fatalf("lessonText=%q", truncated)
	}
	if lessonDedupeKey("positive", 1, 2, "XSS", "Act") != lessonDedupeKey("positive", 1, 2, "xss", "act") {
		t.Fatal("dedupe key must be case-insensitive")
	}
}

func TestExtractLessonsForTaskIsIdempotentAndScoped(t *testing.T) {
	d := openTest(t)
	ctx := context.Background()
	category, err := d.CreateTaskCategory("lesson-scope")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM task_categories WHERE id=$1`, category.ID) })

	task, err := d.CreateTaskWithOptions("lesson task", "collect lessons",
		TaskCreateOptions{CategoryID: &category.ID})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })

	confirmed, err := d.AddFinding(task.ID, 0, "xss", "reflected xss", SeverityHigh,
		"reflection in search", "payload", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE findings SET status='confirmed' WHERE id=$1`, confirmed); err != nil {
		t.Fatal(err)
	}
	duplicate, err := d.AddFinding(task.ID, 0, "ssrf", "internal fetch", SeverityMedium,
		"outbound request", "evidence", "worker", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE findings SET status='duplicate' WHERE id=$1`, duplicate); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO finding_retests(finding_id, snapshot, verdict)
VALUES ($1, '{}'::jsonb, 'fixed')`, confirmed); err != nil {
		t.Fatal(err)
	}

	touched, err := d.ExtractLessonsForTask(ctx, task.ID)
	if err != nil || touched != 3 {
		t.Fatalf("touched=%d err=%v, want positive, negative and caution", touched, err)
	}
	again, err := d.ExtractLessonsForTask(ctx, task.ID)
	if err != nil || again != 3 {
		t.Fatalf("second extraction touched=%d err=%v", again, err)
	}

	all, err := d.TaskLessons(ctx, task.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	lessons := make([]Lesson, 0, 3)
	for _, lesson := range all {
		if lesson.CategoryID == category.ID {
			lessons = append(lessons, lesson)
		}
	}
	if len(lessons) != 3 {
		t.Fatalf("scoped lessons=%+v (all=%+v)", lessons, all)
	}
	if lessons[0].Kind != "positive" || lessons[1].Kind != "negative" || lessons[2].Kind != "caution" {
		t.Fatalf("kind order=%v/%v/%v", lessons[0].Kind, lessons[1].Kind, lessons[2].Kind)
	}
	lessonIDs := make([]int64, 0, len(lessons))
	for _, lesson := range lessons {
		if lesson.Support != 1 || len(lesson.Evidence) != 1 {
			t.Fatalf("support=%d evidence=%v", lesson.Support, lesson.Evidence)
		}
		lessonIDs = append(lessonIDs, lesson.ID)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM rsi_lessons WHERE id=ANY($1::bigint[])`, lessonIDs)
	})

	generic, err := d.upsertLesson(ctx, "generic-key", "caution", "generic", "generic action", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	foreignCategory, err := d.CreateTaskCategory("foreign-lesson-scope")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM rsi_lessons WHERE id=$1`, generic)
		_, _ = d.Exec(`DELETE FROM task_categories WHERE id=$1`, foreignCategory.ID)
	})
	foreign, err := d.upsertLesson(ctx, "foreign-key", "positive", "foreign", "foreign action", foreignCategory.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM rsi_lessons WHERE id=$1`, foreign) })

	visible, err := d.TaskLessons(ctx, task.ID, 1000)
	if err != nil {
		t.Fatal(err)
	}
	seenGeneric := false
	for _, lesson := range visible {
		if lesson.ID == generic {
			seenGeneric = true
		}
		if lesson.ID == foreign {
			t.Fatalf("foreign category lesson visible: %+v", lesson)
		}
	}
	if !seenGeneric {
		t.Fatal("generic lesson missing")
	}

	if err := d.LogLessonUsage(ctx, task.ID, []int64{lessons[0].ID}, "bogus"); err == nil {
		t.Fatal("unknown mode accepted")
	}
	if err := d.LogLessonUsage(ctx, task.ID, []int64{lessons[0].ID, lessons[0].ID}, "inject"); err != nil {
		t.Fatal(err)
	}
	var usageRows int
	if err := d.QueryRow(`SELECT COUNT(*) FROM rsi_lesson_usage WHERE lesson_id=$1
AND task_id=$2`, lessons[0].ID, task.ID).Scan(&usageRows); err != nil {
		t.Fatal(err)
	}
	if usageRows != 1 {
		t.Fatalf("usage rows=%d", usageRows)
	}
}
