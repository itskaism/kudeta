// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTaskTemplateCRUDAndNameNormalization(t *testing.T) {
	d := openTaskDB(t)
	name := fmt.Sprintf("Template %d", time.Now().UnixNano())
	created, err := d.CreateTaskTemplate(TaskTemplateInput{
		Name:        "  " + strings.ReplaceAll(name, " ", "   ") + "  ",
		Description: "  description  ",
		Goal:        "  goal  ",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DeleteTaskTemplate(created.ID) })
	if created.Name != name || created.Description != "description" || created.Goal != "goal" {
		t.Fatalf("template not normalized: %+v", created)
	}
	if created.InterceptRules == nil {
		t.Fatal("nil rules should decode as an empty slice")
	}
	if _, err := d.CreateTaskTemplate(TaskTemplateInput{
		Name: strings.ToUpper(name), Description: "dup", Goal: "dup",
	}); !errors.Is(err, ErrTaskTemplateNameConflict) {
		t.Fatalf("duplicate error=%v", err)
	}

	if got, err := d.GetTaskTemplate(created.ID); err != nil || got == nil || got.Name != name {
		t.Fatalf("get=%+v err=%v", got, err)
	}
	listed, err := d.ListTaskTemplates()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, template := range listed {
		found = found || template.ID == created.ID
	}
	if !found {
		t.Fatal("created template missing from list")
	}

	newName := name + " updated"
	updated, err := d.UpdateTaskTemplate(created.ID, TaskTemplateInput{
		Name: newName, Description: "new description", Goal: "new goal",
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != newName || updated.Description != "new description" || updated.Goal != "new goal" {
		t.Fatalf("update=%+v", updated)
	}
	if _, err := d.CreateTaskTemplate(TaskTemplateInput{Name: "", Description: "x", Goal: "y"}); !errors.Is(err, ErrTaskTemplateInvalid) {
		t.Fatalf("empty name error=%v", err)
	}
	if deleted, err := d.DeleteTaskTemplate(created.ID); err != nil || !deleted {
		t.Fatalf("delete=%v err=%v", deleted, err)
	}
	if deleted, err := d.DeleteTaskTemplate(created.ID); err != nil || deleted {
		t.Fatalf("second delete=%v err=%v", deleted, err)
	}
}

func TestTaskTemplatePatchValidationAndComposition(t *testing.T) {
	d := openTaskDB(t)
	created, err := d.CreateTaskTemplate(TaskTemplateInput{
		Name:        fmt.Sprintf("Compose %d", time.Now().UnixNano()),
		Description: "initial",
		Goal:        "initial",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DeleteTaskTemplate(created.ID) })

	if _, err := d.PatchTaskTemplate(created.ID, TaskTemplatePatch{}); !errors.Is(err, ErrTaskTemplateInvalid) {
		t.Fatalf("empty patch error=%v", err)
	}
	if _, err := d.PatchTaskTemplate(created.ID, TaskTemplatePatch{Name: new("  ")}); !errors.Is(err, ErrTaskTemplateInvalid) {
		t.Fatalf("blank patch name error=%v", err)
	}
	if _, err := d.PatchTaskTemplate(1<<62, TaskTemplatePatch{Goal: new("g")}); !errors.Is(err, ErrTaskTemplateNotFound) {
		t.Fatalf("missing patch error=%v", err)
	}

	description := "from concurrent patch"
	goal := "from concurrent patch"
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wait sync.WaitGroup
	for _, patch := range []TaskTemplatePatch{{Description: &description}, {Goal: &goal}} {
		patch := patch
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			_, err := d.PatchTaskTemplate(created.ID, patch)
			errs <- err
		}()
	}
	close(start)
	wait.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	got, err := d.GetTaskTemplate(created.ID)
	if err != nil || got == nil || got.Description != description || got.Goal != goal {
		t.Fatalf("disjoint patches lost: %+v err=%v", got, err)
	}

	category, err := d.CreateTaskCategory(fmt.Sprintf("Template Category %d", time.Now().UnixNano()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DeleteTaskCategory(category.ID) })
	rules := []TaskInterceptRuleInput{{Enabled: true, Action: "allow", Kind: "fuzzy_domain", Pattern: "*.test"}}
	patched, err := d.PatchTaskTemplate(created.ID, TaskTemplatePatch{
		CategoryID: &category.ID, SetCategoryID: true,
		InterceptRules: rules, SetInterceptRules: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if patched.CategoryID == nil || *patched.CategoryID != category.ID || len(patched.InterceptRules) != 1 {
		t.Fatalf("category/rules patch=%+v", patched)
	}
	cleared, err := d.PatchTaskTemplate(created.ID, TaskTemplatePatch{SetCategoryID: true})
	if err != nil || cleared.CategoryID != nil {
		t.Fatalf("category clear=%+v err=%v", cleared, err)
	}
}
