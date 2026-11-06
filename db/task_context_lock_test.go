// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"database/sql"
	"fmt"
	"testing"
	"time"
)

func TestTaskLLMMutationsLockTaskFirst(t *testing.T) {
	dsn := testDSN(t)
	d, err := Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()

	stamp := time.Now().UnixNano()
	first, err := d.SaveProfile(&LLMProfile{Name: fmt.Sprintf("order-a-%d", stamp), Format: "openai", Model: "a", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := d.SaveProfile(&LLMProfile{Name: fmt.Sprintf("order-b-%d", stamp), Format: "openai", Model: "b", APIKey: "k"})
	if err != nil {
		_ = d.DeleteProfile(first)
		t.Fatal(err)
	}
	task, err := d.CreateTaskWithOptions("lock order", "goal", TaskCreateOptions{LLMProfileIDs: []int64{first, second}})
	if err != nil {
		_ = d.DeleteProfile(first)
		_ = d.DeleteProfile(second)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.DeleteTask(task.ID)
		_ = d.DeleteProfile(first)
		_ = d.DeleteProfile(second)
	})

	replaceDB, replacePID := singleConnectionDB(t, dsn)
	blocker, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err := blocker.Exec(`SELECT id FROM tasks WHERE id=$1 FOR UPDATE`, task.ID); err != nil {
		t.Fatal(err)
	}
	replaceDone := make(chan error, 1)
	go func() { replaceDone <- replaceDB.ReplaceTaskLLMProfiles(task.ID, []int64{second, first}, second) }()
	if err := awaitBlock(d, replacePID, replaceDone); err != nil {
		t.Fatal(err)
	}
	requireProfilesUnlocked(t, d, first, second)
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := awaitResult(replaceDone); err != nil {
		t.Fatalf("replace chain: %v", err)
	}

	deleteDB, deletePID := singleConnectionDB(t, dsn)
	blocker, err = d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err := blocker.Exec(`SELECT id FROM tasks WHERE id=$1 FOR UPDATE`, task.ID); err != nil {
		t.Fatal(err)
	}
	deleteDone := make(chan error, 1)
	go func() { deleteDone <- deleteDB.DeleteProfile(second) }()
	if err := awaitBlock(d, deletePID, deleteDone); err != nil {
		t.Fatal(err)
	}
	requireProfilesUnlocked(t, d, second)
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := awaitResult(deleteDone); err != nil {
		t.Fatalf("delete profile: %v", err)
	}

	loaded, err := d.GetTask(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ActiveLLMProfileID == nil || *loaded.ActiveLLMProfileID != first {
		t.Fatalf("successor not selected: %+v", loaded)
	}
}

func TestDeleteProfileLocksReferencesBeforeProfile(t *testing.T) {
	dsn := testDSN(t)

	t.Run("agent", func(t *testing.T) {
		d, err := Open(dsn)
		if err != nil {
			t.Skipf("postgres unavailable (%v)", err)
		}
		defer d.Close()
		stamp := time.Now().UnixNano()
		profileID, err := d.SaveProfile(&LLMProfile{Name: fmt.Sprintf("agent-ref-%d", stamp), Format: "openai", Model: "m", APIKey: "k"})
		if err != nil {
			t.Fatal(err)
		}
		agent, err := d.CreateAgent(fmt.Sprintf("ref_agent_%d", stamp), "ref agent", "")
		if err != nil {
			_ = d.DeleteProfile(profileID)
			t.Fatal(err)
		}
		if err := d.SetAgentLLMProfile(agent.Key, &profileID); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = d.DeleteAgent(agent.Key)
			_ = d.DeleteProfile(profileID)
		})
		blocker, err := d.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer blocker.Rollback()
		if _, err := blocker.Exec(`SELECT id FROM agents WHERE id=$1 FOR UPDATE`, agent.ID); err != nil {
			t.Fatal(err)
		}
		deleteDB, pid := singleConnectionDB(t, dsn)
		done := make(chan error, 1)
		go func() { done <- deleteDB.DeleteProfile(profileID) }()
		if err := awaitBlock(d, pid, done); err != nil {
			t.Fatal(err)
		}
		requireProfilesUnlocked(t, d, profileID)
		if err := blocker.Rollback(); err != nil {
			t.Fatal(err)
		}
		if err := awaitResult(done); err != nil {
			t.Fatal(err)
		}
		loaded, _ := d.GetAgentByKey(agent.Key)
		if loaded == nil || loaded.LLMProfileID != nil {
			t.Fatalf("agent binding not cleared: %+v", loaded)
		}
	})

	t.Run("conversation", func(t *testing.T) {
		d, err := Open(dsn)
		if err != nil {
			t.Skipf("postgres unavailable (%v)", err)
		}
		defer d.Close()
		stamp := time.Now().UnixNano()
		profileID, err := d.SaveProfile(&LLMProfile{Name: fmt.Sprintf("conv-ref-%d", stamp), Format: "openai", Model: "m", APIKey: "k"})
		if err != nil {
			t.Fatal(err)
		}
		conversation, err := d.CreateConversation("planner", "ref conversation", &profileID)
		if err != nil {
			_ = d.DeleteProfile(profileID)
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = d.DeleteConversation(conversation.ID)
			_ = d.DeleteProfile(profileID)
		})
		blocker, err := d.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer blocker.Rollback()
		if _, err := blocker.Exec(`SELECT id FROM conversations WHERE id=$1 FOR UPDATE`, conversation.ID); err != nil {
			t.Fatal(err)
		}
		deleteDB, pid := singleConnectionDB(t, dsn)
		done := make(chan error, 1)
		go func() { done <- deleteDB.DeleteProfile(profileID) }()
		if err := awaitBlock(d, pid, done); err != nil {
			t.Fatal(err)
		}
		requireProfilesUnlocked(t, d, profileID)
		if err := blocker.Rollback(); err != nil {
			t.Fatal(err)
		}
		if err := awaitResult(done); err != nil {
			t.Fatal(err)
		}
		loaded, _ := d.GetConversation(conversation.ID)
		if loaded == nil || loaded.LLMProfileID != nil {
			t.Fatalf("conversation binding not cleared: %+v", loaded)
		}
	})
}

