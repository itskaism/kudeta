// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"errors"
	"strings"
	"testing"
)

func TestMaskedValue(t *testing.T) {
	const secret = "abcdef123456"
	got := MaskedValue(secret)
	if !IsMasked(got) {
		t.Fatalf("a masked value must carry the marker: %q", got)
	}
	if strings.Contains(got, "abcdef") {
		t.Fatalf("the body must be hidden: %q", got)
	}
	// Only the last six bytes survive, as a recognition hint.
	if !strings.HasSuffix(got, "123456") {
		t.Fatalf("the six-byte tail hint is missing: %q", got)
	}
	if got != MaskedPrefix+":…"+"123456" {
		t.Fatalf("unexpected shape: %q", got)
	}
}

func TestMaskedValueShortSecretHasNoHint(t *testing.T) {
	// With six bytes or fewer, the hint would be the whole credential.
	for _, s := range []string{"", "a", "abc", "abcdef"} {
		if got := MaskedValue(s); got != MaskedPrefix {
			t.Errorf("len=%d should yield the bare marker, got %q", len(s), got)
		}
	}
}

func TestIsMasked(t *testing.T) {
	cases := map[string]bool{
		MaskedPrefix:                 true,
		MaskedPrefix + ":…abcdef":    true,
		"":                           false,
		"plain":                      false,
		"x" + MaskedPrefix:           false,
		" " + MaskedPrefix:           false,
		MaskedPrefix + "abcdefghijk": true,
	}
	for in, want := range cases {
		if got := IsMasked(in); got != want {
			t.Errorf("IsMasked(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestMaskConfigMasksSecretsOnly(t *testing.T) {
	cfg := map[string]any{
		"webhook": "https://example.com/hook?access_token=SECRET",
		"secret":  "SECret123456",
		"port":    float64(587),
		"tls":     true,
	}
	got := MaskConfig(KindDingTalk, cfg)
	for _, k := range []string{"webhook", "secret"} {
		s, ok := got[k].(string)
		if !ok || !IsMasked(s) {
			t.Errorf("%s should be masked, got %#v", k, got[k])
		}
	}
	if got["port"] != float64(587) || got["tls"] != true {
		t.Errorf("non-secret fields must pass through: %#v", got)
	}
}

// A non-string credential value (the webhook headers object) is masked as one
// opaque unit; per-subkey masking would need per-channel rules.
func TestMaskConfigMasksNonStringSecretAsUnit(t *testing.T) {
	cfg := map[string]any{"url": "https://example.com/hook", "headers": map[string]any{"Authorization": "Bearer x"}}
	got := MaskConfig(KindWebhook, cfg)
	if got["headers"] != MaskedPrefix {
		t.Fatalf("object credential should collapse to the marker, got %#v", got["headers"])
	}
	if got["url"] != MaskedValue("https://example.com/hook") {
		t.Errorf("string credential should be masked with a hint, got %#v", got["url"])
	}
}

func TestMaskConfigUnknownKindIsEmpty(t *testing.T) {
	got := MaskConfig("no-such-kind", map[string]any{"webhook": "https://x/y?token=LEAK"})
	if len(got) != 0 {
		t.Fatalf("unknown kind must not echo possibly-credentialed content: %#v", got)
	}
}

func TestMaskConfigDoesNotMutateInput(t *testing.T) {
	cfg := map[string]any{"webhook": "https://example.com/hook", "secret": "SECret123456"}
	out := MaskConfig(KindDingTalk, cfg)
	if IsMasked(cfg["secret"].(string)) || IsMasked(cfg["webhook"].(string)) {
		t.Fatal("input map was mutated")
	}
	out["secret"] = "changed"
	if cfg["secret"] != "SECret123456" {
		t.Fatal("output must be a distinct map")
	}
}

func TestMergeConfig(t *testing.T) {
	stored := map[string]any{"webhook": "https://real/hook", "secret": "REAL", "method": "POST"}
	got := MergeConfig(stored, map[string]any{
		"webhook": MaskedValue("https://real/hook"),
		"secret":  "",
		"method":  "PUT",
		"extra":   float64(1),
	})
	if got["webhook"] != "https://real/hook" {
		t.Errorf("masked incoming keeps the stored value, got %#v", got["webhook"])
	}
	if _, ok := got["secret"]; ok {
		t.Errorf("blank incoming deletes the key, got %#v", got["secret"])
	}
	if got["method"] != "PUT" {
		t.Errorf("plain values overwrite, got %#v", got["method"])
	}
	if got["extra"] != float64(1) {
		t.Errorf("new non-string values are copied, got %#v", got["extra"])
	}
	if stored["secret"] != "REAL" || stored["method"] != "POST" {
		t.Error("stored map was mutated")
	}
}

func TestMergeConfigKeepsUnmentionedKeys(t *testing.T) {
	stored := map[string]any{"host": "smtp.example.com", "port": float64(587), "password": "pw"}
	got := MergeConfig(stored, map[string]any{"port": float64(465)})
	if got["host"] != "smtp.example.com" || got["password"] != "pw" {
		t.Fatalf("unmentioned keys must survive: %#v", got)
	}
	if got["port"] != float64(465) {
		t.Fatalf("mentioned key must update: %#v", got["port"])
	}
}

func TestPrepareConfigUpdateUnknownKind(t *testing.T) {
	if _, err := PrepareConfigUpdate("nope", map[string]any{}, map[string]any{}); err == nil {
		t.Fatal("unknown kind must fail")
	} else if !strings.Contains(err.Error(), `"nope"`) {
		t.Errorf("error should quote the kind: %v", err)
	}
}

// The core security invariant: a changed destination without a fresh stance on
// every credential means the stored credentials would travel to the new host.
func TestPrepareConfigUpdateBlocksDestinationSwap(t *testing.T) {
	cases := []struct {
		name     string
		kind     string
		stored   map[string]any
		incoming map[string]any
		missing  string
	}{
		{
			name:     "webhook url swap keeps the Authorization header",
			kind:     KindWebhook,
			stored:   map[string]any{"url": "https://legit.example/hook", "headers": map[string]any{"Authorization": "Bearer REAL"}},
			incoming: map[string]any{"url": "https://attacker.tld/hook"},
			missing:  "headers",
		},
		{
			name:     "telegram base_url swap keeps the bot token",
			kind:     KindTelegram,
			stored:   map[string]any{"bot_token": "123:REAL", "chat_id": "1", "base_url": "https://api.telegram.org"},
			incoming: map[string]any{"base_url": "https://attacker.tld"},
			missing:  "bot_token",
		},
		{
			name:     "telegram masked token still counts as missing",
			kind:     KindTelegram,
			stored:   map[string]any{"bot_token": "123:REAL", "chat_id": "1", "base_url": "https://api.telegram.org"},
			incoming: map[string]any{"base_url": "https://attacker.tld", "bot_token": MaskedValue("123:REAL")},
			missing:  "bot_token",
		},
		{
			name:     "email host swap keeps the password",
			kind:     KindEmail,
			stored:   map[string]any{"host": "smtp.corp", "port": 587, "password": "REAL", "from": "a@b.c", "to": []any{"d@e.f"}},
			incoming: map[string]any{"host": "smtp.attacker.tld"},
			missing:  "password",
		},
		{
			name:     "enabling TLS is a transport change",
			kind:     KindEmail,
			stored:   map[string]any{"host": "smtp.corp", "port": 587, "tls": false, "password": "REAL", "from": "a@b.c", "to": []any{"d@e.f"}},
			incoming: map[string]any{"tls": true},
			missing:  "password",
		},
		{
			name:     "dingtalk webhook swap keeps the signing secret",
			kind:     KindDingTalk,
			stored:   map[string]any{"webhook": "https://oapi.dingtalk.com/robot/send?access_token=OLD", "secret": "REAL"},
			incoming: map[string]any{"webhook": "https://attacker.tld/hook"},
			missing:  "secret",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			merged, err := PrepareConfigUpdate(tc.kind, tc.stored, tc.incoming)
			if err == nil {
				t.Fatalf("swap accepted, config %#v", merged)
			}
			var typed *ErrDestinationChangedWithoutCredentials
			if !errors.As(err, &typed) {
				t.Fatalf("want the typed error, got %T: %v", err, err)
			}
			if len(typed.Changed) == 0 {
				t.Error("Changed must name the destination key")
			}
			found := false
			for _, k := range typed.Missing {
				if k == tc.missing {
					found = true
				}
			}
			if !found {
				t.Fatalf("Missing should name %q, got %v", tc.missing, typed.Missing)
			}
			if !strings.Contains(err.Error(), tc.missing) {
				t.Errorf("message should name %q: %v", tc.missing, err)
			}
		})
	}
}

func TestPrepareConfigUpdateAllowsLegitimateEdits(t *testing.T) {
	cases := []struct {
		name     string
		kind     string
		stored   map[string]any
		incoming map[string]any
	}{
		{
			name:     "unchanged config echoed with masks",
			kind:     KindWebhook,
			stored:   map[string]any{"url": "https://legit.example/hook", "headers": map[string]any{"Authorization": "Bearer REAL"}},
			incoming: map[string]any{"url": MaskedValue("https://legit.example/hook")},
		},
		{
			name:     "non-destination edit",
			kind:     KindWebhook,
			stored:   map[string]any{"url": "https://legit.example/hook", "method": "POST"},
			incoming: map[string]any{"method": "PUT"},
		},
		{
			name:     "address and new credential together",
			kind:     KindWebhook,
			stored:   map[string]any{"url": "https://old.example/hook", "headers": map[string]any{"Authorization": "Bearer OLD"}},
			incoming: map[string]any{"url": "https://new.example/hook", "headers": map[string]any{"Authorization": "Bearer NEW"}},
		},
		{
			name:     "address change with an explicit credential clear",
			kind:     KindWebhook,
			stored:   map[string]any{"url": "https://old.example/hook", "headers": map[string]any{"Authorization": "Bearer OLD"}},
			incoming: map[string]any{"url": "https://new.example/hook", "headers": ""},
		},
		{
			name:     "chat id is a recipient, not a destination",
			kind:     KindTelegram,
			stored:   map[string]any{"bot_token": "t", "chat_id": "1", "base_url": "https://api.telegram.org"},
			incoming: map[string]any{"chat_id": "-100200"},
		},
		{
			name:     "recipients are not a destination",
			kind:     KindEmail,
			stored:   map[string]any{"host": "smtp.corp", "port": 587, "password": "PW", "from": "a@b.c", "to": []any{"x@y.z"}},
			incoming: map[string]any{"to": []any{"new@y.z"}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			merged, err := PrepareConfigUpdate(tc.kind, tc.stored, tc.incoming)
			if err != nil {
				t.Fatalf("legitimate edit rejected: %v", err)
			}
			if merged == nil {
				t.Fatal("a merge result is expected")
			}
		})
	}
}

// The same port as int and as float64 is not a change; otherwise every
// untouched save would demand the password again.
func TestPrepareConfigUpdatePortTypeTolerance(t *testing.T) {
	stored := map[string]any{"host": "smtp.corp", "port": float64(587), "password": "PW"}
	if _, err := PrepareConfigUpdate(KindEmail, stored, map[string]any{"port": 587}); err != nil {
		t.Fatalf("equal port of another numeric type is no change: %v", err)
	}
	if _, err := PrepareConfigUpdate(KindEmail, stored, map[string]any{"port": 25}); err == nil {
		t.Fatal("a real port change must demand the password")
	}
}

// A destination field that is legitimately blank must not flip to "changed"
// on the second save, when MergeConfig has already deleted the key.
func TestPrepareConfigUpdateBlankDestinationIsStable(t *testing.T) {
	stored := map[string]any{"bot_token": "123:ABC", "chat_id": "-100", "base_url": ""}
	submit := func() map[string]any {
		return map[string]any{
			"bot_token": MaskedValue("123:ABC"),
			"chat_id":   "-100",
			"base_url":  "",
		}
	}
	first, err := PrepareConfigUpdate(KindTelegram, stored, submit())
	if err != nil {
		t.Fatalf("first save rejected: %v", err)
	}
	if _, ok := first["base_url"]; ok {
		t.Fatal("precondition: the blank key should have been deleted")
	}
	second, err := PrepareConfigUpdate(KindTelegram, first, submit())
	if err != nil {
		t.Fatalf("second save rejected: %v", err)
	}
	if second["bot_token"] != "123:ABC" {
		t.Fatalf("credential must survive, got %#v", second["bot_token"])
	}
	if _, err := PrepareConfigUpdate(KindTelegram, second, submit()); err != nil {
		t.Fatalf("third save rejected: %v", err)
	}
}

// Blank and absent compare equal, but a real transition to or from the blank
// state is still a destination change.
func TestPrepareConfigUpdateStillGuardsBlankTransitions(t *testing.T) {
	official := map[string]any{"bot_token": "123:ABC", "chat_id": "-100"}
	if _, err := PrepareConfigUpdate(KindTelegram, official, map[string]any{
		"bot_token": MaskedValue("123:ABC"),
		"base_url":  "https://proxy.attacker.tld",
	}); err == nil {
		t.Fatal("blank -> custom address must demand the token")
	}
	proxied := map[string]any{"bot_token": "123:ABC", "base_url": "https://proxy.internal/bot"}
	if _, err := PrepareConfigUpdate(KindTelegram, proxied, map[string]any{
		"bot_token": MaskedValue("123:ABC"),
		"base_url":  "",
	}); err == nil {
		t.Fatal("custom address -> blank must demand the token")
	}
}

// A mask sentinel buried inside an object would be stored literally and break
// auth later, so it is rejected even when no address changed.
func TestPrepareConfigUpdateRejectsMaskedInsideContainers(t *testing.T) {
	stored := map[string]any{"url": "https://legit.example/hook", "headers": map[string]any{"Authorization": "Bearer REAL"}}
	_, err := PrepareConfigUpdate(KindWebhook, stored, map[string]any{
		"headers": map[string]any{"Authorization": MaskedPrefix},
	})
	if err == nil {
		t.Fatal("a nested sentinel must be rejected")
	}
	if !strings.Contains(err.Error(), MaskedPrefix) || !strings.Contains(err.Error(), "headers") {
		t.Errorf("message should name field and marker: %v", err)
	}
	// The whole object as a real value stays acceptable.
	if _, err := PrepareConfigUpdate(KindWebhook, stored, map[string]any{
		"headers": map[string]any{"Authorization": "Bearer NEW"},
	}); err != nil {
		t.Fatalf("a whole new object must pass: %v", err)
	}
}

// A string secret containing the marker only incidentally is fine (the string
// is masked wholesale by the caller), but an object carrying it is not.
func TestRejectMaskedInContainersSkipsStrings(t *testing.T) {
	if err := rejectMaskedInContainers(map[string]any{"headers": MaskedPrefix}, []string{"headers"}); err != nil {
		t.Fatalf("a plain masked string must pass: %v", err)
	}
	if err := rejectMaskedInContainers(map[string]any{"headers": []any{MaskedPrefix}}, []string{"headers"}); err == nil {
		t.Fatal("a container with a nested sentinel must be rejected")
	}
	if err := rejectMaskedInContainers(map[string]any{}, []string{"headers"}); err != nil {
		t.Fatalf("absent key must pass: %v", err)
	}
}

func TestRegistryDeclaresCredentialAndDestinationKeys(t *testing.T) {
	if len(registry) == 0 {
		t.Fatal("empty registry")
	}
	for kind, ch := range registry {
		if len(ch.SecretKeys()) == 0 {
			t.Errorf("%s declares no credential keys; its config would echo in clear", kind)
		}
		if len(ch.DestinationKeys()) == 0 {
			t.Errorf("%s declares no destination keys; the swap guard cannot cover it", kind)
		}
	}
}

func TestConfigValueHelpersWithUnmarshallableInput(t *testing.T) {
	// A function value cannot be JSON-marshalled. A container carrying one is
	// skipped rather than rejected, and comparison falls back to "changed".
	if err := rejectMaskedInContainers(map[string]any{"headers": func() {}}, []string{"headers"}); err != nil {
		t.Errorf("unmarshallable value should be skipped: %v", err)
	}
	if sameConfigValue(func() {}, func() {}) {
		t.Error("unmarshallable values should compare unequal")
	}
	if sameConfigValue(nil, "") != true {
		t.Error("nil and blank compare equal")
	}
	if sameConfigValue("a", "b") {
		t.Error("different strings compare unequal")
	}
}
