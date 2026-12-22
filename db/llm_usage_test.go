// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"
)

// insertUsage is the common fixture writer; the marker model makes cleanup and
// row lookup independent of other package tests sharing the database.
func insertUsage(t *testing.T, d *DB, row LLMUsage) {
	t.Helper()
	if err := d.InsertLLMUsage(&row); err != nil {
		t.Fatal(err)
	}
}

func TestInsertLLMUsageAttribution(t *testing.T) {
	d := openTest(t)
	if err := d.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}
	marker := fmt.Sprintf("attr-%d", time.Now().UnixNano())
	t.Cleanup(func() { d.Exec(`DELETE FROM llm_usage WHERE status=$1`, marker) })

	insertUsage(t, d, LLMUsage{Status: marker, InputTokens: 4, OutputTokens: 2})
	insertUsage(t, d, LLMUsage{
		TaskID: "task-attr", ExplorationID: 77, Worker: "worker", Model: "m",
		ProfileName: "p", LatencyMs: 12, InputTokens: 8, OutputTokens: 3,
		CacheRead: 2, CacheWrite: 1, Status: marker,
	})

	rows, err := d.Query(`SELECT task_id IS NULL, exploration_id IS NULL, worker IS NULL,
model IS NULL, profile_name IS NULL, latency_ms, input_tokens, output_tokens,
cache_read, cache_write, task_id, exploration_id, worker, model, profile_name
FROM llm_usage WHERE status=$1 ORDER BY id`, marker)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	wantNull := map[string]bool{"task": true, "exp": true, "worker": true, "model": true, "profile": true}
	for row := 0; rows.Next(); row++ {
		var taskNull, expNull, workerNull, modelNull, profileNull bool
		var latency, in, out, cacheRead, cacheWrite int
		var task, worker, model, profile sql.NullString
		var exp sql.NullInt64
		if err := rows.Scan(&taskNull, &expNull, &workerNull, &modelNull, &profileNull,
			&latency, &in, &out, &cacheRead, &cacheWrite,
			&task, &exp, &worker, &model, &profile); err != nil {
			t.Fatal(err)
		}
		if row == 0 {
			got := map[string]bool{"task": taskNull, "exp": expNull, "worker": workerNull, "model": modelNull, "profile": profileNull}
			for key, want := range wantNull {
				if got[key] != want {
					t.Fatalf("row 0 %s null=%v, want %v", key, got[key], want)
				}
			}
			if in != 4 || out != 2 || cacheRead != 0 || cacheWrite != 0 {
				t.Fatalf("row 0 tokens=%d/%d/%d/%d", in, out, cacheRead, cacheWrite)
			}
			continue
		}
		if taskNull || expNull || workerNull || modelNull || profileNull {
			t.Fatalf("row 1 has NULLs")
		}
		if task.String != "task-attr" || exp.Int64 != 77 || worker.String != "worker" || model.String != "m" || profile.String != "p" ||
			latency != 12 || in != 8 || out != 3 || cacheRead != 2 || cacheWrite != 1 {
			t.Fatalf("row 1=%+v", []any{task, exp, worker, model, profile, latency, in, out, cacheRead, cacheWrite})
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestTokenByModelRollup(t *testing.T) {
	d := openTest(t)
	if err := d.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}
	task := fmt.Sprintf("by-model-%d", time.Now().UnixNano())
	t.Cleanup(func() { d.Exec(`DELETE FROM llm_usage WHERE task_id=$1`, task) })

	insertUsage(t, d, LLMUsage{TaskID: task, Model: "zeta", InputTokens: 1})
	insertUsage(t, d, LLMUsage{TaskID: task, Model: "alpha", InputTokens: 70, OutputTokens: 30, CacheRead: 9, CacheWrite: 2})
	insertUsage(t, d, LLMUsage{TaskID: task, InputTokens: 10, OutputTokens: 5})
	if _, err := d.Exec(`INSERT INTO llm_usage(task_id, model, input_tokens) VALUES ($1, NULL, 20)`, task); err != nil {
		t.Fatal(err)
	}
	// A different task must not leak into the rollup.
	insertUsage(t, d, LLMUsage{TaskID: task + "-other", Model: "alpha", InputTokens: 999})

	stats, err := d.TokenByModel(task)
	if err != nil {
		t.Fatal(err)
	}
	if len(stats) != 3 {
		t.Fatalf("models=%d, want 3: %+v", len(stats), stats)
	}
	if stats[0].Model != "alpha" || stats[0].Calls != 1 || stats[0].InputTokens != 70 ||
		stats[0].OutputTokens != 30 || stats[0].CacheReadTokens != 9 || stats[0].CacheWriteTokens != 2 {
		t.Fatalf("alpha=%+v", stats[0])
	}
	if stats[1].Model != "(unknown)" || stats[1].Calls != 2 || stats[1].InputTokens != 30 || stats[1].OutputTokens != 5 {
		t.Fatalf("unknown=%+v", stats[1])
	}
	if stats[2].Model != "zeta" || stats[2].Calls != 1 || stats[2].InputTokens != 1 {
		t.Fatalf("zeta=%+v", stats[2])
	}

	empty, err := d.TokenByModel("no-such-task")
	if err != nil {
		t.Fatal(err)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("missing task=%#v", empty)
	}
}

func TestUsageByProfileRollupAndCost(t *testing.T) {
	d := openTest(t)
	if err := d.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UnixNano()
	priced := fmt.Sprintf("usage-priced-%d", base)
	unpriced := fmt.Sprintf("usage-unpriced-%d", base)
	t.Cleanup(func() {
		d.Exec(`DELETE FROM llm_usage WHERE profile_name=$1 OR profile_name=$2`, priced, unpriced)
		d.Exec(`DELETE FROM llm_profiles WHERE name=$1 OR name=$2`, priced, unpriced)
	})

	if _, err := d.Exec(`INSERT INTO llm_profiles(name,format,model,price_input_per_m,price_output_per_m,price_cache_read_per_m,price_cache_write_per_m)
VALUES ($1,'openai','m',1.5,4,0.15,0.1)`, priced); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`INSERT INTO llm_profiles(name,format,model) VALUES ($1,'openai','m')`, unpriced); err != nil {
		t.Fatal(err)
	}

	insertUsage(t, d, LLMUsage{TaskID: "cost-1", ProfileName: priced, InputTokens: 2_000_000,
		OutputTokens: 500_000, CacheRead: 1_000_000, CacheWrite: 100_000})
	insertUsage(t, d, LLMUsage{TaskID: "cost-2", ProfileName: priced, InputTokens: 2})
	insertUsage(t, d, LLMUsage{TaskID: "cost-3", ProfileName: unpriced, InputTokens: 7})

	profiles, err := d.UsageByProfile()
	if err != nil {
		t.Fatal(err)
	}
	var gotPriced, gotUnpriced *ProfileUsage
	for i := range profiles {
		switch profiles[i].ProfileName {
		case priced:
			gotPriced = &profiles[i]
		case unpriced:
			gotUnpriced = &profiles[i]
		}
	}
	if gotPriced == nil || gotUnpriced == nil {
		t.Fatalf("buckets missing: %+v", profiles)
	}
	if gotPriced.Calls != 2 || gotPriced.Tasks != 2 || gotPriced.InputTokens != 2_000_002 {
		t.Fatalf("priced bucket=%+v", gotPriced)
	}
	if gotPriced.CostEur == nil {
		t.Fatal("priced bucket has no cost")
	}
	// Fresh input = 2,000,002 - 1,000,000; prices are EUR per 1M tokens.
	want := 1.000002*1.5 + 0.5*4 + 1.0*0.15 + 0.1*0.1
	if diff := *gotPriced.CostEur - want; diff > 1e-9 || diff < -1e-9 {
		t.Fatalf("cost=%v, want %v", *gotPriced.CostEur, want)
	}
	if gotUnpriced.CostEur != nil {
		t.Fatalf("unpriced cost=%v", *gotUnpriced.CostEur)
	}
	for i := 1; i < len(profiles); i++ {
		left := profiles[i-1].InputTokens + profiles[i-1].OutputTokens
		right := profiles[i].InputTokens + profiles[i].OutputTokens
		if left < right || (left == right && profiles[i-1].ProfileName > profiles[i].ProfileName) {
			t.Fatalf("bad order at %d: %+v", i, profiles)
		}
	}
}