func TestProfileReferenceMutationsLockReferenceFirst(t *testing.T) {
	dsn := testDSN(t)

	t.Run("agent", func(t *testing.T) {
		d, err := Open(dsn)
		if err != nil {
			t.Skipf("postgres unavailable (%v)", err)
		}
		defer d.Close()
		stamp := time.Now().UnixNano()
		profileID, err := d.SaveProfile(&LLMProfile{Name: fmt.Sprintf("agent-write-%d", stamp), Format: "openai", Model: "m", APIKey: "k"})
		if err != nil {
			t.Fatal(err)
		}
		agent, err := d.CreateAgent(fmt.Sprintf("write_agent_%d", stamp), "writer", "")
		if err != nil {
			_ = d.DeleteProfile(profileID)
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = d.DeleteAgent(agent.Key)
			_ = d.DeleteProfile(profileID)
		})
		blocker, err := d.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer blocker.Rollback()
		if _, err := blocker.Exec(`SELECT id FROM agents WHERE id=$1 FOR UPDATE`, agent.ID); err != nil {
			t.Fatal(err)
		}
		mutationDB, pid := singleConnectionDB(t, dsn)
		done := make(chan error, 1)
		go func() { done <- mutationDB.SetAgentLLMProfile(agent.Key, &profileID) }()
		if err := awaitBlock(d, pid, done); err != nil {
			t.Fatal(err)
		}
		requireProfilesUnlocked(t, d, profileID)
		if err := blocker.Rollback(); err != nil {
			t.Fatal(err)
		}
		if err := awaitResult(done); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("conversation", func(t *testing.T) {
		d, err := Open(dsn)
		if err != nil {
			t.Skipf("postgres unavailable (%v)", err)
		}
		defer d.Close()
		stamp := time.Now().UnixNano()
		profileID, err := d.SaveProfile(&LLMProfile{Name: fmt.Sprintf("conv-write-%d", stamp), Format: "openai", Model: "m", APIKey: "k"})
		if err != nil {
			t.Fatal(err)
		}
		conversation, err := d.CreateConversation("planner", "write conversation", nil)
		if err != nil {
			_ = d.DeleteProfile(profileID)
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = d.DeleteConversation(conversation.ID)
			_ = d.DeleteProfile(profileID)
		})
		blocker, err := d.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer blocker.Rollback()
		if _, err := blocker.Exec(`SELECT id FROM conversations WHERE id=$1 FOR UPDATE`, conversation.ID); err != nil {
			t.Fatal(err)
		}
		mutationDB, pid := singleConnectionDB(t, dsn)
		done := make(chan error, 1)
		go func() { done <- mutationDB.UpdateConversationProfile(conversation.ID, &profileID) }()
		if err := awaitBlock(d, pid, done); err != nil {
			t.Fatal(err)
		}
		requireProfilesUnlocked(t, d, profileID)
		if err := blocker.Rollback(); err != nil {
			t.Fatal(err)
		}
		if err := awaitResult(done); err != nil {
			t.Fatal(err)
		}
	})
}

