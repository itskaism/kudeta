// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestTaskCategoryCRUDAndAssignment(t *testing.T) {
	d := openTaskDB(t)
	name := fmt.Sprintf("Category %d", time.Now().UnixNano())
	category, err := d.CreateTaskCategory("  " + strings.ReplaceAll(name, " ", "   ") + "  ")
	if err != nil {
		t.Fatal(err)
	}
	if category.Name != name || category.TaskCount != 0 {
		t.Fatalf("category=%+v", category)
	}
	if _, err := d.CreateTaskCategory(strings.ToUpper(name)); !errors.Is(err, ErrTaskCategoryNameConflict) {
		t.Fatalf("duplicate error=%v", err)
	}

	task, err := d.CreateTaskWithOptions("categorized", "goal", TaskCreateOptions{CategoryID: &category.ID})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
	loaded, err := d.GetTask(task.ID)
	if err != nil || loaded == nil || loaded.CategoryID == nil || *loaded.CategoryID != category.ID ||
		loaded.CategoryName != name {
		t.Fatalf("task category=%+v err=%v", loaded, err)
	}
	renamed, err := d.RenameTaskCategory(category.ID, name+" renamed")
	if err != nil || renamed.TaskCount != 1 {
		t.Fatalf("rename=%+v err=%v", renamed, err)
	}
	loaded, _ = d.GetTask(task.ID)
	if loaded.CategoryName != renamed.Name {
		t.Fatalf("task category name=%q", loaded.CategoryName)
	}
	if _, err := d.SetTaskCategory(task.ID, nil); err != nil {
		t.Fatal(err)
	}
	if loaded, _ = d.GetTask(task.ID); loaded.CategoryID != nil {
		t.Fatalf("clear left category=%v", loaded.CategoryID)
	}
	if _, err := d.SetTaskCategory(task.ID, &renamed.ID); err != nil {
		t.Fatal(err)
	}
	if deleted, err := d.DeleteTaskCategory(renamed.ID); err != nil || !deleted {
		t.Fatalf("delete=%v err=%v", deleted, err)
	}
	if loaded, _ = d.GetTask(task.ID); loaded.CategoryID != nil {
		t.Fatalf("category delete left id=%v", loaded.CategoryID)
	}
	if deleted, err := d.DeleteTaskCategory(renamed.ID); err != nil || deleted {
		t.Fatalf("second delete=%v err=%v", deleted, err)
	}
}

func TestCreateTaskCategoryValidationAndMissingCategory(t *testing.T) {
	d := openTaskDB(t)
	if _, err := d.CreateTaskCategory("   "); !errors.Is(err, ErrTaskCategoryInvalid) {
		t.Fatalf("empty name error=%v", err)
	}
	if _, err := d.CreateTaskCategory(strings.Repeat("x", MaxTaskCategoryNameRunes+1)); !errors.Is(err, ErrTaskCategoryInvalid) {
		t.Fatalf("long name error=%v", err)
	}
	missing := int64(1 << 62)
	description := fmt.Sprintf("missing-category-%d", time.Now().UnixNano())
	if _, err := d.CreateTaskWithOptions(description, "goal", TaskCreateOptions{CategoryID: &missing}); !errors.Is(err, ErrTaskCategoryNotFound) {
		t.Fatalf("missing category error=%v", err)
	}
	var leaked int
	if err := d.QueryRow(`SELECT count(*) FROM explorations WHERE description=$1`, description).Scan(&leaked); err != nil {
		t.Fatal(err)
	}
	if leaked != 0 {
		t.Fatalf("failed create leaked %d explorations", leaked)
	}
}

func TestSetTasksCategoryBatchMovesAndClears(t *testing.T) {
	d := openTaskDB(t)
	stamp := time.Now().UnixNano()
	category, err := d.CreateTaskCategory(fmt.Sprintf("Batch %d", stamp))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DeleteTaskCategory(category.ID) })
	ids := make([]int64, 0, 3)
	for index := range 3 {
		task, err := d.CreateTaskWithOptions(fmt.Sprintf("move-%d-%d", stamp, index), "goal", TaskCreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = d.DeleteTask(task.ID) })
		ids = append(ids, task.ID)
	}

	missing := int64(1 << 62)
	updated, moved, err := d.SetTasksCategory(append(append([]int64{}, ids...), missing), &category.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(updated) != len(ids) || moved == nil || moved.TaskCount != len(ids) {
		t.Fatalf("updated=%v moved=%+v", updated, moved)
	}
	for _, id := range ids {
		loaded, err := d.GetTask(id)
		if err != nil || loaded.CategoryID == nil || *loaded.CategoryID != category.ID {
			t.Fatalf("task %d not moved: %+v err=%v", id, loaded, err)
		}
	}
	updated, moved, err = d.SetTasksCategory(ids, nil)
	if err != nil || len(updated) != len(ids) || moved != nil {
		t.Fatalf("clear updated=%v moved=%+v err=%v", updated, moved, err)
	}
	for _, id := range ids {
		if loaded, _ := d.GetTask(id); loaded.CategoryID != nil {
			t.Fatalf("task %d still categorized", id)
		}
	}
}

func TestSetTasksCategoryRejectsBadBatchesAtomically(t *testing.T) {
	d := openTaskDB(t)
	task, err := d.CreateTaskWithOptions(fmt.Sprintf("reject-%d", time.Now().UnixNano()), "goal", TaskCreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.DeleteTask(task.ID) })

	missing := int64(1 << 62)
	if _, _, err := d.SetTasksCategory([]int64{task.ID}, &missing); !errors.Is(err, ErrTaskCategoryNotFound) {
		t.Fatalf("missing category error=%v", err)
	}
	if _, _, err := d.SetTasksCategory(nil, nil); !errors.Is(err, ErrTaskCategoryInvalid) {
		t.Fatalf("empty ids error=%v", err)
	}
	oversized := make([]int64, MaxTaskCategoryBatchSize+1)
	for index := range oversized {
		oversized[index] = task.ID
	}
	if _, _, err := d.SetTasksCategory(oversized, nil); !errors.Is(err, ErrTaskCategoryInvalid) {
		t.Fatalf("oversized batch error=%v", err)
	}
	if _, _, err := d.SetTasksCategory([]int64{0}, nil); !errors.Is(err, ErrTaskCategoryInvalid) {
		t.Fatalf("zero id error=%v", err)
	}
	if loaded, _ := d.GetTask(task.ID); loaded.CategoryID != nil {
		t.Fatalf("rejected batch mutated the task")
	}
}
