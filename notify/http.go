// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"
)

// allowLocalTargets decides whether deliveries may reach loopback and
// link-local addresses.
//
// Default is refuse. Those ranges are never where IM robots or public mail
// servers live, but they front sensitive things: another local service's admin
// port and the cloud metadata endpoint (169.254.169.254, which leaks instance
// credentials). The delivery address is admin-configured, but an XSS/CSRF'd
// admin session, or a second person sharing the JWT, can point a channel back
// at the box; doJSON puts the first 200 bytes of a 4xx/5xx body into
// last_error and the delivery history echoes it, a half-blind read primitive.
//
// A local SMTP relay (postfix on 127.0.0.1:25) is a common self-hosted setup,
// and a blanket ban would strand it, so the escape hatch is explicit rather
// than hardcoded: set KUDETA_NOTIFY_ALLOW_LOCAL=1 to allow.
//
// AllowLocalTargetsEnv is exported so tests can switch it deliberately; this
// package and the server tests run many fake receivers on 127.0.0.1, and with
// the guard on they would all be refused.
const AllowLocalTargetsEnv = "KUDETA_NOTIFY_ALLOW_LOCAL"

func allowLocalTargets() bool {
	v := strings.TrimSpace(os.Getenv(AllowLocalTargetsEnv))
	return v == "1" || strings.EqualFold(v, "true")
}

// isBlockedDialIP reports whether the IP belongs to the default-refused
// ranges.
//
// Refused: loopback, link-local (including the cloud metadata endpoint),
// unspecified and multicast. RFC1918 private networks are NOT refused:
// self-hosted Mattermost or SMTP relays on the intranet are legitimate, and
// blocking them makes the feature unusable in real deployments. The tradeoff
// is deliberate: block what is truly sensitive without breaking normal
// setups.
var (
	notifyBlockedPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),       // "this" network (routes to loopback on Linux)
		netip.MustParsePrefix("100.64.0.0/10"),   // CGNAT / Alibaba Cloud IMDS (100.100.100.200)
		netip.MustParsePrefix("fd00:ec2::254/128"), // AWS EC2 IPv6 IMDS
	}
	notifyNAT64WellKnown = netip.MustParsePrefix("64:ff9b::/96")
	notifyNAT64Local     = netip.MustParsePrefix("64:ff9b:1::/48")
	notifySIITPrefix     = netip.MustParsePrefix("::ffff:0:0:0/96")
	notify6to4Prefix     = netip.MustParsePrefix("2002::/16")
	notifyTeredoPrefix   = netip.MustParsePrefix("2001::/32")
)

func isBlockedDialIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	// IPv4-mapped IPv6 (::ffff:127.0.0.1) must be normalized first or the
	// check is bypassed.
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap()
	for _, prefix := range notifyBlockedPrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	if addr.Is6() {
		b := addr.As16()
		switch {
		case notifyNAT64WellKnown.Contains(addr), notifySIITPrefix.Contains(addr):
			// Embedded IPv4 in the trailing 4 bytes.
			return isBlockedDialIP(net.IP(b[12:16]))
		case notifyNAT64Local.Contains(addr):
			// Local-use NAT64 carries translated destinations; refuse unconditionally.
			return true
		case notify6to4Prefix.Contains(addr):
			// RFC 3056 6to4 embeds IPv4 in bytes 2..5 (e.g. 2002:a9fe:a9fe:: -> 169.254.169.254).
			return isBlockedDialIP(net.IP(b[2:6]))
		case notifyTeredoPrefix.Contains(addr):
			// RFC 4380 Teredo stores obfuscated IPv4 in bytes 12..15 XORed with 0xff.
			v4 := net.IP{b[12] ^ 0xff, b[13] ^ 0xff, b[14] ^ 0xff, b[15] ^ 0xff}
			return isBlockedDialIP(v4)
		}
	}
	return false
}

// blockInternalDial is the http.Transport dial Control hook and checks the
// target at connection time.
//
// The dial stage, not config validation, is the enforcement point: it also
// covers DNS rebinding (public IP at validation time, internal IP at connect
// time) and same-host redirects that move the path elsewhere.
func blockInternalDial(_, address string, _ syscall.RawConn) error {
	if allowLocalTargets() {
		return nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("could not parse the target address: %q", host)
	}
	if isBlockedDialIP(ip) {
		return fmt.Errorf("not sending to the local or link-local address %s (set %s=1 to reach a local service)", ip, AllowLocalTargetsEnv)
	}
	return nil
}

// notifyTransport adds only the dial guard to a clone of the default
// transport, preserving its pooling, HTTP/2, timeouts and proxy tuning.
var notifyTransport = func() *http.Transport {
	t, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return &http.Transport{}
	}
	clone := t.Clone()
	clone.DialContext = (&net.Dialer{Timeout: 10 * time.Second, Control: blockInternalDial}).DialContext
	return clone
}()

// httpClient is the client every channel delivers through.
//
// It deliberately does not reuse the project's global outbound proxy (the
// server's GlobalProxy): that proxy tunnels penetration traffic against
// targets and is often unstable, and notification availability must not be
// hostage to target-network jitter. IM pushes go direct. 15 seconds is the
// ceiling; slower peers are effectively down.
//
// Cross-host redirects are refused: these endpoints are fixed one-URL targets
// and the credentials of several channels (DingTalk access_token, WeCom key,
// Telegram bot token) live in the URL, so following a redirect to another host
// hands them over. Same-host hops (a trailing slash fixup) stay allowed.
var httpClient = &http.Client{
	Timeout:   15 * time.Second,
	Transport: notifyTransport,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if len(via) > 0 && req.URL.Host != via[0].URL.Host {
			return fmt.Errorf("redirects to another host are not allowed (%s → %s)", via[0].URL.Host, req.URL.Host)
		}
		return nil
	},
}