func TestCreateConversationAndDeleteProfileDoNotDeadlock(t *testing.T) {
	dsn := testDSN(t)
	d, err := Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()
	stamp := time.Now().UnixNano()
	profileID, err := d.SaveProfile(&LLMProfile{Name: fmt.Sprintf("race-%d", stamp), Format: "openai", Model: "m", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	title := fmt.Sprintf("race conversation %d", stamp)
	t.Cleanup(func() {
		_, _ = d.Exec(`DELETE FROM conversations WHERE title=$1`, title)
		_ = d.DeleteProfile(profileID)
	})
	blocker, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err := blocker.Exec(`SELECT id FROM llm_profiles WHERE id=$1 FOR UPDATE`, profileID); err != nil {
		t.Fatal(err)
	}

	createDB, createPID := singleConnectionDB(t, dsn)
	type createResult struct {
		conversation *Conversation
		err          error
	}
	created := make(chan createResult, 1)
	status := make(chan error, 1)
	go func() {
		conversation, err := createDB.CreateConversation("planner", title, &profileID)
		created <- createResult{conversation: conversation, err: err}
		status <- err
	}()
	if err := awaitBlock(d, createPID, status); err != nil {
		t.Fatal(err)
	}
	deleteDB, deletePID := singleConnectionDB(t, dsn)
	deleted := make(chan error, 1)
	go func() { deleted <- deleteDB.DeleteProfile(profileID) }()
	if err := awaitBlock(d, deletePID, deleted); err != nil {
		t.Fatal(err)
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	var result createResult
	select {
	case result = <-created:
	case <-time.After(12 * time.Second):
		t.Fatal("conversation creation timed out")
	}
	if err := awaitResult(deleted); err != nil {
		t.Fatal(err)
	}
	var persisted int
	if err := d.QueryRow(`SELECT count(*) FROM conversations WHERE title=$1`, title).Scan(&persisted); err != nil {
		t.Fatal(err)
	}
	if result.err == nil {
		if result.conversation == nil || persisted != 1 {
			t.Fatalf("creation not committed: %+v count=%d", result.conversation, persisted)
		}
	} else if persisted != 0 {
		t.Fatalf("failed creation left a row: %v", result.err)
	}
}

func TestDeleteProfileRetriesLateReference(t *testing.T) {
	dsn := testDSN(t)
	d, err := Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer d.Close()
	stamp := time.Now().UnixNano()
	profileID, err := d.SaveProfile(&LLMProfile{Name: fmt.Sprintf("late-%d", stamp), Format: "openai", Model: "m", APIKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := d.CreateTask("late reference", "goal", nil, 0, 0)
	if err != nil {
		_ = d.DeleteProfile(profileID)
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = d.DeleteTask(task.ID)
		_ = d.DeleteProfile(profileID)
	})

	// Hold an uncommitted reference so the deletion's first scan misses it, then
	// commit while deletion waits on the profile FK.
	referenceTx, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer referenceTx.Rollback()
	if _, err := referenceTx.Exec(`UPDATE tasks SET llm_profile_id=$2, active_llm_profile_id=$2 WHERE id=$1`,
		task.ID, profileID); err != nil {
		t.Fatal(err)
	}
	if _, err := referenceTx.Exec(`INSERT INTO task_llm_profiles(task_id,profile_id,position) VALUES ($1,$2,0)`,
		task.ID, profileID); err != nil {
		t.Fatal(err)
	}
	deleteDB, deletePID := singleConnectionDB(t, dsn)
	done := make(chan error, 1)
	go func() { done <- deleteDB.DeleteProfile(profileID) }()
	if err := awaitBlock(d, deletePID, done); err != nil {
		t.Fatal(err)
	}
	if err := referenceTx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := awaitResult(done); err != nil {
		t.Fatal(err)
	}
	loaded, err := d.GetTask(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ActiveLLMProfileID != nil || len(loaded.LLMProfileIDs) != 0 || loaded.LLMChainRevision != 1 {
		t.Fatalf("late reference handled wrong: %+v", loaded)
	}
}

func singleConnectionDB(t *testing.T, dsn string) (*DB, int) {
	t.Helper()
	pool, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)
	t.Cleanup(func() { _ = pool.Close() })
	if _, err := pool.Exec(`SET statement_timeout='10s'`); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := pool.QueryRow(`SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return &DB{pool}, pid
}

func awaitBlock(observer *DB, pid int, done <-chan error) error {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case err := <-done:
			return fmt.Errorf("mutation returned before locking: %v", err)
		default:
		}
		var blockers int
		if err := observer.QueryRow(`SELECT cardinality(pg_blocking_pids($1))`, pid).Scan(&blockers); err != nil {
			return err
		}
		if blockers > 0 {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	return fmt.Errorf("backend %d never blocked", pid)
}

func requireProfilesUnlocked(t *testing.T, d *DB, ids ...int64) {
	t.Helper()
	probe, err := d.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Rollback()
	for _, id := range ids {
		var locked int64
		if err := probe.QueryRow(`SELECT id FROM llm_profiles WHERE id=$1 FOR UPDATE NOWAIT`, id).Scan(&locked); err != nil {
			t.Fatalf("profile %d locked before the reference row: %v", id, err)
		}
	}
}

func awaitResult(done <-chan error) error {
	select {
	case err := <-done:
		return err
	case <-time.After(12 * time.Second):
		return fmt.Errorf("mutation timed out")
	}
}
