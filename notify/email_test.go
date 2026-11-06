// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// A real small SMTP peer: the risk in this channel is the conversation itself
// (greeting, auth, envelope, DATA), so mocking net/smtp would test nothing.
// Every stage can be made to answer a chosen reply code.
type fakeSMTP struct {
	ln net.Listener

	mailReply     string
	rcptReply     string
	dataReply     string
	endReply      string
	authReply     string
	startTLSReply string
	// advertiseAuth makes EHLO offer AUTH PLAIN.
	advertiseAuth bool
	// tlsCfg, when set, makes EHLO offer STARTTLS and switches the session to
	// TLS after the command.
	tlsCfg *tls.Config
	// implicitTLS wraps the accepted connection immediately.
	implicitTLS bool

	mu       sync.Mutex
	data     string
	commands []string
}

type smtpConn struct {
	conn net.Conn
	br   *bufio.Reader
}

func (c *smtpConn) send(line string) { _, _ = c.conn.Write([]byte(line + "\r\n")) }

func (c *smtpConn) read() (string, error) {
	line, err := c.br.ReadString('\n')
	return strings.TrimRight(line, "\r\n"), err
}

// newFakeSMTP starts a server. Options run before the accept loop, so fields
// are only written while the goroutine does not read them yet.
func newFakeSMTP(t *testing.T, configure ...func(*fakeSMTP)) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSMTP{ln: ln, mailReply: "250 OK", rcptReply: "250 OK"}
	f.dataReply, f.endReply = "354 end with <CRLF>.<CRLF>", "250 2.0.0 queued as FAKE1"
	f.authReply, f.startTLSReply = "235 2.7.0 Authentication successful", "220 go ahead"
	for _, fn := range configure {
		fn(f)
	}
	go f.serve()
	t.Cleanup(func() { ln.Close() })
	return f
}

func (f *fakeSMTP) hostPort(t *testing.T) (string, int) {
	t.Helper()
	addr, ok := f.ln.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatal("listener is not TCP")
	}
	return "127.0.0.1", addr.Port
}

func (f *fakeSMTP) record(cmd string) {
	f.mu.Lock()
	f.commands = append(f.commands, cmd)
	f.mu.Unlock()
}

func (f *fakeSMTP) saw(prefix string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.commands {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

func (f *fakeSMTP) body() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.data
}

func (f *fakeSMTP) serve() {
	conn, err := f.ln.Accept()
	if err != nil {
		return
	}
	defer conn.Close()
	if f.implicitTLS {
		tlsConn := tls.Server(conn, f.tlsCfg)
		if err := tlsConn.Handshake(); err != nil {
			return
		}
		conn = tlsConn
	}
	s := &smtpConn{conn: conn, br: bufio.NewReader(conn)}
	s.send("220 fake.local ESMTP ready")
	for {
		line, err := s.read()
		if err != nil {
			return
		}
		f.record(line)
		switch {
		case strings.HasPrefix(line, "EHLO"), strings.HasPrefix(line, "HELO"):
			s.send("250-fake.local")
			if f.tlsCfg != nil {
				s.send("250-STARTTLS")
			}
			if f.advertiseAuth {
				s.send("250-AUTH PLAIN")
			}
			s.send("250 8BITMIME")
		case line == "STARTTLS":
			s.send(f.startTLSReply)
			if !strings.HasPrefix(f.startTLSReply, "2") {
				continue
			}
			tlsConn := tls.Server(s.conn, f.tlsCfg)
			if err := tlsConn.Handshake(); err != nil {
				return
			}
			s = &smtpConn{conn: tlsConn, br: bufio.NewReader(tlsConn)}
		case strings.HasPrefix(line, "AUTH"):
			s.send(f.authReply)
		case strings.HasPrefix(line, "MAIL FROM"):
			s.send(f.mailReply)
		case strings.HasPrefix(line, "RCPT TO"):
			s.send(f.rcptReply)
		case line == "DATA":
			s.send(f.dataReply)
			if !strings.HasPrefix(f.dataReply, "3") {
				continue
			}
			var b strings.Builder
			for {
				dl, err := s.br.ReadString('\n')
				if err != nil {
					return
				}
				if strings.TrimRight(dl, "\r\n") == "." {
					break
				}
				b.WriteString(dl)
			}
			f.mu.Lock()
			f.data = b.String()
			f.mu.Unlock()
			s.send(f.endReply)
		case strings.HasPrefix(line, "QUIT"):
			s.send("221 bye")
			return
		default:
			s.send("250 OK")
		}
	}
}

func emailCfg(t *testing.T, f *fakeSMTP, extra map[string]any) map[string]any {
	t.Helper()
	host, port := f.hostPort(t)
	cfg := map[string]any{
		"host": host,
		"port": float64(port),
		"from": "from@example.com",
		"to":   []any{"a@example.com", "b@example.com"},
	}
	for k, v := range extra {
		cfg[k] = v
	}
	return cfg
}

// testCertPEM and testKeyPEM are made once in TestMain and trusted through
// SSL_CERT_FILE, because the channel verifies the peer with the system pool.
var testCertPEM, testKeyPEM []byte

func generateTestCert() (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), nil
}

