// SPDX-License-Identifier: AGPL-3.0-or-later
// Bash egress environment: proxy vars, socks5 support and CA trust injection.

package agent

import (
	"strings"
	"testing"
)

func envHas(env []string, line string) bool {
	for _, entry := range env {
		if entry == line {
			return true
		}
	}
	return false
}

func TestProxyEnvDirectLeavesEnvironment(t *testing.T) {
	if env := proxyEnv("", "/ca.pem"); env != nil {
		t.Fatalf("proxyEnv(\"\", …) = %v, want nil even with a CA", env)
	}
}

func TestProxyEnvSocks5SetsEveryProxyVar(t *testing.T) {
	const addr = "socks5://10.9.8.7:1080"
	env := proxyEnv(addr, "")
	for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy", "ALL_PROXY", "all_proxy"} {
		if !envHas(env, key+"="+addr) {
			t.Errorf("missing %s: %v", key, env)
		}
	}
	if !envHas(env, "NODE_USE_ENV_PROXY=1") {
		t.Errorf("Node proxy opt-in missing: %v", env)
	}
	for _, key := range []string{"SSL_CERT_FILE=", "CURL_CA_BUNDLE=", "REQUESTS_CA_BUNDLE=", "GIT_SSL_CAINFO=", "NODE_EXTRA_CA_CERTS="} {
		if envHas(env, key) {
			t.Errorf("keyless path injected %s: %v", key, env)
		}
	}
}

func TestProxyEnvCAReachesEveryToolchain(t *testing.T) {
	const ca = "/data/mitm-ca.pem"
	env := proxyEnv("http://127.0.0.1:8788", ca)
	for _, key := range []string{"SSL_CERT_FILE", "CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE", "GIT_SSL_CAINFO", "NODE_EXTRA_CA_CERTS"} {
		if !envHas(env, key+"="+ca) {
			t.Errorf("%s does not point at the CA: %v", key, env)
		}
	}
	for _, entry := range env {
		if strings.HasPrefix(entry, "HTTP_PROXY=") && !strings.HasSuffix(entry, "8788") {
			t.Errorf("unexpected proxy value %q", entry)
		}
	}
}
