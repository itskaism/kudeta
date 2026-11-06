// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"testing"
	"time"
)

// TestProfileRetryRoundTrip drives the six retry columns through insert, single
// load, keyless update and the list query. It pins both the column order and the
// "empty key keeps the stored key" update path.
func TestProfileRetryRoundTrip(t *testing.T) {
	d := openTest(t)

	want := RetryOverride{
		Connect: RetryRule{Attempts: 5, IntervalMS: 2000},
		Empty:   RetryRule{Attempts: -1},
		Stream:  RetryRule{IntervalMS: 250},
	}
	id, err := d.SaveProfile(&LLMProfile{
		Name: "t-retry-roundtrip", Format: "openai", Model: "m", APIKey: "k", Retry: want,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id) })

	stored, err := d.ProfileByID(id)
	if err != nil || stored == nil {
		t.Fatalf("ProfileByID: %v", err)
	}
	if stored.Retry != want {
		t.Fatalf("retry=%+v, want %+v", stored.Retry, want)
	}

	stored.APIKey = ""
	stored.Retry.Stream = RetryRule{Attempts: 3, IntervalMS: 700}
	if _, err := d.SaveProfile(stored); err != nil {
		t.Fatal(err)
	}
	after, err := d.ProfileByID(id)
	if err != nil || after == nil {
		t.Fatalf("ProfileByID after update: %v", err)
	}
	if after.Retry.Stream != (RetryRule{Attempts: 3, IntervalMS: 700}) {
		t.Fatalf("stream rule did not change: %+v", after.Retry.Stream)
	}
	if after.Retry.Connect != want.Connect || after.Retry.Empty != want.Empty {
		t.Fatalf("untouched rules changed: %+v", after.Retry)
	}

	profiles, err := d.ListProfiles()
	if err != nil {
		t.Fatal(err)
	}
	for _, profile := range profiles {
		if profile.ID == id && profile.Retry != after.Retry {
			t.Fatalf("list retry=%+v, want %+v", profile.Retry, after.Retry)
		}
	}
}

// TestProfileRetryClampedOnSave proves out-of-range API values reach the CHECK
// constraint already clamped.
func TestProfileRetryClampedOnSave(t *testing.T) {
	d := openTest(t)

	id, err := d.SaveProfile(&LLMProfile{
		Name: "t-retry-clamp", Format: "openai", Model: "m", APIKey: "k",
		Retry: RetryOverride{Connect: RetryRule{Attempts: -99, IntervalMS: -5}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM llm_profiles WHERE id=$1`, id) })

	stored, err := d.ProfileByID(id)
	if err != nil || stored == nil {
		t.Fatalf("ProfileByID: %v", err)
	}
	if stored.Retry.Connect != (RetryRule{Attempts: -1}) {
		t.Fatalf("connect=%+v, want attempts -1 and interval 0", stored.Retry.Connect)
	}
}

// TestRetryRuleOr checks the field-wise inherit/override used by profile
// layering.
func TestRetryRuleOr(t *testing.T) {
	global := RetryRule{Attempts: 4, IntervalMS: 900}
	got := RetryRule{Attempts: -1}.Or(global)
	if got != (RetryRule{Attempts: -1, IntervalMS: 900}) {
		t.Fatalf("or=%+v", got)
	}
	if got := (RetryRule{Attempts: 2, IntervalMS: 10}).Or(global); got != (RetryRule{Attempts: 2, IntervalMS: 10}) {
		t.Fatalf("explicit rule overwritten: %+v", got)
	}
	if d := (RetryRule{}).Interval(); d != 0 {
		t.Fatalf("unset interval=%v", d)
	}
}

// TestLLMRetryPolicyRoundTrip covers persistence, the interval conversion, both
// clamp direction and the unset-key default.
func TestLLMRetryPolicyRoundTrip(t *testing.T) {
	d := openTest(t)

	before, hadBefore, err := d.GetSetting(settingLLMRetryPolicy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if hadBefore {
			d.SetSetting(settingLLMRetryPolicy, before)
		} else {
			d.Exec(`DELETE FROM settings WHERE key=$1`, settingLLMRetryPolicy)
		}
	})

	want := LLMRetryPolicy{
		Connect: RetryRule{Attempts: 4, IntervalMS: 1500},
		Breaker: RetryRule{Attempts: 2, IntervalMS: 90_000},
		Intent:  RetryRule{Attempts: -1},
	}
	if err := d.SetLLMRetryPolicy(want); err != nil {
		t.Fatal(err)
	}
	if got := d.LLMRetryPolicy(); got != want {
		t.Fatalf("policy=%+v, want %+v", got, want)
	}
	if interval := d.LLMRetryPolicy().Breaker.Interval(); interval != 90*time.Second {
		t.Fatalf("breaker interval=%v, want 90s", interval)
	}

	if err := d.SetLLMRetryPolicy(LLMRetryPolicy{Stream: RetryRule{Attempts: 999, IntervalMS: 99_999_999}}); err != nil {
		t.Fatal(err)
	}
	if got := d.LLMRetryPolicy().Stream; got.Attempts != 20 || got.IntervalMS != maxRetryIntervalMS {
		t.Fatalf("stream=%+v, want the apply caps", got)
	}

	if _, err := d.Exec(`DELETE FROM settings WHERE key=$1`, settingLLMRetryPolicy); err != nil {
		t.Fatal(err)
	}
	if got := d.LLMRetryPolicy(); got != (LLMRetryPolicy{}) {
		t.Fatalf("unset policy=%+v, want zero", got)
	}
	// Malformed JSON degrades to the same zero policy.
	if err := d.SetSetting(settingLLMRetryPolicy, "{"); err != nil {
		t.Fatal(err)
	}
	if got := d.LLMRetryPolicy(); got != (LLMRetryPolicy{}) {
		t.Fatalf("malformed policy=%+v, want zero", got)
	}
}