// tlsConfig returns a server config using the trusted throwaway certificate.
func tlsConfig(t *testing.T) *tls.Config {
	t.Helper()
	pair, err := tls.X509KeyPair(testCertPEM, testKeyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}
}

func TestEmailSendCompletesTheSession(t *testing.T) {
	f := newFakeSMTP(t, func(f *fakeSMTP) { f.advertiseAuth = true })
	cfg := emailCfg(t, f, map[string]any{"username": "u", "password": "pw"})

	kept, err := (emailChannel{}).Send(context.Background(), cfg, digestMsg(2))
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	// Mail has no truncation, so both items count as delivered.
	if kept != 2 {
		t.Errorf("kept = %d, want 2", kept)
	}
	for _, want := range []string{"MAIL FROM:<from@example.com>", "RCPT TO:<a@example.com>", "RCPT TO:<b@example.com>", "DATA", "AUTH", "QUIT"} {
		if !f.saw(want) {
			t.Errorf("session lacks %q; commands: %v", want, f.commands)
		}
	}
	msg := f.body()
	if msg == "" {
		t.Fatal("DATA received no body")
	}
	if !strings.Contains(msg, "Content-Type: text/html") || !strings.Contains(msg, "base64") {
		t.Errorf("message headers wrong:\n%s", msg)
	}
	if !strings.Contains(msg, "To: a@example.com, b@example.com") {
		t.Errorf("all recipients belong in the To header:\n%s", msg)
	}
	parts := strings.SplitN(msg, "\r\n\r\n", 2)
	if len(parts) != 2 {
		t.Fatalf("no header/body split:\n%s", msg)
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(strings.TrimSpace(parts[1]), "\r\n", ""))
	if err != nil {
		t.Fatalf("body is not base64: %v", err)
	}
	if !strings.Contains(string(decoded), "<div") {
		t.Errorf("decoded body is not HTML: %.80s", decoded)
	}
}

func TestEmailSendWithoutUsernameSkipsAuth(t *testing.T) {
	f := newFakeSMTP(t, func(f *fakeSMTP) { f.advertiseAuth = true })
	if _, err := (emailChannel{}).Send(context.Background(), emailCfg(t, f, nil), alertMsg()); err != nil {
		t.Fatalf("send: %v", err)
	}
	if f.saw("AUTH") {
		t.Errorf("uninvited AUTH sent: %v", f.commands)
	}
}

func TestEmailSendUpgradesWithSTARTTLS(t *testing.T) {
	f := newFakeSMTP(t, func(f *fakeSMTP) { f.tlsCfg = tlsConfig(t) })
	cfg := emailCfg(t, f, map[string]any{"username": "u", "password": "pw", "tls": false})

	if err := (emailChannel{}).Validate(cfg); err != nil {
		t.Fatalf("validate: %v", err)
	}
	if _, err := (emailChannel{}).Send(context.Background(), cfg, alertMsg()); err != nil {
		t.Fatalf("send: %v", err)
	}
	if !f.saw("STARTTLS") {
		t.Error("STARTTLS was advertised but not used")
	}
	if !f.saw("AUTH") {
		t.Error("AUTH should follow the upgrade")
	}
}

