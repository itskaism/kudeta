// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/smtp"
	"strconv"
	"strings"
	"time"
)

// emailDialTimeout / emailSessionTimeout bound connection setup and the whole
// SMTP session respectively. net/smtp has no timeout of its own; without these
// a stuck peer parks the delivery goroutine forever, and since the dispatcher
// processes deliveries serially that means the whole notification system
// stalls.
const (
	emailDialTimeout    = 10 * time.Second
	emailSessionTimeout = 45 * time.Second
)

// emailChannel delivers over SMTP.
type emailChannel struct{}

func (emailChannel) Kind() string { return KindEmail }

// Mail has no platform rate limit but should not flood inboxes either; a
// generous default.
func (emailChannel) DefaultRatePerMin() int { return 60 }

// Only the password is masked. SMTP host, account and recipients are not
// secrets and masking them would make editing tedious.
func (emailChannel) SecretKeys() []string { return []string{"password"} }

// host/port decide which server receives the password, and tls whether the
// transport is encrypted; any of the three changing requires re-affirming the
// password. That also forces "turn TLS off" to carry the credentials
// explicitly instead of being flipped in passing.
func (emailChannel) DestinationKeys() []string { return []string{"host", "port", "tls"} }

func (emailChannel) Validate(cfg map[string]any) error {
	if cfgString(cfg, "host") == "" {
		return errors.New("SMTP server address is missing")
	}
	port := cfgInt(cfg, "port")
	if port <= 0 || port > 65535 {
		return errors.New("SMTP port is invalid (must be in the 1-65535 range)")
	}
	if cfgString(cfg, "from") == "" {
		return errors.New("sender address is missing")
	}
	if len(cfgStrings(cfg, "to")) == 0 {
		return errors.New("at least one recipient address is required")
	}
	return nil
}

func (c emailChannel) Send(ctx context.Context, cfg map[string]any, m Message) (int, error) {
	if err := c.Validate(cfg); err != nil {
		return 0, Permanent(err)
	}
	host := cfgString(cfg, "host")
	port := cfgInt(cfg, "port")
	from := cfgString(cfg, "from")
	to := cfgStrings(cfg, "to")
	username := cfgString(cfg, "username")
	password := cfgString(cfg, "password")
	implicitTLS := cfgBool(cfg, "tls")

	msg, err := buildEmailMessage(from, to, m)
	if err != nil {
		return 0, Permanent(err)
	}

	addr := net.JoinHostPort(host, strconv.Itoa(port))
	client, err := emailDial(ctx, addr, host, implicitTLS)
	if err != nil {
		return 0, err
	}
	defer client.Close()

	// STARTTLS: upgrade when the peer offers it. Credentials must not cross a
	// plaintext session (see the auth note below).
	if !implicitTLS {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
				return 0, fmt.Errorf("STARTTLS failed: %w", err)
			}
		}
	}
	if username != "" {
		if err := client.Auth(smtp.PlainAuth("", username, password, host)); err != nil {
			// smtp.PlainAuth refuses to send credentials over an unencrypted
			// connection (unless the target is localhost). That is correct
			// security behavior and must not be bypassed, but the reason has
			// to be translated, otherwise the operator sees only
			// "unencrypted connection" and no way forward.
			if strings.Contains(err.Error(), "unencrypted connection") {
				return 0, Permanent(fmt.Errorf("credentials were not sent: the connection is unencrypted. Enable TLS, use port 465 (implicit TLS), or check \"Use TLS\" (%w)", err))
			}
			return 0, Permanent(fmt.Errorf("SMTP authentication failed: %w", err))
		}
	}
	if err := client.Mail(from); err != nil {
		return 0, smtpStageError(fmt.Sprintf("sender address %s was rejected", from), err)
	}
	for _, rcpt := range to {
		if err := client.Rcpt(rcpt); err != nil {
			return 0, smtpStageError(fmt.Sprintf("recipient address %s was rejected", rcpt), err)
		}
	}
	w, err := client.Data()
	if err != nil {
		return 0, fmt.Errorf("SMTP DATA failed: %w", err)
	}
	if _, err := w.Write([]byte(msg)); err != nil {
		return 0, fmt.Errorf("writing the mail body failed: %w", err)
	}
	if err := w.Close(); err != nil {
		return 0, fmt.Errorf("submitting the mail failed: %w", err)
	}
	// A Quit failure does not change the fact that the server accepted the
	// mail, so its error is dropped.
	_ = client.Quit()
	// Mail has no length truncation (the HTML body ships whole), so the whole
	// batch counts as delivered.
	return len(m.Items), nil
}