func TestUsageByProfileMergesArchive(t *testing.T) {
	d := openTaskDB(t)
	if err := d.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}
	task, err := d.CreateTask("usage archive", "merge", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.DeleteTask(task.ID) })

	name := fmt.Sprintf("usage-archive-%d", time.Now().UnixNano())
	t.Cleanup(func() { d.Exec(`DELETE FROM llm_usage WHERE profile_name=$1`, name) })
	oldDate := time.Now().UTC().AddDate(0, 0, -40).Format("2006-01-02")
	today := time.Now().UTC().Format("2006-01-02")
	aggregate := fmt.Sprintf(`{
"token_profiles":[{"profile_name":%q,"calls":2,"tasks":1,"input_tokens":11,"output_tokens":7,"cache_read_tokens":3,"cache_write_tokens":2}],
"token_daily":[{"profile_name":%q,"date":%q,"input_tokens":4,"output_tokens":1,"cache_read_tokens":1},
               {"profile_name":%q,"date":%q,"input_tokens":99,"output_tokens":9}]}`,
		name, name, today, name, oldDate)
	if _, err := d.Exec(`INSERT INTO task_archives(task_id, aggregate_stats) VALUES ($1, $2::jsonb)`, task.ID, aggregate); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE tasks SET archived_at=now() WHERE id=$1`, task.ID); err != nil {
		t.Fatal(err)
	}

	profiles, err := d.UsageByProfile()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, profile := range profiles {
		if profile.ProfileName != name {
			continue
		}
		found = true
		if profile.Calls != 2 || profile.Tasks != 1 || profile.InputTokens != 11 ||
			profile.OutputTokens != 7 || profile.CacheReadTokens != 3 || profile.CacheWriteTokens != 2 {
			t.Fatalf("archive bucket=%+v", profile)
		}
	}
	if !found {
		t.Fatalf("archive bucket %q missing", name)
	}

	daily, err := d.UsageDaily(30)
	if err != nil {
		t.Fatal(err)
	}
	var todayFound, oldFound bool
	for _, bucket := range daily {
		if bucket.ProfileName != name {
			continue
		}
		switch bucket.Date {
		case today:
			todayFound = true
			if bucket.InputTokens != 4 || bucket.OutputTokens != 1 || bucket.CacheReadTokens != 1 {
				t.Fatalf("today bucket=%+v", bucket)
			}
		case oldDate:
			oldFound = true
		}
	}
	if !todayFound {
		t.Fatalf("today archive bucket missing: %+v", daily)
	}
	if oldFound {
		t.Fatalf("old archive bucket outside window: %+v", daily)
	}
}

func TestUsageDailyWindowAndOrder(t *testing.T) {
	d := openTest(t)
	if err := d.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UnixNano()
	alpha := fmt.Sprintf("daily-alpha-%d", base)
	zeta := fmt.Sprintf("daily-zeta-%d", base)
	t.Cleanup(func() { d.Exec(`DELETE FROM llm_usage WHERE profile_name=$1 OR profile_name=$2`, alpha, zeta) })

	today := time.Now().UTC().Format("2006-01-02")
	older := time.Now().UTC().AddDate(0, 0, -2).Format("2006-01-02")
	insert := func(profile, day string, in, out int) {
		t.Helper()
		if _, err := d.Exec(`INSERT INTO llm_usage(profile_name, input_tokens, output_tokens, ts)
