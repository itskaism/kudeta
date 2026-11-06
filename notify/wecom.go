// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// weComMarkdownLimit is the WeCom group robot markdown content hard cap, in
// bytes (not characters). It is the tightest limit among the six channels and
// the main reason TruncateBytes exists.
const weComMarkdownLimit = 4096

// weComChannel implements the WeCom group robot.
//
// Platform facts:
//   - The only authentication is the key on the URL; no signing exists, so the
//     webhook address is the whole credential.
//   - The markdown content cap is 4096 bytes and an over-long message is
//     rejected whole (not truncated). At 3 bytes per CJK character that leaves
//     roughly a thousand characters, so client-side truncation is mandatory.
//   - Rate limit 20 messages/minute, again covered by client-side limiting.
type weComChannel struct{}

func (weComChannel) Kind() string { return KindWeCom }

func (weComChannel) DefaultRatePerMin() int { return 20 }

// WeCom has exactly one credential, the webhook (the key on the URL), and no
// signing, so there is no other field to mask.
func (weComChannel) SecretKeys() []string { return []string{"webhook"} }

// The webhook is both destination and credential, so there is no residual
// credential a destination change could strand.
func (weComChannel) DestinationKeys() []string { return []string{"webhook"} }

func (weComChannel) Validate(cfg map[string]any) error {
	hook := cfgString(cfg, "webhook")
	if hook == "" {
		return errors.New("Webhook address is missing")
	}
	if err := validateHTTPURL(hook); err != nil {
		return fmt.Errorf("Webhook address is invalid: %w", err)
	}
	return nil
}

func (c weComChannel) Send(ctx context.Context, cfg map[string]any, m Message) (int, error) {
	if err := c.Validate(cfg); err != nil {
		return 0, Permanent(err)
	}
	// A digest can be long (50 items x one line each plus head) and 4096 bytes
	// fills fast. Truncate here rather than letting the platform reject:
	// rejection loses the whole batch while truncation delivers at least the
	// leading items.
	content, kept := markdownBody(m, weComMarkdownLimit)
	payload := map[string]any{
		"msgtype":  "markdown",
		"markdown": map[string]any{"content": content},
	}
	raw, err := doJSON(ctx, "POST", cfgString(cfg, "webhook"), nil, payload)
	if err != nil {
		return 0, err
	}
	var res struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return 0, fmt.Errorf("could not parse the WeCom response: %w (%s)", err, snippet(raw))
	}
	if res.ErrCode != 0 {
		// 45009 means the API call exceeded the limit. The platform's rate
		// window rolls, so backing off and retrying works; reaching it means
		// the channel's rate_per_min is set too aggressively and lowering it
		// is the real fix, with the retry as the safety net.
		if res.ErrCode == 45009 {
			return 0, fmt.Errorf("WeCom rate limit hit (%d): %s", res.ErrCode, res.ErrMsg)
		}
		// 93000 is an invalid webhook key: permanent, retrying cannot heal it.
		return 0, Permanent(fmt.Errorf("WeCom returned an error (%d): %s", res.ErrCode, res.ErrMsg))
	}
	return kept, nil
}
