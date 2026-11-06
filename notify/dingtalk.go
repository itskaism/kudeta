// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"time"
)

// dingTalkChannel implements the DingTalk custom robot.
//
// Platform facts that drive the choices here:
//   - One robot is capped at 20 messages/minute and over-sending is silently
//     dropped (HTTP can still be 200), so rate limiting must happen on the
//     client side (DefaultRatePerMin).
//   - Security settings are one of three: signing / custom keywords / IP
//     allowlist. Signing is the only one independent of message content, so
//     only signing is supported (robots with none configured also work).
//   - Success and failure both return HTTP 200; the body's errcode decides.
//     Not checking it would record failed deliveries as success.
type dingTalkChannel struct{}

func (dingTalkChannel) Kind() string { return KindDingTalk }

func (dingTalkChannel) DefaultRatePerMin() int { return 20 }

// The DingTalk webhook URL embeds the access_token, itself a credential, so
// the whole field is masked.
func (dingTalkChannel) SecretKeys() []string { return []string{"webhook", "secret"} }

// The destination is the webhook URL itself; changing it requires
// re-affirming the signing secret for the new address.
func (dingTalkChannel) DestinationKeys() []string { return []string{"webhook"} }

func (dingTalkChannel) Validate(cfg map[string]any) error {
	hook := cfgString(cfg, "webhook")
	if hook == "" {
		return errors.New("Webhook address is missing")
	}
	if err := validateHTTPURL(hook); err != nil {
		return fmt.Errorf("Webhook address is invalid: %w", err)
	}
	return nil
}

// Send delivers one message. A single message with a back-link uses an
// ActionCard (button included), everything else uses markdown.
func (c dingTalkChannel) Send(ctx context.Context, cfg map[string]any, m Message) (int, error) {
	hook := cfgString(cfg, "webhook")
	if err := c.Validate(cfg); err != nil {
		return 0, Permanent(err)
	}
	endpoint, err := dingTalkSignedURL(hook, cfgString(cfg, "secret"), time.Now())
	if err != nil {
		return 0, Permanent(err)
	}

	title := markdownTitle(m)
	// DingTalk markdown has no documented byte ceiling, but a cap still guards
	// against pathologically large evidence fields.
	text, kept := markdownBody(m, 20000)

	var payload any
	if !m.Batch && len(m.Items) == 1 && m.Items[0].DetailURL != "" {
		payload = map[string]any{
			"msgtype": "actionCard",
			"actionCard": map[string]any{
				"title":          title,
				"text":           text,
				"btnOrientation": "0",
				"singleTitle":    "View details",
				"singleURL":      m.Items[0].DetailURL,
			},
		}
	} else {
		payload = map[string]any{
			"msgtype":  "markdown",
			"markdown": map[string]any{"title": title, "text": text},
		}
	}

	raw, err := doJSON(ctx, "POST", endpoint, nil, payload)
	if err != nil {
		return 0, err
	}
	// DingTalk hides business errors inside HTTP 200.
	var res struct {
		ErrCode int    `json:"errcode"`
		ErrMsg  string `json:"errmsg"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return 0, fmt.Errorf("could not parse the DingTalk response: %w (%s)", err, snippet(raw))
	}
	if res.ErrCode != 0 {
		// 301000 is a signature check failure and 310000 a keyword mismatch;
		// both are configuration errors that retrying cannot heal.
		return 0, Permanent(fmt.Errorf("DingTalk returned an error (%d): %s", res.ErrCode, res.ErrMsg))
	}
	return kept, nil
}

// dingTalkSignedURL appends the timestamp and sign parameters per the official
// signing rule.
//
// The rule: the string-to-sign is timestamp + "\n" + secret, HMAC-SHA256 with
// the secret as the key too, base64-encoded then URL-encoded. The timestamp is
// in milliseconds. An empty secret returns the hook unchanged, supporting
// robots without signing.
func dingTalkSignedURL(hook, secret string, now time.Time) (string, error) {
	if secret == "" {
		return hook, nil
	}
	ts := strconv.FormatInt(now.UnixMilli(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "\n" + secret))
	sign := base64.StdEncoding.EncodeToString(mac.Sum(nil))

	u, err := url.Parse(hook)
	if err != nil {
		// The error must not pass through: url.Parse error text carries the
		// full address including the access_token.
		return "", fmt.Errorf("could not parse the webhook address: %s", redactRequestTarget(hook))
	}
	q := u.Query()
	q.Set("timestamp", ts)
	q.Set("sign", sign)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// validateHTTPURL checks that the address is parseable, its scheme supported,
// and literal IP targets not internal.
//
// Two subtleties:
//
//  1. Error text must be redacted. url.Parse returns *url.Error whose Error()
//     carries the full original address, and these addresses embed credentials
//     (DingTalk access_token, WeCom key, Telegram bot token, Feishu hook id).
//     Returning the raw error once leaked credentials through a "invalid
//     address" message into the 400 response of the test endpoint, the
//     last_error of every delivery, server logs and the delivery history.
//
//  2. Literal IPs are judged internal here; domains are left to the dial stage
//     (blockInternalDial is the real enforcement point and also covers DNS
//     rebinding). Checking here gives the operator a hint at save time instead
//     of waiting for the first failed delivery.
//
// Restricting the scheme is defensive: file:// and gopher:// make http.Client
// behave in surprising ways, and the scheme check already blocks them, but
// there is no reason to widen the surface.
func validateHTTPURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("could not parse the address (%s)", redactRequestTarget(raw))
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("only http and https are supported, got %q", u.Scheme)
	}
	if u.Host == "" {
		return errors.New("host name is missing")
	}
	if ip := net.ParseIP(u.Hostname()); ip != nil && isBlockedDialIP(ip) && !allowLocalTargets() {
		return fmt.Errorf("not sending to the local or link-local address %s (set %s=1 to reach a local service)", ip, AllowLocalTargetsEnv)
	}
	return nil
}
