// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"context"
	"encoding/json"

	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/db"
)

// Task credentials remember test accounts for one task. Accounts declared by
// the human (for example a program-provided alias) must be reused, and accounts
// the agent registers must be saved before context rolls over. Both handlers
// guard a nil store like the asset tools do.

func (t *ToolSet) saveTaskCredential() actool.CoreTool {
	return writeTool(
		"save_task_credential",
		"Record (or update) a test account for this task's target. ALWAYS call this immediately after registering an account on the target, with the exact username and password you chose, so the account is not lost. Also use it to update a known account whose password changed. Same (domain, username) is overwritten in place, not duplicated.\n"+
			"Returns: {id, domain, username, source}.",
		obj(map[string]any{
			"domain":   str("domain or host the account belongs to (e.g. target.example.com)"),
			"username": str("login name / email used"),
			"password": str("the exact password that was set (required)"),
			"note":     str("optional context, e.g. which registration flow created it"),
		}, "domain", "username", "password"),
		func(_ context.Context, in json.RawMessage) (actool.Result, error) {
			var input struct {
				Domain   string `json:"domain"`
				Username string `json:"username"`
				Password string `json:"password"`
				Note     string `json:"note"`
			}
			if err := json.Unmarshal(in, &input); err != nil {
				return actool.Errorf("invalid input: " + err.Error()), nil
			}
			if t.ts == nil {
				return actool.Errorf("save_task_credential is not enabled: task store is not initialized"), nil
			}
			taskID, err := t.requireTaskID("save_task_credential")
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			credential, err := t.ts.UpsertTaskCredential(taskID, db.TaskCredentialInput{
				Domain: input.Domain, Username: input.Username, Password: input.Password,
				Source: "agent", Note: input.Note,
			})
			if err != nil {
				return actool.Errorf("save_task_credential failed: " + err.Error()), nil
			}
			return jsonResult(map[string]any{
				"id": credential.ID, "domain": credential.Domain,
				"username": credential.Username, "source": credential.Source,
			})
		})
}

func (t *ToolSet) listTaskCredentials() actool.CoreTool {
	return readTool(
		"list_task_credentials",
		"List this task's test accounts: user-declared accounts (e.g. program-provided aliases; a user-declared entry with an empty password means: register an account on that domain with a strong password, then record it via save_task_credential) plus accounts recorded by earlier runs. Check this BEFORE registering a new account, and use matching entries for authenticated testing.",
		obj(map[string]any{}),
		func(_ context.Context, _ json.RawMessage) (actool.Result, error) {
			if t.ts == nil {
				return actool.Errorf("list_task_credentials is not enabled: task store is not initialized"), nil
			}
			taskID, err := t.requireTaskID("list_task_credentials")
			if err != nil {
				return actool.Errorf(err.Error()), nil
			}
			list, err := t.ts.TaskCredentials(taskID)
			if err != nil {
				return actool.Errorf("list_task_credentials failed: " + err.Error()), nil
			}
			return jsonResult(map[string]any{"credentials": list})
		})
}

// requireTaskID returns the wired task id or looks it up from the store.
// Task-less callers get the tool-specific refusal. It does not mutate t.taskID
// so concurrent read-only calls remain race-free.
func (t *ToolSet) requireTaskID(name string) (int64, error) {
	if t.taskID > 0 {
		return t.taskID, nil
	}
	taskID, err := t.ts.TaskID()
	if err != nil || taskID <= 0 {
		return 0, errNotInTask(name)
	}
	return taskID, nil
}

type toolTaskError string

func (e toolTaskError) Error() string { return string(e) }

func errNotInTask(name string) error {
	return toolTaskError(name + " is only available inside a task")
}

// taskCredentialOverview renders the overview block. An empty user-side
// password becomes an explicit registration instruction rather than a
// half-entry.
func (t *ToolSet) taskCredentialOverview() []map[string]any {
	if t.ts == nil || t.taskID <= 0 {
		return nil
	}
	list, err := t.ts.TaskCredentials(t.taskID)
	if err != nil || len(list) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(list))
	for _, credential := range list {
		entry := map[string]any{
			"domain":   credential.Domain,
			"username": credential.Username,
			"source":   credential.Source,
		}
		if credential.Note != "" {
			entry["note"] = credential.Note
		}
		if credential.Password == "" {
			entry["instruction"] = "no password yet: register an account with this username on this domain (choose a strong unique password), then record it via save_task_credential"
		} else {
			entry["password"] = credential.Password
		}
		out = append(out, entry)
	}
	return out
}
