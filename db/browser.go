// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

const defaultBrowserArgs = `["--headless","--isolated","--executable-path","/opt/kudeta-browser/chrome","--viewport-size","1366x768"]`

// Previous shipped default pinned a stale Chrome/140.0.0.0 User-Agent that
// conflicted with Patchright Chromium's real binary version and Client Hints.
const staleUABrowserArgs = `["--headless","--isolated","--executable-path","/opt/kudeta-browser/chrome","--user-agent","Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36","--viewport-size","1366x768"]`

// These shipped defaults passed Chromium flags to the MCP parser, which exits
// before its handshake. Recognize only that known configuration when upgrading.
const invalidBrowserArgs = `["@playwright/mcp","--headless","--executable-path","/root/.cache/ms-playwright/chromium-1248/chrome-linux64/chrome","--disable-blink-features=AutomationControlled","--user-agent","Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36","--viewport-size","1366x768","--locale","en-US"]`

func (d *DB) seedBrowserMCP() error {
	if _, err := d.Exec(`
INSERT INTO mcp_servers(name, transport, command, args, env, enabled)
VALUES ('browser', 'stdio', 'playwright-mcp', $1, '{}', false)
ON CONFLICT (name) DO NOTHING`, defaultBrowserArgs); err != nil {
		return err
	}
	var command, transport string
	var original json.RawMessage
	if err := d.QueryRow(`SELECT command, transport, args FROM mcp_servers WHERE name='browser'`).Scan(&command, &transport, &original); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if transport != "stdio" || (command != "npx" && command != "playwright-mcp") {
		return nil
	}
	var args, invalid, staleUA, defaults []string
	if json.Unmarshal(original, &args) != nil {
		return nil
	}
	_ = json.Unmarshal([]byte(invalidBrowserArgs), &invalid)
	_ = json.Unmarshal([]byte(staleUABrowserArgs), &staleUA)
	_ = json.Unmarshal([]byte(defaultBrowserArgs), &defaults)
	var base, routing []string
	for i := 0; i < len(args); i++ {
		name, _, inline := strings.Cut(args[i], "=")
		if name == "--proxy-server" || name == "--proxy-bypass" {
			routing = append(routing, args[i])
			if !inline && i+1 < len(args) {
				i++
				routing = append(routing, args[i])
			}
			continue
		}
		base = append(base, args[i])
	}
	knownDefault := false
	if command == "npx" {
		knownDefault = slices.Equal(base, []string{"@playwright/mcp", "--headless"}) || slices.Equal(base, invalid)
	} else if command == "playwright-mcp" {
		knownDefault = slices.Equal(base, staleUA)
	}
	if !knownDefault {
		return nil
	}
	replacement, err := json.Marshal(append(defaults, routing...))
	if err != nil {
		return err
	}
	// Preserve env, enablement, visibility and any concurrent administrator edit.
	_, err = d.Exec(`UPDATE mcp_servers SET command='playwright-mcp', args=$1
WHERE name='browser' AND transport='stdio' AND command=$2 AND args=$3`, string(replacement), command, string(original))
	return err
}
