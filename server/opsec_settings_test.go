// SPDX-License-Identifier: AGPL-3.0-or-later
// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/itskaism/kudeta/db"
)

func opsecRig(t *testing.T) *Server {
	t.Helper()
	dsn, _, err := db.DSN()
	if err != nil {
		t.Skipf("no database: %v", err)
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Skipf("postgres unavailable: %v", err)
	}
	t.Cleanup(func() { pg.Close() })
	t.Cleanup(func() {
		for _, k := range []string{settingOpsec, settingOpsecProxyPool, settingOpsecStrict} {
			_, _ = pg.Exec(`DELETE FROM settings WHERE key=$1`, k)
		}
		_ = os.Unsetenv("OPSEC_PROXY_FILE")
	})
	return &Server{m: &Manager{pg: pg, dir: t.TempDir()}, engine: &Engine{}}
}

func TestOpsec_DefaultsOn(t *testing.T) {
	s := opsecRig(t)
	if !s.m.OpsecEnabled() {
		t.Fatal("opsec must default on (offensive preset)")
	}
	body, _ := json.Marshal(s.settingsPayload())
	if !strings.Contains(string(body), `"opsec_mode":true`) {
		t.Fatalf("payload does not expose the switch: %s", body)
	}
}

func TestOpsec_PoolRoundTripWritesFile(t *testing.T) {
	s := opsecRig(t)
	body := strings.NewReader(`{"opsec_proxy_pool":"socks5://127.0.0.1:1080\nhttp://127.0.0.1:3128"}`)
	rec := httptest.NewRecorder()
	s.putSettings(rec, httptest.NewRequest(http.MethodPut, "/api/settings", body))
	if rec.Code != 200 {
		t.Fatalf("put: %d %s", rec.Code, rec.Body.String())
	}
	path := os.Getenv("OPSEC_PROXY_FILE")
	if path == "" {
		t.Fatal("shim not pointed at the pool")
	}
	data, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "socks5://127.0.0.1:1080") {
		t.Fatalf("pool file = %q (%v)", data, err)
	}

	// Clearing the pool removes the file and the env.
	rec = httptest.NewRecorder()
	s.putSettings(rec, httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"opsec_proxy_pool":""}`)))
	if rec.Code != 200 {
		t.Fatalf("clear: %d", rec.Code)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("pool file survived clearing")
	}
}

func TestOpsec_TogglePersists(t *testing.T) {
	s := opsecRig(t)
	rec := httptest.NewRecorder()
	s.putSettings(rec, httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{"opsec_mode":false}`)))
	if rec.Code != 200 {
		t.Fatalf("put: %d %s", rec.Code, rec.Body.String())
	}
	if s.m.OpsecEnabled() {
		t.Fatal("opsec did not switch off")
	}
}
