// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import "testing"

// A database created before the raw-body columns existed only gains them
// through llmRecordsMigrate. The attempt runs inside a rolled-back transaction
// against a table stripped to its old shape.
func TestLLMRecordsMigrateWidensOldTable(t *testing.T) {
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v) — skipping", err)
	}
	defer d.Close()
	if err := d.EnsureLLMRecordsTable(); err != nil {
		t.Fatalf("ensure table: %v", err)
	}

	tx, err := d.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback() //nolint:errcheck // the test never commits

	if _, err := tx.Exec(`ALTER TABLE llm_records
		DROP COLUMN IF EXISTS task_id, DROP COLUMN IF EXISTS worker,
		DROP COLUMN IF EXISTS profile_name, DROP COLUMN IF EXISTS raw_request,
		DROP COLUMN IF EXISTS raw_response`); err != nil {
		t.Fatalf("strip table: %v", err)
	}
	if _, err := tx.Exec(llmRecordsMigrate); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	for _, column := range []string{"task_id", "worker", "profile_name", "raw_request", "raw_response"} {
		var found int
		if err := tx.QueryRow(`SELECT count(*) FROM information_schema.columns
			WHERE table_name='llm_records' AND column_name=$1`, column).Scan(&found); err != nil {
			t.Fatalf("inspect %s: %v", column, err)
		}
		if found != 1 {
			t.Errorf("column %s missing after migrate", column)
		}
	}

	// Startup reruns the migration; that must stay harmless.
	if _, err := tx.Exec(llmRecordsMigrate); err != nil {
		t.Fatalf("second migrate: %v", err)
	}

	var raw string
	if err := tx.QueryRow(`INSERT INTO llm_records(model, raw_request, raw_response)
		VALUES ('m', '{"a":1}', 'data: x') RETURNING raw_response`).Scan(&raw); err != nil {
		t.Fatalf("insert after migrate: %v", err)
	}
	if raw != "data: x" {
		t.Fatalf("raw_response = %q, want %q", raw, "data: x")
	}
}