func TestEmailSendImplicitTLS(t *testing.T) {
	f := newFakeSMTP(t, func(f *fakeSMTP) {
		f.tlsCfg = tlsConfig(t)
		f.implicitTLS = true
	})
	cfg := emailCfg(t, f, map[string]any{"tls": true})

	if _, err := (emailChannel{}).Send(context.Background(), cfg, alertMsg()); err != nil {
		t.Fatalf("send: %v", err)
	}
	if f.saw("STARTTLS") {
		t.Error("implicit TLS must not attempt STARTTLS")
	}
	if f.body() == "" {
		t.Error("no body captured")
	}
}

func TestEmailSendClassifiesStageReplies(t *testing.T) {
	cases := []struct {
		name      string
		mailReply string
		rcptReply string
		permanent bool
	}{
		{"recipient 550", "250 OK", "550 5.1.1 User unknown", true},
		{"recipient 553", "250 OK", "553 5.1.3 Bad syntax", true},
		{"recipient grey 450", "250 OK", "450 4.7.1 Greylisting", false},
		{"recipient 452", "250 OK", "452 4.2.2 Mailbox full", false},
		{"sender 553", "553 5.1.3 Bad sender", "250 OK", true},
		{"sender 451", "451 4.3.0 Temporary failure", "250 OK", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeSMTP(t, func(f *fakeSMTP) {
				f.mailReply = tc.mailReply
				f.rcptReply = tc.rcptReply
			})
			_, err := (emailChannel{}).Send(context.Background(), emailCfg(t, f, nil), alertMsg())
			if err == nil {
				t.Fatal("rejected envelope returned no error")
			}
			if got := IsPermanent(err); got != tc.permanent {
				t.Fatalf("permanent = %v, want %v (%v)", got, tc.permanent, err)
			}
			// The server reply has to survive for triage.
			code := strings.Fields(tc.rcptReply)[0]
			if tc.mailReply != "250 OK" {
				code = strings.Fields(tc.mailReply)[0]
			}
			if !strings.Contains(err.Error(), code) {
				t.Errorf("reply %q was dropped: %v", code, err)
			}
		})
	}
}

func TestEmailSendReportsStageNames(t *testing.T) {
	f := newFakeSMTP(t, func(f *fakeSMTP) { f.rcptReply = "550 no" })
	_, err := (emailChannel{}).Send(context.Background(), emailCfg(t, f, nil), alertMsg())
	if err == nil {
		t.Fatal("want an error")
	}
	if !strings.Contains(err.Error(), "recipient address a@example.com was rejected") {
		t.Errorf("message should name the stage and address: %v", err)
	}
}

func TestEmailSendRefusesPlaintextCredentials(t *testing.T) {
	f := newFakeSMTP(t, func(f *fakeSMTP) { f.advertiseAuth = true })
	_, port := f.hostPort(t)
	// 0.0.0.0 is reachable but not a loopback name, so net/smtp's PlainAuth
	// refuses the clekudetat session; the channel must explain the remedy and
	// mark it permanent.
	cfg := map[string]any{
		"host":     "0.0.0.0",
		"port":     float64(port),
		"from":     "a@example.com",
		"to":       []any{"b@example.com"},
		"username": "u",
		"password": "pw",
	}
	_, err := (emailChannel{}).Send(context.Background(), cfg, alertMsg())
	if err == nil {
		t.Fatal("plaintext credentials were sent")
	}
	if !IsPermanent(err) {
		t.Errorf("want a permanent error, got %v", err)
	}
	if !strings.Contains(err.Error(), "unencrypted") {
		t.Errorf("message should explain the encryption problem: %v", err)
	}
}

func TestEmailDialFailures(t *testing.T) {
	t.Run("connection refused", func(t *testing.T) {
		_, err := emailDial(context.Background(), "127.0.0.1:1", "127.0.0.1", false)
		if err == nil || !strings.Contains(err.Error(), "SMTP server connection failed") {
			t.Fatalf("message = %v", err)
		}
	})
	t.Run("bad greeting", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		go func() {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
			_, _ = c.Write([]byte("not smtp at all\r\n"))
		}()
		_, err = emailDial(context.Background(), ln.Addr().String(), "127.0.0.1", false)
		if err == nil || !strings.Contains(err.Error(), "SMTP handshake failed") {
			t.Fatalf("message = %v", err)
		}
	})
}

