// SPDX-License-Identifier: AGPL-3.0-or-later

package traffic

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func recordPassiveFixture(t *testing.T, tr *Traffic, taskID int64, ex ObservedExchange) string {
	t.Helper()
	if ex.CapturedAt.IsZero() {
		ex.CapturedAt = time.Now()
	}
	id, err := tr.RecordObserved(ex, ExchangeSource{TaskID: taskID, CapturedAt: ex.CapturedAt})
	if err != nil {
		t.Fatalf("RecordObserved(%s): %v", ex.URL, err)
	}
	return id
}

func findPassiveRule(findings []PassiveFinding, ruleID string) *PassiveFinding {
	for i := range findings {
		if findings[i].RuleID == ruleID {
			return &findings[i]
		}
	}
	return nil
}

func makeTestJWT(headerJSON, payloadJSON, sig string) string {
	h := base64.RawURLEncoding.EncodeToString([]byte(headerJSON))
	p := base64.RawURLEncoding.EncodeToString([]byte(payloadJSON))
	return h + "." + p + "." + sig
}

func TestPassiveScanSecretLeakAndRedaction(t *testing.T) {
	tr, _ := openTraffic(t)

	awsSecret := "AKIA" + "1234567890ABCDEF"
	ghSecret := "ghp" + "_1234567890abcdef1234567890abcdef1234"
	glSecret := "glpat" + "-abcdefghijklmnopqrst1234"
	stripeSecret := "sk_live" + "_51AbCdEfGhIjKlMnOpQrStUvWxYz"
	slackSecret := "xoxb" + "-1234567890-1234567890-abcdef123456"
	googleSecret := "AIza" + "SyD-1234567890abcdefGHIJKLMNO_pqrst"
	pemBody := "MIIEpAIBAAKCAQEA" + "7VJTUt9Us8cKjMzEfYyjiWA4R4/M2bS1+fWIcPm1"

	cases := []struct {
		name     string
		path     string
		headers  http.Header
		body     string
		rawToken string
	}{
		{"aws", "/cfg/aws", http.Header{"Content-Type": {"application/json"}}, `{"key":"` + awsSecret + `"}`, awsSecret},
		{"github", "/cfg/gh", http.Header{"Content-Type": {"text/plain"}}, "token=" + ghSecret, ghSecret},
		{"gitlab", "/cfg/gl", http.Header{"Content-Type": {"text/plain"}}, "gitlab=" + glSecret, glSecret},
		{"stripe", "/cfg/stripe", http.Header{"Content-Type": {"application/json"}}, `{"stripe":"` + stripeSecret + `"}`, stripeSecret},
		{"slack", "/cfg/slack", http.Header{"Content-Type": {"text/plain"}}, "slack=" + slackSecret, slackSecret},
		{"google", "/cfg/google", http.Header{"Content-Type": {"text/plain"}}, "gkey=" + googleSecret, googleSecret},
		{"pem", "/cfg/key", http.Header{"Content-Type": {"text/plain"}}, "-----BEGIN RSA PRIVATE KEY-----\n" + pemBody + "\n-----END RSA PRIVATE KEY-----", pemBody},
		{"header", "/cfg/hdr", http.Header{"Content-Type": {"text/plain"}, "X-Debug-Key": {awsSecret}}, "ok", awsSecret},
	}

	for _, tc := range cases {
		recordPassiveFixture(t, tr, 1, ObservedExchange{
			Method: "GET", URL: "https://secrets.example.com" + tc.path, Status: 200,
			ResponseHeaders: tc.headers, ResponseBody: []byte(tc.body),
		})
	}

	findings, err := tr.PassiveScan(context.Background(), PassiveScanOptions{Host: "secrets.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != len(cases) {
		t.Fatalf("got %d findings, want %d: %+v", len(findings), len(cases), findings)
	}
	encoded, _ := json.Marshal(findings)
	serialized := string(encoded)
	for _, tc := range cases {
		if strings.Contains(serialized, tc.rawToken) {
			t.Fatalf("secret %s leaked unredacted in passive output: %s", tc.name, serialized)
		}
	}
	for _, f := range findings {
		if f.RuleID != "secret-leak" || f.Severity != "high" {
			t.Fatalf("unexpected finding: %+v", f)
		}
		if !strings.Contains(f.Evidence, "[REDACTED]") {
			t.Fatalf("evidence missing [REDACTED]: %q", f.Evidence)
		}
	}
}

func TestPassiveScanCORSRules(t *testing.T) {
	tr, _ := openTraffic(t)

	// Wildcard + credentials -> high.
	recordPassiveFixture(t, tr, 2, ObservedExchange{
		Method: "GET", URL: "https://cors.example.com/api/wildcard", Status: 200,
		ResponseHeaders: http.Header{
			"Access-Control-Allow-Origin":      {"*"},
			"Access-Control-Allow-Credentials": {"true"},
		},
		ResponseBody: []byte(`{"ok":true}`),
	})

	// Cross-origin reflected Origin + credentials -> high.
	recordPassiveFixture(t, tr, 2, ObservedExchange{
		Method: "GET", URL: "https://cors.example.com/api/reflected", Status: 200,
		RequestHeaders: http.Header{"Origin": {"https://evil.attacker.test"}},
		ResponseHeaders: http.Header{
			"Access-Control-Allow-Origin":      {"https://evil.attacker.test"},
			"Access-Control-Allow-Credentials": {"true"},
		},
		ResponseBody: []byte(`{"user":"alice"}`),
	})

	// Null origin reflected + credentials -> high.
	recordPassiveFixture(t, tr, 2, ObservedExchange{
		Method: "GET", URL: "https://cors.example.com/api/null-origin", Status: 200,
		RequestHeaders: http.Header{"Origin": {"null"}},
		ResponseHeaders: http.Header{
			"Access-Control-Allow-Origin":      {"null"},
			"Access-Control-Allow-Credentials": {"true"},
		},
		ResponseBody: []byte(`{"user":"bob"}`),
	})

	// Safe: same-origin reflected + credentials -> NOT flagged.
	recordPassiveFixture(t, tr, 2, ObservedExchange{
		Method: "GET", URL: "https://cors.example.com/api/same-origin", Status: 200,
		RequestHeaders: http.Header{"Origin": {"https://cors.example.com"}},
		ResponseHeaders: http.Header{
			"Access-Control-Allow-Origin":      {"https://cors.example.com"},
			"Access-Control-Allow-Credentials": {"true"},
		},
		ResponseBody: []byte(`{"ok":true}`),
	})

	// Safe: wildcard without credentials -> NOT flagged.
	recordPassiveFixture(t, tr, 2, ObservedExchange{
		Method: "GET", URL: "https://cors.example.com/api/public", Status: 200,
		ResponseHeaders: http.Header{"Access-Control-Allow-Origin": {"*"}},
		ResponseBody:    []byte(`{"public":true}`),
	})

	findings, err := tr.PassiveScan(context.Background(), PassiveScanOptions{Host: "cors.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 3 {
		t.Fatalf("CORS findings=%d, want 3: %+v", len(findings), findings)
	}
	if f := findPassiveRule(findings, "cors-wildcard-credentials"); f == nil || f.Severity != "high" {
		t.Fatalf("missing cors-wildcard-credentials: %+v", findings)
	}
	reflectedCount := 0
	for _, f := range findings {
		if f.RuleID == "cors-reflected-credentials" {
			reflectedCount++
			if f.Severity != "high" {
				t.Fatalf("cors-reflected-credentials severity=%q, want high", f.Severity)
			}
		}
	}
	if reflectedCount != 2 {
		t.Fatalf("cors-reflected-credentials count=%d, want 2", reflectedCount)
	}
}

func TestPassiveScanStackTraceAndSQLErrors(t *testing.T) {
	tr, _ := openTraffic(t)

	samples := []struct {
		path string
		body string
	}{
		{"/err/go", "panic: runtime error: index out of range\n\ngoroutine 42 [running]:\nmain.serve()\n"},
		{"/err/py", "Traceback (most recent call last):\n  File \"/app/views.py\", line 88, in get_user\nKeyError: 'id'"},
		{"/err/java", "java.lang.NullPointerException: missing user\n\tat com.acme.app.UserController.get(UserController.java:41)\n"},
		{"/err/php", "Fatal error: Uncaught Error: Call to undefined function foo() in /var/www/html/index.php on line 19"},
		{"/err/django", "<html><p>You're seeing this error because you have <code>DEBUG = True</code> in your Django settings file.</p></html>"},
		{"/err/werkzeug", "<html><title>Werkzeug Debugger</title><p>The debugger caught an exception in your WSGI application.</p></html>"},
		{"/err/rails", "<html><h1>Action Controller: Exception caught</h1></html>"},
		{"/err/mysql", "You have an error in your SQL syntax; check the manual that corresponds to your MySQL server version"},
		{"/err/pg", "PG::SyntaxError: ERROR: syntax error at or near \"'\""},
		{"/err/sqlstate", "SQLSTATE[42000]: Syntax error or access violation: 1064"},
	}
	for _, s := range samples {
		recordPassiveFixture(t, tr, 3, ObservedExchange{
			Method: "GET", URL: "https://debug.example.com" + s.path, Status: 500,
			ResponseHeaders: http.Header{"Content-Type": {"text/html"}},
			ResponseBody:    []byte(s.body),
		})
	}

	findings, err := tr.PassiveScan(context.Background(), PassiveScanOptions{Host: "debug.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != len(samples) {
		t.Fatalf("stack-trace findings=%d, want %d: %+v", len(findings), len(samples), findings)
	}
	for _, f := range findings {
		if f.RuleID != "stack-trace-debug" || f.Severity != "medium" {
			t.Fatalf("unexpected finding: %+v", f)
		}
	}
}

func TestPassiveScanInsecureSessionCookies(t *testing.T) {
	tr, _ := openTraffic(t)

	// Missing HttpOnly and Secure on HTTPS.
	recordPassiveFixture(t, tr, 4, ObservedExchange{
		Method: "POST", URL: "https://cookie.example.com/login/both", Status: 200,
		ResponseHeaders: http.Header{"Set-Cookie": {"PHPSESSID=secret_cookie_val_123; Path=/"}},
	})
	// Missing HttpOnly only on HTTPS.
	recordPassiveFixture(t, tr, 4, ObservedExchange{
		Method: "POST", URL: "https://cookie.example.com/login/no-httponly", Status: 200,
		ResponseHeaders: http.Header{"Set-Cookie": {"connect.sid=val_aaa_456; Secure; Path=/"}},
	})
	// SameSite=None without Secure on HTTPS.
	recordPassiveFixture(t, tr, 4, ObservedExchange{
		Method: "POST", URL: "https://cookie.example.com/login/samesite", Status: 200,
		ResponseHeaders: http.Header{"Set-Cookie": {"auth_token=val_bbb_789; HttpOnly; SameSite=None"}},
	})
	// Future Expires on HTTPS session cookie without flags must still trigger.
	futureRFC1123 := time.Now().UTC().Add(24 * time.Hour).Format(time.RFC1123)
	recordPassiveFixture(t, tr, 4, ObservedExchange{
		Method: "POST", URL: "https://cookie.example.com/login/future-exp", Status: 200,
		ResponseHeaders: http.Header{"Set-Cookie": {"session_id=val_future_111; Expires=" + futureRFC1123 + "; Path=/"}},
	})
	// Positive Max-Age overrides a past Expires per RFC 6265.
	recordPassiveFixture(t, tr, 4, ObservedExchange{
		Method: "POST", URL: "https://cookie.example.com/login/maxage-override", Status: 200,
		ResponseHeaders: http.Header{"Set-Cookie": {"session_live=val_live_222; Max-Age=3600; Expires=Thu, 01 Jan 1970 00:00:00 GMT; Path=/"}},
	})
	// Safe: CSRF/XSRF cookies are intentionally readable by client scripts.
	recordPassiveFixture(t, tr, 4, ObservedExchange{
		Method: "GET", URL: "https://cookie.example.com/login/csrf", Status: 200,
		ResponseHeaders: http.Header{"Set-Cookie": {
			"_csrf=val_ccc_999; Path=/",
			"csrf_token=val_csrf_1; Path=/",
			"xsrf-token=val_xsrf_2; Path=/",
			"XSRF-TOKEN=val_xsrf_3; Path=/",
			"csrftoken=val_csrf_4; Path=/",
		}},
	})
	// Safe: logout/deletion cookies with past Expires in all HTTP date formats.
	recordPassiveFixture(t, tr, 4, ObservedExchange{
		Method: "POST", URL: "https://cookie.example.com/logout/expires", Status: 200,
		ResponseHeaders: http.Header{"Set-Cookie": {
			"session_a=deleted; Expires=Thu, 01 Jan 1970 00:00:00 GMT; Path=/",
			"session_b=deleted; Expires=Thu, 01 Jan 1970 00:00:00 +0000; Path=/",
			"session_c=deleted; Expires=Thursday, 01-Jan-70 00:00:00 GMT; Path=/",
			"session_d=deleted; Expires=Thu Jan  1 00:00:00 1970; Path=/",
			"session_e=deleted; Expires=Thu, 01-Jan-1970 00:00:01 GMT; Path=/",
		}},
	})
	// Safe: HTTPS session cookie with HttpOnly + Secure.
	recordPassiveFixture(t, tr, 4, ObservedExchange{
		Method: "POST", URL: "https://cookie.example.com/login/safe", Status: 200,
		ResponseHeaders: http.Header{"Set-Cookie": {"session=ok_val; HttpOnly; Secure; SameSite=Lax"}},
	})
	// Safe: non-session cookies (including word containing "sid" like "aside").
	recordPassiveFixture(t, tr, 4, ObservedExchange{
		Method: "GET", URL: "https://cookie.example.com/prefs", Status: 200,
		ResponseHeaders: http.Header{"Set-Cookie": {"theme=dark; Path=/", "aside_open=1; Path=/"}},
	})
	// Safe: logout clearing cookie (Max-Age=0).
	recordPassiveFixture(t, tr, 4, ObservedExchange{
		Method: "POST", URL: "https://cookie.example.com/logout", Status: 200,
		ResponseHeaders: http.Header{"Set-Cookie": {"session=deleted; Max-Age=0; Path=/"}},
	})
	// Safe: plain HTTP session cookie without SameSite=None.
	recordPassiveFixture(t, tr, 4, ObservedExchange{
		Method: "POST", URL: "http://cookie.example.com/http-login", Status: 200,
		ResponseHeaders: http.Header{"Set-Cookie": {"JSESSIONID=plain_http_val; Path=/"}},
	})

	findings, err := tr.PassiveScan(context.Background(), PassiveScanOptions{Host: "cookie.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 5 {
		t.Fatalf("cookie findings=%d, want 5: %+v", len(findings), findings)
	}
	rawJSON, _ := json.Marshal(findings)
	for _, secretVal := range []string{"secret_cookie_val_123", "val_aaa_456", "val_bbb_789", "val_future_111", "val_live_222", "val_ccc_999"} {
		if strings.Contains(string(rawJSON), secretVal) {
			t.Fatalf("raw cookie value %q leaked in output: %s", secretVal, rawJSON)
		}
	}
}

func TestPassiveScanSensitiveSourceMapOrEnv(t *testing.T) {
	tr, _ := openTraffic(t)

	// 200 OK .env exposure.
	envAppKey := "test_app_key_999"
	envDBPass := "test_db_pass_123"
	recordPassiveFixture(t, tr, 5, ObservedExchange{
		Method: "GET", URL: "https://leak.example.com/.env", Status: 200,
		ResponseHeaders: http.Header{"Content-Type": {"text/plain"}},
		ResponseBody:    []byte("APP_ENV=production\nAPP_KEY=base64:" + envAppKey + "\nDB_PASSWORD=" + envDBPass + "\n"),
	})
	// 200 OK .git/config exposure.
	recordPassiveFixture(t, tr, 5, ObservedExchange{
		Method: "GET", URL: "https://leak.example.com/.git/config", Status: 200,
		ResponseHeaders: http.Header{"Content-Type": {"text/plain"}},
		ResponseBody:    []byte("[core]\n\trepositoryformatversion = 0\n\tfilemode = true\n[remote \"origin\"]\n\turl = https://user:gitpass@git.internal/app.git\n"),
	})
	// 200 OK JS with X-SourceMap header.
	recordPassiveFixture(t, tr, 5, ObservedExchange{
		Method: "GET", URL: "https://leak.example.com/static/app.js", Status: 200,
		ResponseHeaders: http.Header{"Content-Type": {"application/javascript"}, "X-SourceMap": {"/static/app.js.map"}},
		ResponseBody:    []byte("console.log('ready');"),
	})
	// 200 OK HTML with SourceMap header.
	recordPassiveFixture(t, tr, 5, ObservedExchange{
		Method: "GET", URL: "https://leak.example.com/index.html", Status: 200,
		ResponseHeaders: http.Header{"Content-Type": {"text/html"}, "SourceMap": {"/index.map"}},
		ResponseBody:    []byte("<!doctype html><html><body>hi</body></html>"),
	})
	// Negative: 404 .env response must NOT trigger.
	recordPassiveFixture(t, tr, 5, ObservedExchange{
		Method: "GET", URL: "https://leak.example.com/missing/.env", Status: 404,
		ResponseHeaders: http.Header{"Content-Type": {"text/plain"}},
		ResponseBody:    []byte("DB_PASSWORD=not-live"),
	})
	// Negative: HTML documentation mentioning DB_PASSWORD= must NOT trigger.
	recordPassiveFixture(t, tr, 5, ObservedExchange{
		Method: "GET", URL: "https://leak.example.com/docs", Status: 200,
		ResponseHeaders: http.Header{"Content-Type": {"text/html"}},
		ResponseBody:    []byte("<!DOCTYPE html><html><body><pre>DB_PASSWORD=changeme</pre></body></html>"),
	})

	// Same path having both an env leak and a SourceMap header must stay distinct.
	recordPassiveFixture(t, tr, 5, ObservedExchange{
		Method: "GET", URL: "https://leak.example.com/shared", Status: 200,
		ResponseHeaders: http.Header{"Content-Type": {"application/javascript"}, "SourceMap": {"/shared.map"}},
		ResponseBody:    []byte("DB_PASSWORD=shared_secret_val\n"),
	})

	findings, err := tr.PassiveScan(context.Background(), PassiveScanOptions{Host: "leak.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 6 {
		t.Fatalf("env/sourcemap findings=%d, want 6: %+v", len(findings), findings)
	}
	envCount, mapCount := 0, 0
	for _, f := range findings {
		switch f.RuleID {
		case "sensitive-env-or-git-exposure":
			envCount++
			if f.Severity != "high" {
				t.Fatalf("env/git finding severity=%q, want high: %+v", f.Severity, f)
			}
		case "exposed-source-map":
			mapCount++
			if f.Severity != "low" {
				t.Fatalf("sourcemap finding severity=%q, want low: %+v", f.Severity, f)
			}
		default:
			t.Fatalf("unexpected rule_id %q: %+v", f.RuleID, f)
		}
	}
	if envCount != 3 || mapCount != 3 {
		t.Fatalf("envCount=%d mapCount=%d, want 3 and 3: %+v", envCount, mapCount, findings)
	}
	rawJSON, _ := json.Marshal(findings)
	for _, secret := range []string{envAppKey, envDBPass, "gitpass", "shared_secret_val"} {
		if strings.Contains(string(rawJSON), secret) {
			t.Fatalf("sensitive value %q leaked in output: %s", secret, rawJSON)
		}
	}
}

func TestPassiveScanJWTInURL(t *testing.T) {
	tr, _ := openTraffic(t)
	jwt1 := makeTestJWT(`{"alg":"HS256","typ":"JWT"}`, `{"sub":"12345","role":"admin"}`, "secretSignaturePayload111")
	jwt2 := makeTestJWT(`{"alg":"RS256"}`, `{"user":"bob"}`, "anotherSecretSig222")

	recordPassiveFixture(t, tr, 6, ObservedExchange{
		Method: "GET", URL: "https://jwt.example.com/callback?token=" + jwt1, Status: 302,
	})
	recordPassiveFixture(t, tr, 6, ObservedExchange{
		Method: "GET", URL: "https://jwt.example.com/sse?auth=Bearer%20" + jwt2, Status: 200,
	})
	// Negative: invalid base64/non-JSON segments matching eyJ prefix must NOT trigger.
	recordPassiveFixture(t, tr, 6, ObservedExchange{
		Method: "GET", URL: "https://jwt.example.com/ok?q=eyJnotjson.eyJalsobad.sig", Status: 200,
	})

	findings, err := tr.PassiveScan(context.Background(), PassiveScanOptions{Host: "jwt.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 2 {
		t.Fatalf("jwt-in-url findings=%d, want 2: %+v", len(findings), findings)
	}
	rawJSON, _ := json.Marshal(findings)
	for _, secret := range []string{jwt1, jwt2, "secretSignaturePayload111", "anotherSecretSig222"} {
		if strings.Contains(string(rawJSON), secret) {
			t.Fatalf("raw JWT %q leaked in passive output: %s", secret, rawJSON)
		}
	}
	for _, f := range findings {
		if f.RuleID != "jwt-in-url" || f.Severity != "medium" {
			t.Fatalf("unexpected finding: %+v", f)
		}
		if !strings.Contains(f.Evidence, "[REDACTED]") || !strings.Contains(f.SampleURL, "[REDACTED]") {
			t.Fatalf("JWT not redacted in evidence/sample_url: %+v", f)
		}
	}
}

func TestPassiveScanDedupFiltersBlobCapAndCleanZeroFP(t *testing.T) {
	tr, _ := openTraffic(t)

	// Three exchanges under /api/users/{id} must deduplicate into one finding with count=3.
	var lastID string
	for _, uid := range []int{101, 102, 103} {
		lastID = recordPassiveFixture(t, tr, 10, ObservedExchange{
			Method: "GET",
			URL:    fmt.Sprintf("https://app.example.com/api/users/%d", uid),
			Status: 500,
			ResponseHeaders: http.Header{
				"Content-Type": {"text/plain"},
			},
			ResponseBody: []byte("PG::SyntaxError: ERROR: syntax error at or near \"x\""),
			CapturedAt:   time.Unix(1700000000+int64(uid), 0),
		})
	}

	// Low-severity SourceMap on another path (same task 10).
	recordPassiveFixture(t, tr, 10, ObservedExchange{
		Method:          "GET",
		URL:             "https://app.example.com/bundle.js",
		Status:          200,
		ResponseHeaders: http.Header{"Content-Type": {"application/javascript"}, "SourceMap": {"/bundle.js.map"}},
		ResponseBody:    []byte("function init(){}"),
	})

	// High-severity secret in a spilled (>256 KiB) blob at offset 16 KiB (within 64 KiB cap).
	spilledNear := strings.Repeat("a", 16*1024) + " AKIA9988776655443322 " + strings.Repeat("b", maxInlineBody)
	recordPassiveFixture(t, tr, 10, ObservedExchange{
		Method:          "GET",
		URL:             "https://app.example.com/export/near",
		Status:          200,
		ResponseHeaders: http.Header{"Content-Type": {"text/plain"}},
		ResponseBody:    []byte(spilledNear),
	})

	// Secret past the 64 KiB passive scan cap in a spilled blob must NOT be read.
	spilledFar := strings.Repeat("c", passiveBodyReadLimit+1024) + " AKIA1111222233334444 " + strings.Repeat("d", maxInlineBody)
	recordPassiveFixture(t, tr, 10, ObservedExchange{
		Method:          "GET",
		URL:             "https://app.example.com/export/far",
		Status:          200,
		ResponseHeaders: http.Header{"Content-Type": {"text/plain"}},
		ResponseBody:    []byte(spilledFar),
	})

	// Clean traffic on a separate host (and separate task 11) must produce zero false positives.
	recordPassiveFixture(t, tr, 11, ObservedExchange{
		Method: "GET", URL: "https://clean.example.com/", Status: 200,
		RequestHeaders: http.Header{"Origin": {"https://clean.example.com"}},
		ResponseHeaders: http.Header{
			"Content-Type":                     {"text/html; charset=utf-8"},
			"Access-Control-Allow-Origin":      {"https://clean.example.com"},
			"Access-Control-Allow-Credentials": {"true"},
			"Set-Cookie":                       {"session=abc; HttpOnly; Secure; SameSite=Strict", "lang=en; Path=/"},
		},
		ResponseBody: []byte("<!doctype html><html><body><h1>Welcome</h1><p>Everything is healthy.</p></body></html>"),
	})
	recordPassiveFixture(t, tr, 11, ObservedExchange{
		Method: "GET", URL: "https://clean.example.com/logo.png", Status: 200,
		ResponseHeaders: http.Header{"Content-Type": {"image/png"}},
		ResponseBody:    []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR AKIA1234567890ABCDEF"),
	})

	// Clean host yields zero findings.
	cleanFindings, err := tr.PassiveScan(context.Background(), PassiveScanOptions{Host: "clean.example.com"})
	if err != nil || len(cleanFindings) != 0 {
		t.Fatalf("clean host findings=%+v err=%v, want 0", cleanFindings, err)
	}

	// All findings on app.example.com: high (near blob secret), medium (deduped PG error count=3), low (SourceMap).
	all, err := tr.PassiveScan(context.Background(), PassiveScanOptions{Host: "app.example.com", TaskID: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("app findings=%d, want 3: %+v", len(all), all)
	}
	if all[0].RuleID != "secret-leak" || all[0].PathTemplate != "/export/near" {
		t.Fatalf("first finding=%+v, want high secret-leak on /export/near", all[0])
	}
	if all[1].RuleID != "stack-trace-debug" || all[1].PathTemplate != "/api/users/{id}" || all[1].Count != 3 || all[1].ExchangeID != lastID {
		t.Fatalf("deduped finding=%+v, want count=3 exchange_id=%s", all[1], lastID)
	}
	if all[2].RuleID != "exposed-source-map" || all[2].Severity != "low" {
		t.Fatalf("third finding=%+v, want low exposed-source-map", all[2])
	}

	// min_severity filtering.
	highOnly, err := tr.PassiveScan(context.Background(), PassiveScanOptions{Host: "app.example.com", MinSeverity: "high"})
	if err != nil || len(highOnly) != 1 || highOnly[0].Severity != "high" {
		t.Fatalf("min_severity=high got %+v err=%v", highOnly, err)
	}
	medUp, err := tr.PassiveScan(context.Background(), PassiveScanOptions{Host: "app.example.com", MinSeverity: "medium"})
	if err != nil || len(medUp) != 2 {
		t.Fatalf("min_severity=medium got %d err=%v, want 2", len(medUp), err)
	}
	if _, err := tr.PassiveScan(context.Background(), PassiveScanOptions{MinSeverity: "critical"}); err == nil {
		t.Fatal("invalid min_severity accepted")
	}

	// Limit clamping.
	limited, err := tr.PassiveScan(context.Background(), PassiveScanOptions{Host: "app.example.com", Limit: 1})
	if err != nil || len(limited) != 1 {
		t.Fatalf("limit=1 got %d err=%v", len(limited), err)
	}

	// task_id isolation.
	task11, err := tr.PassiveScan(context.Background(), PassiveScanOptions{TaskID: 11})
	if err != nil || len(task11) != 0 {
		t.Fatalf("task 11 findings=%+v err=%v, want 0", task11, err)
	}
}

func TestPassiveScanToolConcurrencyAndRoundTrip(t *testing.T) {
	tr, _ := openTraffic(t)
	recordPassiveFixture(t, tr, 99, ObservedExchange{
		Method: "GET", URL: "https://tool.example.com/api/leak", Status: 200,
		ResponseHeaders: http.Header{"Content-Type": {"application/json"}},
		ResponseBody:    []byte(`{"aws":"AKIAABCDEF0123456789"}`),
	})

	tools := tr.Tools()
	var passiveTool = tools[3]
	if passiveTool.Name() != "traffic_passive_scan" {
		t.Fatalf("tools[3]=%q, want traffic_passive_scan", passiveTool.Name())
	}
	if !passiveTool.IsConcurrencySafe(json.RawMessage(`{}`)) {
		t.Fatal("traffic_passive_scan must be concurrency-safe")
	}

	// Run concurrent scans alongside concurrent async writes under -race.
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			res, err := passiveTool.Call(context.Background(), json.RawMessage(`{"host":"tool.example.com","min_severity":"high"}`), nil)
			if err != nil || res.IsError {
				t.Errorf("scan[%d] err=%v result=%q", idx, err, res.Flatten())
				return
			}
			var got []PassiveFinding
			if err := json.Unmarshal([]byte(res.Flatten()), &got); err != nil || len(got) != 1 {
				t.Errorf("scan[%d] payload=%q err=%v", idx, res.Flatten(), err)
				return
			}
			if strings.Contains(res.Flatten(), "AKIAABCDEF0123456789") {
				t.Errorf("scan[%d] leaked raw AWS key: %s", idx, res.Flatten())
			}
		}(i)
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, _ = tr.RecordObserved(ObservedExchange{
				Method: "GET", URL: fmt.Sprintf("https://bg.example.com/p/%d", idx), Status: 200,
				ResponseBody: []byte("clean"),
			}, ExchangeSource{TaskID: 99})
		}(i)
	}
	wg.Wait()

	// Clean host through tool returns readable no-findings text.
	emptyRes, err := passiveTool.Call(context.Background(), json.RawMessage(`{"host":"bg.example.com"}`), nil)
	if err != nil || emptyRes.IsError || !strings.Contains(emptyRes.Flatten(), "No passive security findings") {
		t.Fatalf("empty scan result=%q isErr=%v err=%v", emptyRes.Flatten(), emptyRes.IsError, err)
	}
}

func TestPassiveScanDefaultRowCapWhenUnfiltered(t *testing.T) {
	tr, _ := openTraffic(t)

	// Record one old finding (task 77) that falls beyond the unfiltered scan cap.
	recordPassiveFixture(t, tr, 77, ObservedExchange{
		Method:          "GET",
		URL:             "https://old.example.com/secret",
		Status:          200,
		ResponseHeaders: http.Header{"Content-Type": {"text/plain"}},
		ResponseBody:    []byte("AKIA1234567890ABCDEF"),
		CapturedAt:      time.Unix(1600000000, 0),
	})
	tr.Flush()

	// Bulk-insert defaultPassiveScanRows newer clean rows so the old row sits at
	// offset defaultPassiveScanRows+1 in the unfiltered scan order.
	tx, err := tr.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	stmtEx, err := tx.Prepare(`INSERT INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path)
VALUES(?,?,?,'GET','/ok','https://new.example.com/ok',200,'text/plain',0,2,'')`)
	if err != nil {
		t.Fatal(err)
	}
	stmtBody, err := tx.Prepare(`INSERT INTO exchange_bodies(id,req_head,resp_head,resp_body) VALUES(?,'GET /ok HTTP/1.1','HTTP 200',?)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := range defaultPassiveScanRows {
		ts := int64(1700000000 + i + 1)
		id := fmt.Sprintf("%d-%04d", ts, i%10000)
		if _, err := stmtEx.Exec(id, ts, "new.example.com"); err != nil {
			t.Fatal(err)
		}
		if _, err := stmtBody.Exec(id, []byte("ok")); err != nil {
			t.Fatal(err)
		}
	}
	_ = stmtEx.Close()
	_ = stmtBody.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Unfiltered scan caps at defaultPassiveScanRows newest rows and skips the old row.
	unfiltered, err := tr.PassiveScan(context.Background(), PassiveScanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(unfiltered) != 0 {
		t.Fatalf("unfiltered scan exceeded default row cap, got %+v", unfiltered)
	}

	// Host-scoped and task-scoped scans still reach the older row.
	byHost, err := tr.PassiveScan(context.Background(), PassiveScanOptions{Host: "old.example.com"})
	if err != nil || len(byHost) != 1 || byHost[0].RuleID != "secret-leak" {
		t.Fatalf("host-scoped scan got %+v err=%v, want 1 secret-leak", byHost, err)
	}
	byTask, err := tr.PassiveScan(context.Background(), PassiveScanOptions{TaskID: 77})
	if err != nil || len(byTask) != 1 || byTask[0].RuleID != "secret-leak" {
		t.Fatalf("task-scoped scan got %+v err=%v, want 1 secret-leak", byTask, err)
	}
}

func TestPassiveScanBoundedRowCapEvenWhenFiltered(t *testing.T) {
	tr, _ := openTraffic(t)

	// Old finding on task 88 / bounded.example.com sits behind 2005 newer clean rows
	// for the SAME host and task.
	recordPassiveFixture(t, tr, 88, ObservedExchange{
		Method:          "GET",
		URL:             "https://bounded.example.com/old-debug",
		Status:          500,
		ResponseHeaders: http.Header{"Content-Type": {"text/plain"}},
		ResponseBody:    []byte("goroutine 1 [running]:\nmain.old()\n"),
		CapturedAt:      time.Unix(1600000000, 0),
	})
	tr.Flush()

	tx, err := tr.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	stmtEx, err := tx.Prepare(`INSERT INTO exchanges(id,ts,host,method,url_template,url,status,content_type,req_len,resp_len,path)
VALUES(?,?,?,'GET','/ok','https://bounded.example.com/ok',200,'text/plain',0,2,'')`)
	if err != nil {
		t.Fatal(err)
	}
	stmtBody, err := tx.Prepare(`INSERT INTO exchange_bodies(id,req_head,resp_head,resp_body) VALUES(?,'GET /ok HTTP/1.1','HTTP 200',?)`)
	if err != nil {
		t.Fatal(err)
	}
	stmtMeta, err := tx.Prepare(`INSERT INTO exchange_meta(exchange_id,task_id,captured_at) VALUES(?,88,?)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := range defaultPassiveScanRows + 5 {
		ts := int64(1700000000 + i + 1)
		id := fmt.Sprintf("%d-%04d", ts, i%10000)
		if _, err := stmtEx.Exec(id, ts, "bounded.example.com"); err != nil {
			t.Fatal(err)
		}
		if _, err := stmtBody.Exec(id, []byte("ok")); err != nil {
			t.Fatal(err)
		}
		if _, err := stmtMeta.Exec(id, ts*1e9); err != nil {
			t.Fatal(err)
		}
	}
	_ = stmtEx.Close()
	_ = stmtBody.Close()
	_ = stmtMeta.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Default filtered scan applies LIMIT defaultPassiveScanRows (2000), skipping the older row at offset 2005.
	byHost, err := tr.PassiveScan(context.Background(), PassiveScanOptions{Host: "bounded.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if len(byHost) != 0 {
		t.Fatalf("host-scoped default scan exceeded 2000-row cap: %+v", byHost)
	}
	byTask, err := tr.PassiveScan(context.Background(), PassiveScanOptions{TaskID: 88})
	if err != nil {
		t.Fatal(err)
	}
	if len(byTask) != 0 {
		t.Fatalf("task-scoped default scan exceeded 2000-row cap: %+v", byTask)
	}

	// Explicit MaxRows up to 5000 reaches the row at offset 2005 (and clamps >5000 cleanly).
	expanded, err := tr.PassiveScan(context.Background(), PassiveScanOptions{
		Host:    "bounded.example.com",
		TaskID:  88,
		MaxRows: 99999,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(expanded) != 1 || expanded[0].RuleID != "stack-trace-debug" {
		t.Fatalf("expanded filtered scan got %+v, want 1 stack-trace-debug", expanded)
	}
}
