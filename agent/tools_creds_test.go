// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"encoding/json"
	"testing"

	"github.com/itskaism/kudeta/db"
)

func TestListTaskCredentialsAcceptsEmptyInputAndStaysTaskBound(t *testing.T) {
	d := testDB(t)
	defer d.Close()
	owner, err := d.CreateTask("credential owner", "fixture", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(owner.ID)
	other, err := d.CreateTask("other credential owner", "fixture", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(other.ID)
	for _, fixture := range []struct {
		taskID int64
		user   string
	}{
		{owner.ID, "alice"},
		{other.ID, "bob"},
	} {
		if _, err := d.UpsertTaskCredential(fixture.taskID, db.TaskCredentialInput{
			Domain: "fixture.local", Username: fixture.user, Password: fixture.user + "-fixture-password", Source: "user",
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, fixture := range []struct {
		task *db.Task
		user string
	}{
		{owner, "alice"},
		{other, "bob"},
	} {
		tools := NewToolSet(d.Exploration(fixture.task.ExplorationID), "worker")
		tools.SetTaskID(fixture.task.ID)
		result, err := tools.listTaskCredentials().Call(t.Context(), json.RawMessage(`{}`), nil)
		if err != nil || result.IsError {
			t.Fatalf("valid no-argument credential call rejected: %s err=%v", result.Flatten(), err)
		}
		var accounts struct {
			Credentials []db.TaskCredential `json:"credentials"`
		}
		if err := json.Unmarshal([]byte(result.Flatten()), &accounts); err != nil {
			t.Fatal(err)
		}
		if len(accounts.Credentials) != 1 || accounts.Credentials[0].TaskID != fixture.task.ID || accounts.Credentials[0].Username != fixture.user {
			t.Fatalf("credential ownership boundary failed for task %d", fixture.task.ID)
		}
	}
}
