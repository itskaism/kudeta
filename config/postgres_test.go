// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dsnFixture points KUDETA_CONFIG at a fresh file with the given JSON body.
func dsnFixture(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUDETA_CONFIG", path)
	return path
}

func TestPostgresDSNPrecedence(t *testing.T) {
	path := dsnFixture(t, `{"database":{"host":"10.1.2.3","port":6000,"user":"u","password":"p","dbname":"d","sslmode":"require"}}`)
	t.Setenv("KUDETA_PG_DSN", "")

	dsn, source, err := PostgresDSN()
	if err != nil {
		t.Fatalf("fields: %v", err)
	}
	if want := "postgres://u:p@10.1.2.3:6000/d?sslmode=require"; dsn != want {
		t.Fatalf("fields dsn = %q, want %q", dsn, want)
	}
	if !strings.Contains(source, path) || !strings.Contains(source, "database fields") {
		t.Errorf("field source = %q, want path and field label", source)
	}

	t.Setenv("KUDETA_PG_DSN", "  postgres://env/win  ")
	dsn, source, err = PostgresDSN()
	if err != nil || dsn != "postgres://env/win" {
		t.Fatalf("env must win: dsn %q err %v", dsn, err)
	}
	if got, want := source, "environment variable KUDETA_PG_DSN"; got != want {
		t.Errorf("env source = %q, want %q", got, want)
	}

	dsnFixture(t, `{"database":{"dsn":" postgres://full/dsn "}}`)
	t.Setenv("KUDETA_PG_DSN", "")
	dsn, source, err = PostgresDSN()
	if err != nil || dsn != "postgres://full/dsn" {
		t.Fatalf("file dsn: dsn %q err %v", dsn, err)
	}
	if !strings.Contains(source, "database.dsn") {
		t.Errorf("dsn source = %q", source)
	}

	dsnFixture(t, `{"skill_dir":"x"}`)
	if _, _, err := PostgresDSN(); err == nil {
		t.Fatal("absent database config must error")
	}
}

func TestBuildDSN(t *testing.T) {
	cases := []struct {
		name string
		db   Database
		want string
	}{
		{"defaults", Database{DBName: "d"}, "postgres://127.0.0.1:5432/d?sslmode=disable"},
		{"user only", Database{Host: "h", User: "u", DBName: "d"}, "postgres://u@h:5432/d?sslmode=disable"},
		{"password without user", Database{Host: "h", Password: "p", DBName: "d"}, "postgres://h:5432/d?sslmode=disable"},
		{"empty db", Database{Host: "h"}, "postgres://h:5432/?sslmode=disable"},
		{
			"escaping",
			Database{Host: "h", User: "u@x", Password: "p:/w", DBName: "d b", SSLMode: "verify-full"},
			"postgres://u%40x:p%3A%2Fw@h:5432/d%20b?sslmode=verify-full",
		},
	}
	for _, c := range cases {
		if got := c.db.buildDSN(); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestRedact(t *testing.T) {
	cases := map[string]string{
		"postgres://u:p@h:5432/d":   "postgres://u:%2A%2A%2A%2A@h:5432/d",
		"postgres://u@h/d":          "postgres://u@h/d",
		"postgres://h/d?sslmode=on": "postgres://h/d?sslmode=on",
		"://bad":                    "://bad",
	}
	for in, want := range cases {
		if got := Redact(in); got != want {
			t.Errorf("Redact(%q) = %q, want %q", in, got, want)
		}
	}
}