// emailDial establishes the SMTP connection.
//
// implicitTLS=true uses the "TLS immediately on connect" style of port 465;
// false connects plaintext on 25/587 and upgrades via STARTTLS afterwards.
// They must not be mixed: a plaintext greeting on 465 gets the connection cut.
//
// The session deadline is set at dial time (not retroactively) because
// net/smtp's Client hides the underlying connection in an unexported field;
// once the connection is handed over only a pre-set deadline can bound the
// session, and this also covers the handshake phase.
//
// Control carries blockInternalDial so SMTP shares the HTTP channels' guard.
// Without it SMTP would be the one SSRF hole: host 169.254.169.254 or
// 127.0.0.1 connects directly, and a failed smtp.NewClient handshake wraps the
// peer's reply line into the error, which flows through last_error into the
// delivery history, the same half-blind read primitive the HTTP channels
// already closed; the connect-refused vs timeout timing difference also probes
// ports. The dial stage is the enforcement point and covers DNS rebinding.
func emailDial(ctx context.Context, addr, host string, implicitTLS bool) (*smtp.Client, error) {
	d := &net.Dialer{Timeout: emailDialTimeout, Control: blockInternalDial}
	var conn net.Conn
	var err error
	if implicitTLS {
		conn, err = tls.DialWithDialer(d, "tcp", addr, &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12})
	} else {
		conn, err = d.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, fmt.Errorf("SMTP server connection failed: %w", err)
	}
	_ = conn.SetDeadline(time.Now().Add(emailSessionTimeout))
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("SMTP handshake failed: %w", err)
	}
	return client, nil
}

// smtpStageError splits an SMTP-stage failure into retryable and permanent by
// reply code.
//
// The distinction is mandatory because SMTP 4xx and 5xx mean opposite things:
//   - 4xx (450 greylisting, 451 local error, 452 storage full) is a temporary
//     refusal, properly answered by retrying later; greylisting in particular
//     fires on nearly every first delivery.
//   - 5xx (550 unknown user, 553 bad address syntax) is a permanent refusal
//     and retrying is pointless.
//
// Classifying everything as permanent would send every push from a
// greylisting mail server straight to failed on first attempt, the exact
// scenario where automatic retry is supposed to shine. The reply code is read
// from the first three characters of the error text; no readable code means
// retryable (better one extra try than killing a maybe-transient failure).
func smtpStageError(what string, err error) error {
	code := smtpReplyCode(err.Error())
	if code >= 500 && code < 600 {
		return Permanent(fmt.Errorf("%s: %w", what, err))
	}
	return fmt.Errorf("%s: %w", what, err)
}

// smtpReplyCode reads the leading three-digit reply from an SMTP error text,
// 0 when absent. net/smtp does not export the code; the format is
// "450 4.7.1 ...".
func smtpReplyCode(text string) int {
	if len(text) < 3 {
		return 0
	}
	n, err := strconv.Atoi(text[:3])
	if err != nil {
		return 0
	}
	return n
}

// buildEmailMessage assembles the complete RFC 5322 mail.
//
// The body is base64-encoded for two reasons: SMTP caps a line at 1000 bytes
// and HTML bodies (digest mail especially) easily exceed it, and base64 never
// produces a line starting with "." so SMTP dot-stuffing never comes up.
func buildEmailMessage(from string, to []string, m Message) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "From: %s\r\n", from)
	fmt.Fprintf(&b, "To: %s\r\n", strings.Join(to, ", "))
	// A CJK subject must be RFC 2047 encoded or clients show mojibake.
	fmt.Fprintf(&b, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", htmlTitle(m)))
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/html; charset=\"UTF-8\"\r\n")
	b.WriteString("Content-Transfer-Encoding: base64\r\n")
	// Mail has no hard length cap, so the body is not truncated.
	b.WriteString("\r\n")
	encoded := base64.StdEncoding.EncodeToString([]byte(htmlBody(m, 0)))
	// Wrap base64 at 76 characters per RFC 2045.
	for len(encoded) > 76 {
		b.WriteString(encoded[:76] + "\r\n")
		encoded = encoded[76:]
	}
	b.WriteString(encoded + "\r\n")
	return b.String(), nil
}
