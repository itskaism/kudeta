// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

// The reference signatures were computed with OpenSSL, not with this package,
// so the test proves the algorithm rather than merely freezing the code.
//
//	DingTalk: HMAC key = secret, message = ts + "\n" + secret
//	Feishu:   HMAC key = ts + "\n" + secret, message = empty
//
//	ts=1700000000000 secret=SECtest123
const (
	signTSMillis = int64(1700000000000)
	signSecret   = "SECtest123"
	signDingTalk = "w3RMHXzixTMdzr8OHJUmVLS4IoPJVdu+Ut1LE48MePE="
	signFeishu   = "Hd4xFWQU6R6ad4nzy4ETIznzlqebqH7xcTFVmONTudo="
)

func TestDingTalkSignReference(t *testing.T) {
	const hook = "https://oapi.dingtalk.com/robot/send?access_token=tok"
	signed, err := dingTalkSignedURL(hook, signSecret, time.UnixMilli(signTSMillis))
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	u, err := url.Parse(signed)
	if err != nil {
		t.Fatalf("signed URL unparseable: %v", err)
	}
	q := u.Query()
	if got := q.Get("sign"); got != signDingTalk {
		t.Errorf("sign = %q, want %q", got, signDingTalk)
	}
	if got := q.Get("timestamp"); got != "1700000000000" {
		t.Errorf("timestamp = %q (milliseconds, verbatim)", got)
	}
	// The existing query parameters must survive.
	if q.Get("access_token") != "tok" {
		t.Errorf("access_token = %q", q.Get("access_token"))
	}
}

func TestFeishuSignReference(t *testing.T) {
	if got := feishuSign("1700000000000", signSecret); got != signFeishu {
		t.Errorf("sign = %q, want %q", got, signFeishu)
	}
}

// The two algorithms are exact inverses (key and message swap roles). Copying
// one into the other fails with error 19021, so they must stay distinct.
func TestSignAlgorithmsAreInverses(t *testing.T) {
	if signDingTalk == signFeishu {
		t.Fatal("reference vectors coincide; the algorithms were confused")
	}
	signed, err := dingTalkSignedURL("https://example.com/hook", signSecret, time.UnixMilli(signTSMillis))
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(signed)
	if u.Query().Get("sign") == feishuSign("1700000000000", signSecret) {
		t.Fatal("DingTalk and Feishu produced the same signature")
	}
}

func TestDingTalkSignWithoutSecret(t *testing.T) {
	const hook = "https://oapi.dingtalk.com/robot/send?access_token=tok"
	got, err := dingTalkSignedURL(hook, "", time.UnixMilli(signTSMillis))
	if err != nil {
		t.Fatal(err)
	}
	if got != hook {
		t.Fatalf("hook changed: %q", got)
	}
}

func TestDingTalkSignParseErrorIsRedacted(t *testing.T) {
	_, err := dingTalkSignedURL("http://[::1/robot?access_token="+leakToken, "s", time.UnixMilli(signTSMillis))
	if err == nil {
		t.Fatal("unparseable hook accepted")
	}
	if !strings.Contains(err.Error(), "could not parse the webhook address") {
		t.Errorf("message = %v", err)
	}
	assertNoLeak(t, err.Error(), leakToken)
}

func TestValidateHTTPURL(t *testing.T) {
	for _, ok := range []string{
		"https://example.com/hook",
		"http://example.com:8080/x?y=1",
		"http://10.0.0.5/hook", // RFC1918 is a normal deployment
		"https://[2001:db8::1]/hook",
	} {
		if err := validateHTTPURL(ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "file:///etc/passwd", "ftp://example.com", "gopher://x", "javascript:alert(1)"} {
		if err := validateHTTPURL(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if err := validateHTTPURL("https://example.com/hook"); err != nil {
		t.Fatalf("sanity: %v", err)
	}
}

func TestValidateHTTPURLMissingHost(t *testing.T) {
	err := validateHTTPURL("http://")
	if err == nil {
		t.Fatal("host-less URL accepted")
	}
	if !strings.Contains(err.Error(), "host name is missing") {
		t.Errorf("message = %v", err)
	}
}

func TestValidateHTTPURLSchemeMessage(t *testing.T) {
	err := validateHTTPURL("ftp://example.com/x")
	if err == nil {
		t.Fatal("ftp accepted")
	}
	if !strings.Contains(err.Error(), "http and https") {
		t.Errorf("message should name the supported schemes: %v", err)
	}
	if !strings.Contains(err.Error(), `"ftp"`) {
		t.Errorf("message should quote the received scheme: %v", err)
	}
}

func TestValidateHTTPURLBlocksLiteralInternalIPs(t *testing.T) {
	t.Setenv(AllowLocalTargetsEnv, "")
	for _, raw := range []string{
		"http://127.0.0.1:8080/hook",
		"http://169.254.169.254/latest/meta-data/",
		"http://[::1]:8080/hook",
	} {
		err := validateHTTPURL(raw)
		if err == nil {
			t.Errorf("%q accepted by default", raw)
			continue
		}
		if !strings.Contains(err.Error(), AllowLocalTargetsEnv) {
			t.Errorf("%q: message should name the opt-in: %v", raw, err)
		}
	}
	// With the opt-in the same literal passes.
	t.Setenv(AllowLocalTargetsEnv, "1")
	if err := validateHTTPURL("http://127.0.0.1:8080/hook"); err != nil {
		t.Errorf("opt-in ignored: %v", err)
	}
}

func TestValidateHTTPURLParseErrorIsRedacted(t *testing.T) {
	raw := "https://a.example.com:port/x?access_token=" + leakToken
	if _, err := url.Parse(raw); err == nil {
		t.Fatal("precondition: input should not parse")
	}
	err := validateHTTPURL(raw)
	if err == nil {
		t.Fatal("malformed URL accepted")
	}
	if !strings.Contains(err.Error(), "could not parse the address") {
		t.Errorf("message = %v", err)
	}
	assertNoLeak(t, err.Error(), leakToken)
}
