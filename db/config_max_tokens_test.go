// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import "testing"

// Both profile projections and every write branch must carry the output-cap
// columns. A shifted scan target would silently corrupt later fields.
func TestProfileOutputCapRoundTrip(t *testing.T) {
	d := openTest(t)

	id := saveTestProfile(t, d, &LLMProfile{
		Name: testName("t_maxtok_roundtrip"), Format: "openai", Model: "m", APIKey: "k",
		MaxTokens: 8192, MaxTokensField: "max_completion_tokens",
	})

	keyed, err := d.ProfileByID(id)
	if err != nil || keyed == nil {
		t.Fatalf("ProfileByID: %v/%v", keyed, err)
	}
	if keyed.MaxTokens != 8192 || keyed.MaxTokensField != "max_completion_tokens" {
		t.Fatalf("keyed load cap = %d/%q", keyed.MaxTokens, keyed.MaxTokensField)
	}

	list, err := d.ListProfiles()
	if err != nil {
		t.Fatal(err)
	}
	var hinted *LLMProfile
	for _, profile := range list {
		if profile.ID == id {
			hinted = profile
		}
	}
	if hinted == nil {
		t.Fatal("profile missing from ListProfiles")
	}
	if hinted.MaxTokens != 8192 || hinted.MaxTokensField != "max_completion_tokens" {
		t.Fatalf("list load cap = %d/%q", hinted.MaxTokens, hinted.MaxTokensField)
	}

	// The blank-key branch is the update path that is easiest to forget.
	keyed.APIKey = ""
	keyed.MaxTokens = 4096
	keyed.MaxTokensField = ""
	if _, err := d.SaveProfile(keyed); err != nil {
		t.Fatal(err)
	}
	after, err := d.ProfileByID(id)
	if err != nil || after == nil {
		t.Fatalf("reload: %v", err)
	}
	if after.MaxTokens != 4096 || after.MaxTokensField != "" {
		t.Fatalf("updated cap = %d/%q", after.MaxTokens, after.MaxTokensField)
	}
	if after.APIKey != "k" {
		t.Fatalf("blank key lost the stored secret: %q", after.APIKey)
	}
}

// Untouched rows read back as "no cap, default request key", the legacy shape.
func TestProfileOutputCapDefaults(t *testing.T) {
	d := openTest(t)

	id := saveTestProfile(t, d, &LLMProfile{
		Name: testName("t_maxtok_default"), Format: "openai", Model: "m", APIKey: "k",
	})
	profile, err := d.ProfileByID(id)
	if err != nil || profile == nil {
		t.Fatalf("ProfileByID: %v/%v", profile, err)
	}
	if profile.MaxTokens != 0 || profile.MaxTokensField != "" {
		t.Fatalf("default cap = %d/%q, want 0/\"\"", profile.MaxTokens, profile.MaxTokensField)
	}
}