VALUES ($1,$2,$3, ($4 || ' 12:00:00+00')::timestamptz)`, profile, in, out, day); err != nil {
			t.Fatal(err)
		}
	}
	insert(zeta, today, 3, 1)
	insert(alpha, today, 10, 5)
	insert(alpha, older, 20, 2)

	recent, err := d.UsageDaily(1)
	if err != nil {
		t.Fatal(err)
	}
	var todays []ProfileDayUsage
	for _, bucket := range recent {
		if bucket.ProfileName == alpha || bucket.ProfileName == zeta {
			if bucket.Date != today {
				t.Fatalf("day window leaked %s", bucket.Date)
			}
			todays = append(todays, bucket)
		}
	}
	if len(todays) != 2 || todays[0].ProfileName != alpha || todays[1].ProfileName != zeta {
		t.Fatalf("today buckets=%+v", todays)
	}

	wide, err := d.UsageDaily(3)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i < len(wide); i++ {
		if wide[i-1].Date > wide[i].Date ||
			(wide[i-1].Date == wide[i].Date && wide[i-1].ProfileName > wide[i].ProfileName) {
			t.Fatalf("bad order: %+v", wide)
		}
	}
	var olderFound bool
	for _, bucket := range wide {
		if bucket.ProfileName == alpha && bucket.Date == older && bucket.InputTokens == 20 {
			olderFound = true
		}
	}
	if !olderFound {
		t.Fatalf("older bucket missing: %+v", wide)
	}
}

func TestJudgeUsageStats(t *testing.T) {
	d := openTest(t)
	if err := d.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}
	model := fmt.Sprintf("judge-usage-%d", time.Now().UnixNano())
	t.Cleanup(func() { d.Exec(`DELETE FROM llm_usage WHERE model=$1`, model) })
	base, err := d.JudgeUsageStats(30)
	if err != nil {
		t.Fatal(err)
	}
	insert := func(worker string, in, out, cacheRead, cacheWrite, daysAgo int) {
		t.Helper()
		if _, err := d.Exec(`INSERT INTO llm_usage(worker, model, input_tokens, output_tokens, cache_read, cache_write, ts)
