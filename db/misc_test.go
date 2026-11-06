// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"testing"
	"time"
)

func miscDB(t *testing.T) *DB {
	t.Helper()
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	t.Cleanup(func() { d.Close() })
	return d
}

func TestSettings_AbsentVersusReadFailure(t *testing.T) {
	d := miscDB(t)
	key := "zz_misc_absent"
	_, _ = d.Exec(`DELETE FROM settings WHERE key=$1`, key)
	_, ok, err := d.GetSetting(key)
	if err != nil || ok {
		t.Fatalf("absent key: ok=%v err=%v", ok, err)
	}
	if err := d.SetSetting(key, "v"); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := d.GetSetting(key); err != nil || !ok || v != "v" {
		t.Fatalf("roundtrip: %q %v %v", v, ok, err)
	}
	// Closing the pool makes reads fail, which must not look like "absent".
	_ = d.Close()
	if _, ok, err := d.GetSetting(key); err == nil || ok {
		t.Fatalf("closed pool: ok=%v err=%v", ok, err)
	}
}

func TestSettings_InsertIfAbsentKeepsExisting(t *testing.T) {
	d := miscDB(t)
	key := "zz_misc_race"
	_, _ = d.Exec(`DELETE FROM settings WHERE key=$1`, key)
	ins, err := d.InsertSettingIfAbsent(key, "first")
	if err != nil || !ins {
		t.Fatalf("first insert: %v %v", ins, err)
	}
	ins, err = d.InsertSettingIfAbsent(key, "second")
	if err != nil || ins {
		t.Fatalf("second insert: %v %v", ins, err)
	}
	if v, _, _ := d.GetSetting(key); v != "first" {
		t.Fatalf("value = %q, want first", v)
	}
	if !d.GetBool("zz_garbage", true) {
		t.Fatal("missing bool must use the default")
	}
	_ = d.SetSetting("zz_garbage", "junk")
	if d.GetBool("zz_garbage", true) != true {
		t.Fatal("unparseable bool must use the default")
	}
}

func TestConstraints_OrderAndScope(t *testing.T) {
	d := miscDB(t)
	exp, err := d.CreateExploration("misc", "goal")
	if err != nil {
		t.Fatal(err)
	}
	ts := d.Exploration(exp)
	denyID, err := ts.AddConstraint("deny", "no writes", "")
	if err != nil {
		t.Fatal(err)
	}
	allowID, err := ts.AddConstraint("allow", "port 80", "human")
	if err != nil {
		t.Fatal(err)
	}
	list, err := ts.ListConstraints()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != allowID || list[1].ID != denyID {
		t.Fatalf("order: %+v", list)
	}
	if list[0].Origin != "human" || list[1].Origin != "system" {
		t.Fatalf("origins: %+v", list)
	}
	if err := ts.UpdateConstraint(allowID, "deny", "port 443"); err != nil {
		t.Fatal(err)
	}
	if err := ts.DeleteConstraint(allowID); err != nil {
		t.Fatal(err)
	}
	if err := ts.DeleteConstraint(allowID); err != errConstraintMissing {
		t.Fatalf("second delete = %v", err)
	}
	if _, err := ts.AddConstraint("maybe", "x", ""); err == nil {
		t.Fatal("invalid kind accepted")
	}
}

func TestLogs_PagingIsNewestFirstInSQLOldestFirstOut(t *testing.T) {
	d := miscDB(t)
	ids := make([]int64, 0, 3)
	for _, text := range []string{"first", "second", "third"} {
		id, err := d.InsertLog("info", "test", text)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	got, err := d.RecentLogs(2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != ids[1] || got[1].ID != ids[2] {
		t.Fatalf("recent order: %+v", got)
	}
	before, err := d.ListLogsBefore(ids[2], 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) == 0 || before[len(before)-1].ID >= ids[2] {
		t.Fatalf("before page: %+v", before)
	}
}

func TestLLMHealth_OnlyUnexpiredWindowsLoad(t *testing.T) {
	d := miscDB(t)
	var pid int64
	err := d.QueryRow(`INSERT INTO llm_profiles(name, format, model) VALUES('zz-misc-health','openai','m')
ON CONFLICT (name) DO UPDATE SET model=EXCLUDED.model RETURNING id`).Scan(&pid)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.Exec(`DELETE FROM llm_profiles WHERE id=$1`, pid) })
	past := time.Now().Add(-time.Minute)
	future := time.Now().Add(time.Hour)
	if err := d.SaveLLMHealth(LLMHealth{ProfileID: pid, Fails: 1, OpenUntil: &past}); err != nil {
		t.Fatal(err)
	}
	got, err := d.LoadLLMHealth()
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range got {
		if h.ProfileID == pid {
			t.Fatal("expired window must not load")
		}
	}
	if err := d.SaveLLMHealth(LLMHealth{ProfileID: pid, Fails: 2, OpenUntil: &future, LastError: "boom"}); err != nil {
		t.Fatal(err)
	}
	got, _ = d.LoadLLMHealth()
	found := false
	for _, h := range got {
		if h.ProfileID == pid {
			found = true
			if h.Fails != 2 || h.LastError != "boom" {
				t.Fatalf("row = %+v", h)
			}
		}
	}
	if !found {
		t.Fatal("live window missing")
	}
}