// respBodyLimit caps how much of a response is read. A broken peer can spew
// unbounded bytes and only the status code plus a short description are needed
// for the delivery history.
const respBodyLimit = 8 << 10

// doJSON performs one request and returns the response body (length-capped).
//
// A nil payload sends an empty body (GET, or platforms that take no body).
// Headers are attached as-is, for the generic webhook's custom headers.
//
// Error classification is this function's core duty: network-layer failures
// and 5xx/408/429 are retryable, other 4xx are permanent, because retrying a
// 403 only writes the same error into the log three more times.
func doJSON(ctx context.Context, method, url string, headers map[string]string, payload any) ([]byte, error) {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			// A marshal failure is a local bug (bad config field types);
			// retrying will not fix it.
			return nil, Permanent(fmt.Errorf("could not build the request body: %w", err))
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		// An invalid URL is almost always a misconfigured address, so
		// permanent. The raw error must not pass through either: url.Parse
		// error text contains the full address.
		return nil, Permanent(fmt.Errorf("request address is invalid: %s", redactRequestTarget(url)))
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		// Connection refused, DNS failure, timeout: usually transient, left to
		// the backoff retry.
		//
		// The text must be redacted before it escapes. http.Client.Do returns
		// *url.Error whose Error() is `Op "full URL": cause`, and the
		// credentials of these channels live in the URL. Unredacted, the
		// credential flows into notification_deliveries.last_error (plaintext
		// in the database), the delivery history response (bypassing the
		// channel config mask), server logs and the test-send 502 body.
		return nil, fmt.Errorf("request failed: %s", redactTransportError(err))
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, respBodyLimit))
	if readErr != nil {
		return nil, fmt.Errorf("could not read the response: %w", readErr)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return raw, nil
	}
	// 429 (rate limit) and 408 (timeout) deserve a retry; other 4xx are config
	// or permission problems and retrying is pointless.
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusRequestTimeout {
		return nil, fmt.Errorf("the remote server rate-limited the request or responded slowly (HTTP %d): %s", resp.StatusCode, snippet(raw))
	}
	if resp.StatusCode >= 500 {
		return nil, fmt.Errorf("the remote server returned an error (HTTP %d): %s", resp.StatusCode, snippet(raw))
	}
	return nil, Permanent(fmt.Errorf("the remote server rejected the request (HTTP %d): %s", resp.StatusCode, snippet(raw)))
}

// snippet squeezes a response body into a short single line for error
// messages. Responses carry newlines and padding that would wreck the
// last_error column layout.
func snippet(raw []byte) string {
	return OneLine(string(raw), 200)
}

// redactRequestTarget squeezes a delivery address down to "scheme://host/…".
//
// This is the package's only URL redaction shape and it is coarse on purpose:
// there is no universal way to know which URL part is a credential.
//
//	DingTalk   in the query      /robot/send?access_token=xxx
//	WeCom      in the query      /cgi-bin/webhook/send?key=xxx
//	Feishu     at the path tail  /open-apis/bot/v2/hook/<hook_id>
//	Telegram   mid-path          /bot<token>/sendMessage
//
// Keeping "the useful part" means patching per channel, and one missed channel
// is one credential leak. The host is enough to triage (DNS, connectivity,
// certificates); which bot it was comes from the masked tail hint in the
// channel config.
//
// An unparseable input returns a fixed placeholder; the raw string is never
// echoed.
func redactRequestTarget(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "(address cannot be parsed)"
	}
	return u.Scheme + "://" + u.Host + "/…"
}

// redactTransportError strips the address from a transport error and keeps the
// underlying cause.
//
// *url.Error is {Op, URL, Err} and Error() prints the URL. Reading the Err
// field directly beats string surgery, which would have to handle every
// URL-escaped variant reliably.
func redactTransportError(err error) string {
	var uerr *url.Error
	if errors.As(err, &uerr) {
		host := ""
		if u, parseErr := url.Parse(uerr.URL); parseErr == nil {
			host = u.Host
		}
		if uerr.Err != nil {
			return fmt.Sprintf("%s %s: %s", uerr.Op, host, uerr.Err)
		}
		return fmt.Sprintf("%s %s: unknown error", uerr.Op, host)
	}
	// Non-*url.Error errors (redirect-policy failures, third-party custom
	// errors) may still carry addresses; redact uniformly.
	return redactURLsInText(err.Error())
}

// redactURLsInText replaces every http(s) address in a text with its redacted
// form, the fallback for errors without structured fields (redirect policy
// errors, third-party custom errors). Only http/https prefixes are recognized,
// split on whitespace and quotes, which URLs cannot contain.
func redactURLsInText(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		rest := s[i:]
		if strings.HasPrefix(rest, "http://") || strings.HasPrefix(rest, "https://") {
			end := len(rest)
			if j := strings.IndexAny(rest, " \t\n\"'"); j >= 0 {
				end = j
			}
			b.WriteString(redactRequestTarget(rest[:end]))
			i += end
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}