func TestSMTPReplyCode(t *testing.T) {
	cases := map[string]int{
		"550 5.1.1 no": 550,
		"450 grey":     450,
		"451":          451,
		"4xx":          0,
		"":             0,
		"12":           0,
		"999 ok":       999,
	}
	for text, want := range cases {
		if got := smtpReplyCode(text); got != want {
			t.Errorf("smtpReplyCode(%q) = %d, want %d", text, got, want)
		}
	}
}

func TestEmailValidate(t *testing.T) {
	cases := map[string]map[string]any{
		"missing host":  {"port": float64(25), "from": "a@b.c", "to": []any{"d@e.f"}},
		"missing port":  {"host": "h"},
		"port zero":     {"host": "h", "port": float64(0)},
		"port too high": {"host": "h", "port": float64(65536)},
		"missing from":  {"host": "h", "port": float64(25), "to": []any{"d@e.f"}},
		"missing to":    {"host": "h", "port": float64(25), "from": "a@b.c"},
	}
	for name, cfg := range cases {
		if err := (emailChannel{}).Validate(cfg); err == nil {
			t.Errorf("%s: validation passed", name)
		}
	}
	// String port and a single string recipient are tolerated.
	cfg := map[string]any{"host": "h", "port": " 587 ", "from": "a@b.c", "to": "d@e.f", "tls": "TRUE"}
	if err := (emailChannel{}).Validate(cfg); err != nil {
		t.Fatalf("tolerant config rejected: %v", err)
	}
	if cfgInt(cfg, "port") != 587 || !cfgBool(cfg, "tls") {
		t.Error("tolerant parsing failed")
	}
}

func TestEmailSendValidationFailureIsPermanent(t *testing.T) {
	f := newFakeSMTP(t)
	_, err := (emailChannel{}).Send(context.Background(), map[string]any{}, alertMsg())
	if err == nil || !IsPermanent(err) {
		t.Fatalf("want a permanent validation error, got %v", err)
	}
	if f.saw("EHLO") {
		t.Error("no connection should be opened before validation")
	}
}

func TestEmailSendAuthFailureIsPermanent(t *testing.T) {
	f := newFakeSMTP(t, func(f *fakeSMTP) {
		f.advertiseAuth = true
		f.authReply = "535 5.7.8 bad credentials"
	})
	cfg := emailCfg(t, f, map[string]any{"username": "u", "password": "pw"})
	_, err := (emailChannel{}).Send(context.Background(), cfg, alertMsg())
	if err == nil || !IsPermanent(err) {
		t.Fatalf("want a permanent auth error, got %v", err)
	}
	if !strings.Contains(err.Error(), "SMTP authentication failed") || !strings.Contains(err.Error(), "535") {
		t.Errorf("message = %v", err)
	}
}

func TestEmailSendSTARTTLSFailure(t *testing.T) {
	f := newFakeSMTP(t, func(f *fakeSMTP) {
		f.tlsCfg = tlsConfig(t)
		f.startTLSReply = "454 4.7.0 TLS not available"
	})
	_, err := (emailChannel{}).Send(context.Background(), emailCfg(t, f, nil), alertMsg())
	if err == nil || !strings.Contains(err.Error(), "STARTTLS failed") {
		t.Fatalf("message = %v", err)
	}
	// The upgrade failure is retryable; a later attempt may succeed.
	if IsPermanent(err) {
		t.Error("STARTTLS trouble is transient")
	}
}

func TestEmailSendDataStageFailures(t *testing.T) {
	t.Run("DATA refused", func(t *testing.T) {
		f := newFakeSMTP(t, func(f *fakeSMTP) { f.dataReply = "451 4.3.0 try later" })
		_, err := (emailChannel{}).Send(context.Background(), emailCfg(t, f, nil), alertMsg())
		if err == nil || !strings.Contains(err.Error(), "SMTP DATA failed") {
			t.Fatalf("message = %v", err)
		}
	})
	t.Run("submission rejected", func(t *testing.T) {
		f := newFakeSMTP(t, func(f *fakeSMTP) { f.endReply = "550 5.7.1 rejected" })
		_, err := (emailChannel{}).Send(context.Background(), emailCfg(t, f, nil), alertMsg())
		if err == nil || !strings.Contains(err.Error(), "submitting the mail failed") {
			t.Fatalf("message = %v", err)
		}
	})
}