VALUES ($1,$2,$3,$4,$5,$6, now() - ($7 * interval '1 day'))`,
			worker, model, in, out, cacheRead, cacheWrite, daysAgo); err != nil {
			t.Fatal(err)
		}
	}
	insert("judge", 100, 20, 7, 3, 0)
	insert("judge", 50, 10, 0, 0, 10)
	insert("worker", 999, 999, 999, 999, 0)

	got, err := d.JudgeUsageStats(5)
	if err != nil {
		t.Fatal(err)
	}
	if got.Calls-base.Calls != 2 || got.InputTokens-base.InputTokens != 150 ||
		got.OutputTokens-base.OutputTokens != 30 || got.CacheReadTokens-base.CacheReadTokens != 7 ||
		got.CacheWriteTokens-base.CacheWriteTokens != 3 {
		t.Fatalf("delta totals=%+v from %+v", got, base)
	}
	today := time.Now().UTC().Format("2006-01-02")
	inWindow := map[string]bool{}
	for _, day := range got.Daily {
		if day.Date >= time.Now().UTC().AddDate(0, 0, -5).Format("2006-01-02") {
			inWindow[day.Date] = true
		} else {
			t.Fatalf("daily window leaked %s", day.Date)
		}
		if day.Date == today && day.InputTokens < 100 {
			t.Fatalf("today bucket=%+v", day)
		}
	}
	if !inWindow[today] {
		t.Fatalf("today bucket missing: %+v", got.Daily)
	}
}

func TestParseExpID(t *testing.T) {
	cases := map[string]int64{
		"42":  42,
		"0":   0,
		"":    0,
		"abc": 0,
		"-3":  0,
		"7x":  0,
	}
	for input, want := range cases {
		if got := ParseExpID(input); got != want {
			t.Fatalf("ParseExpID(%q)=%d, want %d", input, got, want)
		}
	}
}

func TestLatestTaskLLMTelemetryFiltersFailuresAndPrefersPrimary(t *testing.T) {
	d := openTest(t)
	if err := d.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	task := fmt.Sprintf("tel-%d", time.Now().UnixNano())
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM llm_usage WHERE task_id=$1`, task) })

	// No rows yet -> nil.
	if tel, err := d.LatestTaskLLMTelemetry(ctx, task); err != nil || tel != nil {
		t.Fatalf("empty task telemetry = (%+v, %v), want (nil, nil)", tel, err)
	}

	// Failed 429/5xx and zero-token rows must never be returned.
	insertUsage(t, d, LLMUsage{TaskID: task, Worker: "worker:Worker-1", Model: "m-err", InputTokens: 0, Status: "error"})
	insertUsage(t, d, LLMUsage{TaskID: task, Worker: "worker:Worker-1", Model: "m-err-tok", InputTokens: 1200, Status: "error"})
	insertUsage(t, d, LLMUsage{TaskID: task, Worker: "worker:Worker-1", Model: "m-zero", InputTokens: 0, Status: "ok"})
	if tel, err := d.LatestTaskLLMTelemetry(ctx, task); err != nil || tel != nil {
		t.Fatalf("failed/zero-token telemetry = (%+v, %v), want (nil, nil)", tel, err)
	}

	// When only utility/retest calls exist, fall back to the newest ok row with input_tokens > 0.
	base := time.Now().UTC().Add(-10 * time.Minute)
	insertWithTS := func(ts time.Time, worker, model string, inTok, cacheRead int, status string) {
		t.Helper()
		if _, err := d.Exec(`
INSERT INTO llm_usage(ts, task_id, worker, model, profile_name, input_tokens, output_tokens, cache_read, cache_write, status)
VALUES ($1, $2, $3, $4, 'prof', $5, 10, $6, 0, $7)`,
			ts, task, worker, model, inTok, cacheRead, status); err != nil {
			t.Fatal(err)
		}
	}
	insertWithTS(base.Add(1*time.Minute), "judge", "m-judge", 4000, 1000, "ok")
	insertWithTS(base.Add(2*time.Minute), "retester", "m-retester", 7500, 2000, "ok")
	tel, err := d.LatestTaskLLMTelemetry(ctx, task)
	if err != nil || tel == nil {
		t.Fatalf("utility fallback telemetry = (%+v, %v)", tel, err)
	}
	if tel.LastModel != "m-retester" || tel.LastInputTokens != 7500 || tel.LastCacheRead != 2000 {
		t.Fatalf("unexpected utility fallback telemetry: %+v", tel)
	}

	// Primary agent call wins over newer utility/retest calls AND newer failed calls.
	insertWithTS(base.Add(3*time.Minute), "worker:Worker-1", "m-primary", 42000, 38000, "ok")
	insertWithTS(base.Add(4*time.Minute), "compactor", "m-compactor", 9000, 0, "ok")
	insertWithTS(base.Add(5*time.Minute), "vision", "m-vision", 3000, 0, "ok")
	insertWithTS(base.Add(6*time.Minute), "retester", "m-retester-2", 6000, 0, "ok")
	insertWithTS(base.Add(7*time.Minute), "worker:Worker-1", "m-429", 0, 0, "error")

	tel, err = d.LatestTaskLLMTelemetry(ctx, task)
	if err != nil || tel == nil {
		t.Fatalf("primary telemetry = (%+v, %v)", tel, err)
	}
	if tel.LastModel != "m-primary" || tel.LastInputTokens != 42000 || tel.LastCacheRead != 38000 {
		t.Fatalf("expected primary telemetry (m-primary, 42000), got %+v", tel)
	}
}
