// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// PostgresDSN resolves the connection string with precedence
//
//	KUDETA_PG_DSN  >  file database.dsn  >  assembled file fields
//
// and returns the source label used for startup logging. There is deliberately
// no default DSN: absent configuration is an error naming the inspected file.
func PostgresDSN() (dsn, source string, err error) {
	if v := strings.TrimSpace(os.Getenv("KUDETA_PG_DSN")); v != "" {
		return v, "environment variable KUDETA_PG_DSN", nil
	}
	db := Load().Database
	if d := strings.TrimSpace(db.DSN); d != "" {
		return d, fmt.Sprintf("config file %s (database.dsn)", Path()), nil
	}
	if db.Host != "" || db.DBName != "" || db.User != "" {
		return db.buildDSN(), fmt.Sprintf("config file %s (database fields)", Path()), nil
	}
	return "", "", fmt.Errorf("database configuration not found: environment variable KUDETA_PG_DSN is not set, and config file %s has no database (dsn or host/user/dbname) configuration. Create a config file or set the environment variable, then try again", Path())
}

// buildDSN assembles a postgres URL from the component fields. Host, port and
// sslmode take their conventional defaults; userinfo is omitted without a user,
// and a password without a user is dropped.
func (d Database) buildDSN() string {
	host := d.Host
	if host == "" {
		host = "127.0.0.1"
	}
	port := d.Port
	if port == 0 {
		port = 5432
	}
	sslmode := d.SSLMode
	if sslmode == "" {
		sslmode = "disable"
	}
	u := url.URL{
		Scheme:   "postgres",
		Host:     host + ":" + strconv.Itoa(port),
		Path:     "/" + d.DBName,
		RawQuery: url.Values{"sslmode": {sslmode}}.Encode(),
	}
	if d.User != "" {
		if d.Password != "" {
			u.User = url.UserPassword(d.User, d.Password)
		} else {
			u.User = url.User(d.User)
		}
	}
	return u.String()
}

// Redact masks the password in a DSN for logging. Input that cannot be parsed,
// or that carries no password, is returned as-is.
func Redact(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		return dsn
	}
	if u.User != nil {
		if _, ok := u.User.Password(); ok {
			u.User = url.UserPassword(u.User.Username(), "****")
		}
	}
	return u.String()
}
