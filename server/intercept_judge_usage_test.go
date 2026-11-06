// SPDX-License-Identifier: AGPL-3.0-or-later
// Judge usage totals, daily window and the no-database response.

package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
)

const judgeFixtureModel = "judge-usage-test-fixture"

// judgeUsageRig opens the test database and clears this fixture's usage rows.
func judgeUsageRig(t *testing.T) (*Server, *db.DB) {
	t.Helper()
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skipf("no database config (%v)", err)
	}
	d, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	if err := d.EnsureLLMUsageTable(); err != nil {
		t.Fatalf("EnsureLLMUsageTable: %v", err)
	}
	cleanup := func() {
		_, _ = d.Exec(`DELETE FROM llm_usage WHERE model = $1`, judgeFixtureModel)
	}
	cleanup()
	t.Cleanup(cleanup)
	return &Server{m: &Manager{pg: d}}, d
}

// callJudgeUsage invokes the handler directly; authentication is covered by the
// auth tests.
func callJudgeUsage(t *testing.T, s *Server, query string) (int, db.JudgeUsage) {
	t.Helper()
	rec := httptest.NewRecorder()
	s.interceptJudgeUsage(rec, httptest.NewRequest(http.MethodGet, "/api/intercept/judge/usage"+query, nil))
	var out db.JudgeUsage
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("response JSON: %v (%s)", err, rec.Body.String())
		}
	}
	return rec.Code, out
}

// insertUsage writes one ledger row; shiftDays > 0 backdates it.
func insertUsage(t *testing.T, d *db.DB, worker string, input, output, cacheRead, cacheWrite, shiftDays int) {
	t.Helper()
	_, err := d.Exec(`
INSERT INTO llm_usage(worker, model, profile_name, input_tokens, output_tokens, cache_read, cache_write, status, ts)
VALUES ($1,$2,'fixture',$3,$4,$5,$6,'ok', now() - ($7 * interval '1 day'))`,
		worker, judgeFixtureModel, input, output, cacheRead, cacheWrite, shiftDays)
	if err != nil {
		t.Fatalf("fixture insert: %v", err)
	}
}

func TestInterceptJudgeUsageAggregates(t *testing.T) {
	s, d := judgeUsageRig(t)
	baseline, err := d.JudgeUsageStats(30)
	if err != nil {
		t.Fatal(err)
	}

	insertUsage(t, d, "judge", 100, 20, 7, 3, 0)
	insertUsage(t, d, "judge", 50, 10, 0, 0, 0)
	insertUsage(t, d, "worker", 999, 999, 999, 999, 0)

	code, got := callJudgeUsage(t, s, "")
	if code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	if got.Calls-baseline.Calls != 2 {
		t.Errorf("calls delta = %d, want 2", got.Calls-baseline.Calls)
	}
	if got.InputTokens-baseline.InputTokens != 150 {
		t.Errorf("input delta = %d, want 150", got.InputTokens-baseline.InputTokens)
	}
	if got.OutputTokens-baseline.OutputTokens != 30 {
		t.Errorf("output delta = %d, want 30", got.OutputTokens-baseline.OutputTokens)
	}
	if got.CacheReadTokens-baseline.CacheReadTokens != 7 {
		t.Errorf("cache_read delta = %d, want 7", got.CacheReadTokens-baseline.CacheReadTokens)
	}
	if got.CacheWriteTokens-baseline.CacheWriteTokens != 3 {
		t.Errorf("cache_write delta = %d, want 3", got.CacheWriteTokens-baseline.CacheWriteTokens)
	}

	today := time.Now().UTC().Format("2006-01-02")
	found := false
	for _, day := range got.Daily {
		if day.Date != today {
			continue
		}
		found = true
		if day.Calls < 2 || day.InputTokens < 150 {
			t.Errorf("today bucket = %+v", day)
		}
	}
	if !found {
		t.Errorf("no today bucket (%s) in %+v", today, got.Daily)
	}
}

func TestInterceptJudgeUsageDaysWindow(t *testing.T) {
	s, d := judgeUsageRig(t)
	insertUsage(t, d, "judge", 11, 1, 0, 0, 3) // outside a one-day window
	insertUsage(t, d, "judge", 22, 2, 0, 0, 0)

	_, recent := callJudgeUsage(t, s, "?days=1")
	cutoff := time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02")
	for _, day := range recent.Daily {
		if day.Date < cutoff {
			t.Errorf("outside bucket %s returned (cutoff %s)", day.Date, cutoff)
		}
	}
	if recent.Calls < 2 {
		t.Errorf("totals calls = %d, want >= 2 (totals ignore the window)", recent.Calls)
	}

	_, whole := callJudgeUsage(t, s, "?days=0")
	if len(whole.Daily) > 31 {
		t.Errorf("days=0 produced %d buckets", len(whole.Daily))
	}
}

func TestInterceptJudgeUsageWithoutDatabase(t *testing.T) {
	s := &Server{m: &Manager{}}
	code, out := callJudgeUsage(t, s, "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	if out.Calls != 0 || len(out.Daily) != 0 {
		t.Errorf("no-database response = %+v", out)
	}
}
