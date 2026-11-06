// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestNormalizeTaskCompanyIDsKeepsFirstOrder(t *testing.T) {
	got, err := NormalizeTaskCompanyIDs([]int64{4, 2, 4, 7, 2})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int64{4, 2, 7}; !reflect.DeepEqual(got, want) {
		t.Fatalf("normalized ids=%v, want %v", got, want)
	}
	if out, err := NormalizeTaskCompanyIDs(nil); err != nil || out != nil {
		t.Fatalf("empty input returned %v, %v", out, err)
	}
}

func TestNormalizeTaskCompanyIDsRejectsNonPositive(t *testing.T) {
	for _, id := range []int64{0, -3} {
		if _, err := NormalizeTaskCompanyIDs([]int64{1, id}); !errors.Is(err, ErrTaskCompanyIDsInvalid) {
			t.Fatalf("id %d error=%v, want ErrTaskCompanyIDsInvalid", id, err)
		}
	}
}

func TestCreateTaskValidatesSourceCountBeforeBegin(t *testing.T) {
	// A zero-value DB has no pool, so reaching Begin would panic; validation
	// must finish first.
	ids := make([]int64, MaxTaskSourceCount+1)
	for index := range ids {
		ids[index] = int64(index + 1)
	}
	_, err := (&DB{}).CreateTaskWithOptions("child", "goal", TaskCreateOptions{SourceTaskIDs: ids})
	if err == nil || !strings.Contains(err.Error(), "too many source tasks") {
		t.Fatalf("oversized source list error=%v", err)
	}
}

func TestCreateTaskValidatesCompanyCountBeforeBegin(t *testing.T) {
	ids := make([]int64, MaxTaskCompanyCount+1)
	for index := range ids {
		ids[index] = int64(index + 1)
	}
	_, err := (&DB{}).CreateTaskWithOptions("child", "goal", TaskCreateOptions{CompanyIDs: ids})
	if !errors.Is(err, ErrTaskCompanyIDsInvalid) {
		t.Fatalf("oversized company list error=%v", err)
	}
}
