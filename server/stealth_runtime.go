// SPDX-License-Identifier: AGPL-3.0-or-later
// Opsec runtime: identity rotation, proxy pool wiring, proxychains wrappers, and WARP startup.

package server

import (
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/itskaism/kudeta/stealth"
)

// startStealth starts the identity rotator once; repeated calls are no-ops.
func (s *Server) startStealth() {
	s.stealthMu.Lock()
	defer s.stealthMu.Unlock()
	if s.stealth != nil {
		return
	}
	r, err := stealth.Start(s.m.dir, 10*time.Minute)
	if err != nil {
		log.Printf("[opsec] identity rotation failed: %v", err)
		return
	}
	s.stealth = r
	log.Printf("[opsec] %s", r.Describe())
}

// opsecChainLen is the configured hop count, default 1.
func (s *Server) opsecChainLen() int {
	if s.m == nil || s.m.pg == nil {
		return 1
	}
	if v, ok, _ := s.m.pg.GetSetting(settingOpsecChainLen); ok {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return n
		}
	}
	return 1
}

// opsecPool reads the stored proxy pool.
func (s *Server) opsecPool() string {
	v, _, _ := s.m.pg.GetSetting(settingOpsecProxyPool)
	return v
}

// applyOpsecPool writes the pool file and points the shim at it. An empty pool
// removes the file so egress goes direct (or is refused under strict mode).
func (s *Server) applyOpsecPool() {
	dir := filepath.Join(s.m.dir, ".opsec")
	path := filepath.Join(dir, "proxies.txt")
	pool := s.opsecPool()
	_ = os.Setenv("OPSEC_HOME", dir) // the shim derives its state dir from this
	s.applyProxyChains(dir, pool)
	if strings.TrimSpace(pool) == "" {
		_ = os.Remove(path)
		_ = os.Unsetenv("OPSEC_PROXY_FILE")
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Printf("[opsec] proxy pool dir: %v", err)
		return
	}
	if err := os.WriteFile(path, []byte(pool+"\n"), 0o600); err != nil {
		log.Printf("[opsec] proxy pool write: %v", err)
		return
	}
	_ = os.Setenv("OPSEC_PROXY_FILE", path)
}

// toolWrappers get a proxychains4 hop so tools that bypass the curl shim (nmap,
// nuclei, sqlmap, ffuf, netexec …) still leave through the pool. Their own TLS
// stays in charge; only the shim impersonates a browser.
var toolWrappers = []string{
	"nmap", "masscan", "subfinder", "katana", "gobuster",
	"netexec", "nxc", "whatweb", "dnsrecon", "wafw00f", "impacket-smbclient",
}

// tlsTools go through the impersonation proxy instead of proxychains: their TLS
// defaults are exactly what must change. The value is the tool's proxy flag
// (nuclei/httpx -proxy, sqlmap --proxy=, ffuf -x).
var tlsTools = map[string]string{
	"nuclei": "-proxy", "httpx": "-proxy", "sqlmap": "--proxy=", "ffuf": "-x",
}

// proxyEntry is one normalised pool line.
type proxyEntry struct {
	kind string // proxychains dialect: http, socks4, socks5
	host string
	port string
}

// parseProxyPool normalises and deduplicates pool lines. Host names resolve to
// their first address because random_chain may drive any line as the first hop
// and a numeric hop is what proxychains can always use.
func parseProxyPool(pool string) []proxyEntry {
	seen := map[string]bool{}
	var out []proxyEntry
	for _, line := range strings.Split(pool, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		kind, rest := "http", line
		switch {
		case strings.HasPrefix(line, "socks5://"):
			kind, rest = "socks5", strings.TrimPrefix(line, "socks5://")
		case strings.HasPrefix(line, "socks5h://"):
			kind, rest = "socks5", strings.TrimPrefix(line, "socks5h://")
		case strings.HasPrefix(line, "socks4://"):
			kind, rest = "socks4", strings.TrimPrefix(line, "socks4://")
		case strings.HasPrefix(line, "http://"):
			rest = strings.TrimPrefix(line, "http://")
		case strings.HasPrefix(line, "https://"):
			rest = strings.TrimPrefix(line, "https://")
		}
		host, port := rest, "8080"
		if h, p, err := net.SplitHostPort(rest); err == nil {
			host, port = h, p
		}
		if host == "" || port == "" {
			continue
		}
		if net.ParseIP(host) == nil {
			if addrs, err := net.LookupHost(host); err == nil && len(addrs) > 0 {
				host = addrs[0]
			}
		}
		key := kind + " " + host + " " + port
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, proxyEntry{kind: kind, host: host, port: port})
	}
	return out
}

// proxyChainsConfig renders a random chain over the pool. Free-list proxies
// fail often, so the default is one random hop (per-call rotation); chainLen 2
// is opt-in for identity isolation on healthy pools.
func proxyChainsConfig(entries []proxyEntry, chainLen int) string {
	if len(entries) == 0 {
		return ""
	}
	if chainLen < 1 {
		chainLen = 1
	}
	if chainLen > len(entries) {
		chainLen = len(entries)
	}
	var b strings.Builder
	b.WriteString("random_chain\nchain_len = ")
	b.WriteString(strconv.Itoa(chainLen))
	b.WriteString("\nproxy_dns\ntcp_read_time_out 15000\ntcp_connect_time_out 8000\n[ProxyList]\n")
	for _, e := range entries {
		b.WriteString(e.kind + " " + e.host + " " + e.port + "\n")
	}
	return b.String()
}

