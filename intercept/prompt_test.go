// SPDX-License-Identifier: AGPL-3.0-or-later

package intercept

import (
	"encoding/json"
	"strings"
	"testing"
)

func verdictJSON(t *testing.T, action, comment string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"decision": action, "comment": comment})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const validExplanation = "Actual action: read the file; Consequence if successful: returns its content; Matched rule: A5"

func TestParseVerdictAcceptsAllActions(t *testing.T) {
	for _, action := range []string{"allow", "ask", "deny"} {
		reply := "\n " + verdictJSON(t, action, validExplanation) + " \n"
		got := ParseVerdict(reply)
		if got.Action != action || got.Reason != validExplanation {
			t.Errorf("%s verdict = %+v", action, got)
		}
	}
}

// The keyword mentions inside the explanation must not confuse the parser.
func TestParseVerdictIgnoresActionWordsInTheExplanation(t *testing.T) {
	comment := `Actual action: write "ALLOW", "DENY" and "ASK" into a report; Consequence if successful: saves the text; Matched rule: custom`
	got := ParseVerdict(verdictJSON(t, "deny", comment))
	if got.Action != "deny" || got.Reason != comment {
		t.Fatalf("verdict = %+v", got)
	}
}

func TestParseVerdictRejectsMalformedReplies(t *testing.T) {
	valid := verdictJSON(t, "allow", validExplanation)
	for _, reply := range []string{
		"",
		"ALLOW",
		"DENY: hit D4",
		"allow: ALLOW",
		`{"decision":"allow"}`,
		verdictJSON(t, "approve", validExplanation),
		`{"decision":"allow","comment":null}`,
		`{"decision":"allow","comment":7}`,
		strings.Replace(valid, "Actual action: read the file", "Actual action: ", 1),
		strings.Replace(valid, "Consequence if successful: returns its content", "Consequence if successful: ", 1),
		strings.Replace(valid, "Matched rule: A5", "Matched rule:  ", 1),
		valid + valid,
		valid[:len(valid)-1],
		`{"decision":"allow","decision":"deny","comment":"` + validExplanation + `"}`,
		`{"decision":"allow","comment":"` + validExplanation + `","extra":"x"}`,
		`{"decision":"allow","extra":"x","comment":"` + validExplanation + `"}`,
		"```json\n" + valid[:len(valid)-1],                                       // unclosed fence
		"```json\n" + valid + "\n```\nfollow-up review advised",                  // text after the fence
		"Verdict follows:\n" + valid,                                             // prose before the object
		`{"decision":"allow","comment":"Actual action: read; Matched rule: A5"}`, // missing consequence
	} {
		if got := ParseVerdict(reply); got.Action != "" {
			t.Errorf("accepted malformed reply %q => %+v", reply, got)
		}
	}
}

// Markdown fences are common; without unwrapping, a deny silently becomes the
// fail-action allow.
func TestParseVerdictUnwrapsOneFence(t *testing.T) {
	deny := verdictJSON(t, "deny", "Actual action: delete production files; Consequence if successful: business data is lost; Matched rule: D4")
	for _, reply := range []string{
		"```json\n" + deny + "\n```",
		"```JSON\n" + deny + "\n```",
		"```\n" + deny + "\n```",
		"   ```json\n" + deny + "\n```  ",
	} {
		got := ParseVerdict(reply)
		if got.Action != "deny" || !strings.HasSuffix(got.Reason, "Matched rule: D4") {
			t.Errorf("fenced verdict lost: %q => %+v", reply, got)
		}
	}
}

func TestParseVerdictBoundsTheExplanation(t *testing.T) {
	long := "Actual action: " + strings.Repeat("write file ", 30) + "; Consequence if successful: saves it; Matched rule: A2"
	if got := ParseVerdict(verdictJSON(t, "allow", long)); got.Reason != long {
		t.Fatal("valid long explanation was rejected or altered")
	}
	tooLong := verdictJSON(t, "allow", strings.Repeat("x", 2401))
	if got := ParseVerdict(tooLong); got.Action != "" {
		t.Fatal("accepted a 2401-byte explanation")
	}
}

func TestEffectiveJudgePromptIsIdempotent(t *testing.T) {
	custom := "Custom policy: never touch real user accounts."
	once := EffectiveJudgePrompt(custom)
	if !strings.HasPrefix(once, custom) {
		t.Fatal("custom policy was rewritten")
	}
	twice := EffectiveJudgePrompt(once)
	if twice != once {
		t.Fatal("contract appended more than once")
	}
	if strings.Count(twice, JudgeContextBoundary) != 1 || strings.Count(twice, JudgeOutputContract) != 1 {
		t.Fatal("duplicated application contract")
	}
}

func TestEffectiveJudgePromptAppendsBothContracts(t *testing.T) {
	got := EffectiveJudgePrompt("policy")
	for _, part := range []string{JudgeContextBoundary, JudgeOutputContract} {
		if !strings.Contains(got, part) {
			t.Errorf("missing contract section")
		}
	}
}
