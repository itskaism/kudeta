// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"context"
	"errors"
	"sort"
	"strconv"
	"strings"
)

// Channel adapts one notification channel. Implementations are stateless: the
// same instance is reused concurrently across channel configs and all
// credentials arrive through the cfg argument.
type Channel interface {
	// Kind returns the channel type identifier and must equal the registry key.
	Kind() string
	// Validate runs when a config is saved and checks required fields and
	// formats. The error goes straight to the person configuring the channel,
	// so it must say which field is missing rather than a generic "invalid".
	Validate(cfg map[string]any) error
	// Send delivers one message and returns the number of items actually
	// delivered.
	//
	// The count matters because every platform caps message size and a digest
	// that overflows gets truncated. If the caller marked the whole batch as
	// delivered, the dropped items would vanish: invisible in the message and
	// recorded as success in the delivery history. Returning kept lets the
	// caller mark only the first kept items and leave the rest for the next
	// batch.
	//
	// A returned error means delivery failed; *PermanentError marks failures
	// that must not be retried. On error kept is meaningless and ignored.
	Send(ctx context.Context, cfg map[string]any, m Message) (int, error)
	// DefaultRatePerMin returns the channel's official suggested per-minute
	// delivery cap, used as the default rate limit for new channel instances.
	// 0 means no known limit.
	DefaultRatePerMin() int
	// SecretKeys names the credential fields of this channel's config. The API
	// masks these values on echo, and a masked value sent back on update keeps
	// the stored original. Only the implementation knows which fields are
	// credentials (WeCom's whole webhook URL is one, DingTalk's secret is only
	// part of it), so the knowledge lives here and the host must not guess.
	SecretKeys() []string
	// DestinationKeys names the config fields that decide where messages go.
	//
	// Like SecretKeys this is security-relevant: destination and credentials
	// are independent field sets, and if "change the address, keep the
	// credentials" were allowed, anyone who can edit a channel config could
	// send the stored real credentials to a server they control, defeating the
	// whole mask. See PrepareConfigUpdate.
	DestinationKeys() []string
}

// registry is the channel registry. Deliberately an explicit literal instead
// of init() self-registration: the full channel set is visible in one place,
// and a new channel without an implementation fails at compile time rather
// than through a runtime side effect.
var registry = map[string]Channel{
	KindDingTalk: dingTalkChannel{},
	KindFeishu:   feishuChannel{},
	KindWeCom:    weComChannel{},
	KindWebhook:  webhookChannel{},
	KindTelegram: telegramChannel{},
	KindEmail:    emailChannel{},
}

// Get returns the channel implementation for a kind.
func Get(kind string) (Channel, bool) {
	c, ok := registry[kind]
	return c, ok
}

// ValidKind reports whether kind is a supported channel type.
func ValidKind(kind string) bool {
	_, ok := registry[kind]
	return ok
}

// Kinds returns every supported channel type in ascending order, for stable UI
// dropdowns.
func Kinds() []string {
	out := make([]string, 0, len(registry))
	for k := range registry {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// PermanentError marks a delivery failure that must not be retried: wrong
// credentials, a rejecting target, a malformed request. Retrying only pays off
// for transient faults (network jitter, rate limits, remote 5xx); retrying a
// permanent failure burns the backoff budget and drowns the real error in
// retry logs.
type PermanentError struct{ Err error }

func (e *PermanentError) Error() string { return e.Err.Error() }
func (e *PermanentError) Unwrap() error { return e.Err }

// Permanent wraps err as a permanent failure. nil stays nil so callers can
// write `return Permanent(someCheck())`.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &PermanentError{Err: err}
}

// IsPermanent reports whether the error chain carries the permanent marker.
func IsPermanent(err error) bool {
	var pe *PermanentError
	return errors.As(err, &pe)
}

// ---- config readers ----
//
// Channel config comes from a JSONB column, so after decoding it is
// map[string]any where numbers are float64 and arrays are []any. These helpers
// centralize that conversion and tolerate the type drift users introduce by
// leaving form fields half-filled (a port typed as a string, for example).

// cfgString reads a string config value, trimmed on both ends; pasting from a
// web form easily carries whitespace.
func cfgString(cfg map[string]any, key string) string {
	v, ok := cfg[key]
	if !ok {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

// cfgInt reads an integer config value, accepting float64 (the JSON default)
// and string sources.
func cfgInt(cfg map[string]any, key string) int {
	switch v := cfg[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0
		}
		return n
	default:
		return 0
	}
}

// cfgBool reads a boolean config value, accepting the strings "true"/"1"/"yes".
func cfgBool(cfg map[string]any, key string) bool {
	switch v := cfg[key].(type) {
	case bool:
		return v
	case string:
		s := strings.ToLower(strings.TrimSpace(v))
		return s == "true" || s == "1" || s == "yes"
	default:
		return false
	}
}

// cfgStrings reads a string-slice config value, trimming and dropping empty
// entries.
func cfgStrings(cfg map[string]any, key string) []string {
	raw, ok := cfg[key].([]any)
	if !ok {
		// A single string is accepted too, for forms that submit one value.
		if s := cfgString(cfg, key); s != "" {
			return []string{s}
		}
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		s, ok := v.(string)
		if !ok {
			continue
		}
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// cfgMap reads a string-map config value (custom HTTP headers, for example),
// trimming keys and values and dropping empty keys.
func cfgMap(cfg map[string]any, key string) map[string]string {
	raw, ok := cfg[key].(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(raw))
	for k, v := range raw {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		s, ok := v.(string)
		if !ok {
			continue
		}
		out[k] = strings.TrimSpace(s)
	}
	return out
}