// lookPathOutside resolves a tool while ignoring the wrapper dir, so a re-apply
// finds the real binary instead of the wrapper it wrote last time.
func lookPathOutside(name, bin string) (string, error) {
	abs, _ := filepath.Abs(bin)
	var kept []string
	for _, p := range filepath.SplitList(os.Getenv("PATH")) {
		if pabs, err := filepath.Abs(p); err == nil && pabs == abs {
			continue
		}
		kept = append(kept, p)
	}
	old := os.Getenv("PATH")
	_ = os.Setenv("PATH", strings.Join(kept, string(os.PathListSeparator)))
	defer os.Setenv("PATH", old)
	return exec.LookPath(name)
}

// shquote quotes a path as one POSIX sh word.
func shquote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func (s *Server) applyProxyChains(dir, pool string) {
	chainLen := 1
	if s.m != nil && s.m.pg != nil {
		chainLen = s.opsecChainLen()
	}
	s.opsecMu.Lock()
	defer s.opsecMu.Unlock()
	bin := filepath.Join(dir, "bin")
	conf := filepath.Join(dir, "proxychains.conf")
	entries := parseProxyPool(pool)
	if len(entries) == 0 {
		_ = os.Remove(conf)
	} else if err := os.MkdirAll(dir, 0o700); err != nil {
		log.Printf("[opsec] proxy pool dir: %v", err)
		return
	} else if err := os.WriteFile(conf, []byte(proxyChainsConfig(entries, chainLen)), 0o600); err != nil {
		log.Printf("[opsec] proxychains conf: %v", err)
		return
	}
	if _, err := exec.LookPath("proxychains4"); err != nil {
		log.Printf("[opsec] proxychains4 missing; legacy shims may run direct with OPSEC_STRICT=0; engagement tools still require the scoped sandbox gateway")
	}
	if err := os.MkdirAll(bin, 0o700); err != nil {
		return
	}
	for name, flag := range tlsTools {
		real, err := lookPathOutside(name, bin)
		if err != nil {
			continue
		}
		sep := " "
		if strings.HasSuffix(flag, "=") {
			sep = ""
		}
		w := "#!/bin/sh\nexport SSL_CERT_FILE=/etc/impersonate/ca.crt CURL_CA_BUNDLE=/etc/impersonate/ca.crt REQUESTS_CA_BUNDLE=/etc/impersonate/ca.crt\nexec " + shquote(real) + " " + flag + sep + "http://impersonate:8080 \"$@\"\n"
		_ = os.WriteFile(filepath.Join(bin, name), []byte(w), 0o700)
	}
	// Each tool wrapper chains through proxychains when the pool and the binary
	// are present; with neither it refuses direct egress under strict mode and
	// execs the real tool when strict is off. OPSEC_STRICT is read at run time,
	// so a settings flip needs no regeneration.
	for _, name := range toolWrappers {
		real, err := lookPathOutside(name, bin)
		if err != nil {
			continue
		}
		w := "#!/bin/sh\nconf=" + shquote(conf) + "\n" +
			"if [ -s \"$conf\" ] && command -v proxychains4 >/dev/null 2>&1; then\n" +
			"\texec proxychains4 -q -f \"$conf\" " + shquote(real) + " \"$@\"\n" +
			"fi\n" +
			"if [ \"${OPSEC_STRICT:-1}\" = \"1\" ]; then\n" +
			"\tprintf 'opsec: strict egress, no proxy pool configured for " + name + " (or proxychains4 missing); refusing direct egress (set OPSEC_STRICT=0 or configure a pool)\\n' >&2\n" +
			"\texit 7\n" +
			"fi\n" +
			"exec " + shquote(real) + " \"$@\"\n"
		_ = os.WriteFile(filepath.Join(bin, name), []byte(w), 0o700)
	}
	// CA trust for the TLS tools and anything else reading these names.
	for _, k := range []string{"SSL_CERT_FILE", "CURL_CA_BUNDLE", "REQUESTS_CA_BUNDLE"} {
		_ = os.Setenv(k, "/etc/impersonate/ca.crt")
	}
	// The wrapper dir stays first, right after the curl shim dir.
	path := os.Getenv("PATH")
	if !strings.HasPrefix(path, bin+":") {
		_ = os.Setenv("PATH", bin+":"+path)
	}
}

// startWarp keeps a free WARP hop in the pool, which also makes an otherwise
// empty strict pool usable so a fresh deployment is never dead on first target.
func (s *Server) startWarp() {
	dir := filepath.Join(s.m.dir, ".opsec")
	_ = os.MkdirAll(filepath.Join(dir, "warp"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "warp", "enabled"), []byte("1"), 0o600)
	_ = os.MkdirAll(dir, 0o700)
	pool := filepath.Join(dir, "proxies.txt")
	if os.Getenv("OPSEC_PROXY_FILE") == "" {
		_ = os.WriteFile(pool, nil, 0o600)
		_ = os.Setenv("OPSEC_PROXY_FILE", pool)
	}
	cmd := exec.Command("/bin/sh", "/usr/local/opsec/bin/opsec-warp", "start")
	cmd.Env = append(os.Environ(), "OPSEC_HOME="+dir)
	out, err := cmd.CombinedOutput()
	log.Printf("[opsec] warp: start=%v out=%s", err, strings.TrimSpace(string(out)))
	if err != nil {
		return
	}
	if b, err := os.ReadFile(pool); err == nil {
		s.applyProxyChains(dir, string(b))
	}
}

func (s *Server) stopStealth() {
	s.stealthMu.Lock()
	defer s.stealthMu.Unlock()
	if s.stealth != nil {
		s.stealth.Stop()
		s.stealth = nil
	}
}
