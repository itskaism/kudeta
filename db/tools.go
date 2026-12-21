// SPDX-License-Identifier: AGPL-3.0-or-later

package db

import (
	"database/sql"
	"encoding/json"
	"sync/atomic"
)

var toolsCatalogGen atomic.Uint64

// ToolsGeneration returns a monotonic counter incremented after every write to
// the tools catalog so callers caching ListTools stay coherent across direct
// DB writes and HTTP updates.
func ToolsGeneration() uint64 { return toolsCatalogGen.Load() }

func bumpToolsGeneration() { toolsCatalogGen.Add(1) }

// Tool is one catalog row. Key and handler stay in code; the row carries the
// editable surface (description, per-parameter schema text, agent binding,
// switch) plus the custom-tool execution spec. Calls is a runtime aggregate
// filled from the usage ledger and never persisted here.
type Tool struct {
	Key         string          `json:"key"`
	System      bool            `json:"system"`
	Description string          `json:"description"`
	Schema      json.RawMessage `json:"schema"`
	Agents      []string        `json:"agents"`
	Enabled     bool            `json:"enabled"`
	Kind        string          `json:"kind"`
	Exec        json.RawMessage `json:"exec"`
	Deferred    bool            `json:"deferred"`
	Calls       int             `json:"calls"`
}

const toolCols = `key, system, description, schema, agents, enabled, kind, exec, deferred`

func schemaOrEmpty(schema json.RawMessage) json.RawMessage {
	if len(schema) == 0 {
		return json.RawMessage("{}")
	}
	return schema
}

func execOrEmpty(exec json.RawMessage) json.RawMessage {
	if len(exec) == 0 {
		return json.RawMessage("{}")
	}
	return exec
}

func agentsJSON(agents []string) json.RawMessage {
	if agents == nil {
		agents = []string{}
	}
	raw, err := json.Marshal(agents)
	if err != nil {
		return json.RawMessage("[]")
	}
	return raw
}

// SeedTool inserts a built-in's defaults once. An existing row is never touched,
// so UI edits survive restarts and migrations that alter defaults must say so.
func (d *DB) SeedTool(key, desc string, schema, agents json.RawMessage) error {
	if len(schema) == 0 {
		schema = json.RawMessage("{}")
	}
	if len(agents) == 0 {
		agents = json.RawMessage("[]")
	}
	_, err := d.Exec(`
INSERT INTO tools(key, system, description, schema, agents, enabled)
VALUES ($1, true, $2, $3, $4, true)
ON CONFLICT (key) DO NOTHING`, key, desc, schema, agents)
	if err == nil {
		bumpToolsGeneration()
	}
	return err
}

// AddAgentToToolBinding adds agentKey to each listed tool's binding if absent.
func (d *DB) AddAgentToToolBinding(agentKey string, keys []string) error {
	for _, key := range keys {
		_, err := d.Exec(`UPDATE tools SET agents = agents || to_jsonb($1::text) WHERE key=$2 AND NOT (agents ? $1)`, agentKey, key)
		if err != nil {
			return err
		}
	}
	bumpToolsGeneration()
	return nil
}

// RemoveAgentFromToolBindings removes a deleted agent from every binding.
func (d *DB) RemoveAgentFromToolBindings(agentKey string) error {
	_, err := d.Exec(`UPDATE tools SET agents = agents - $1 WHERE agents ? $1`, agentKey)
	if err == nil {
		bumpToolsGeneration()
	}
	return err
}

// RemoveAgentFromTool removes one agent from one tool's binding.
func (d *DB) RemoveAgentFromTool(agentKey, toolKey string) error {
	_, err := d.Exec(`UPDATE tools SET agents = agents - $1 WHERE key=$2 AND agents ? $1`, agentKey, toolKey)
	if err == nil {
		bumpToolsGeneration()
	}
	return err
}

// UpsertToolForce writes code defaults over a row (explicit reset), re-enabling
// it and keeping system=true.
func (d *DB) UpsertToolForce(key, desc string, schema, agents json.RawMessage) error {
	if len(schema) == 0 {
		schema = json.RawMessage("{}")
	}
	if len(agents) == 0 {
		agents = json.RawMessage("[]")
	}
	_, err := d.Exec(`
INSERT INTO tools(key, system, description, schema, agents, enabled)
VALUES ($1, true, $2, $3, $4, true)
ON CONFLICT (key) DO UPDATE
  SET description = EXCLUDED.description,
      schema      = EXCLUDED.schema,
      agents      = EXCLUDED.agents,
      enabled     = true`, key, desc, schema, agents)
	if err == nil {
		bumpToolsGeneration()
	}
	return err
}

// RefreshToolDefaults propagates a changed model-facing description/schema while
// preserving the user's binding and switch. Custom and unknown keys are no-ops.
func (d *DB) RefreshToolDefaults(key, desc string, schema json.RawMessage) error {
	_, err := d.Exec(`UPDATE tools SET description=$2, schema=$3, updated_at=now() WHERE key=$1 AND system`, key, desc, schemaOrEmpty(schema))
	if err == nil {
		bumpToolsGeneration()
	}
	return err
}

func scanTool(row interface{ Scan(...any) error }) (*Tool, error) {
	var t Tool
	var agents []byte
	if err := row.Scan(&t.Key, &t.System, &t.Description, &t.Schema, &agents, &t.Enabled, &t.Kind, &t.Exec, &t.Deferred); err != nil {
		return nil, err
	}
	if len(agents) > 0 {
		_ = json.Unmarshal(agents, &t.Agents)
	}
	if t.Agents == nil {
		t.Agents = []string{}
	}
	return &t, nil
}

func (d *DB) listTools(where string) ([]*Tool, error) {
	rows, err := d.Query(`SELECT ` + toolCols + ` FROM tools ` + where + ` ORDER BY key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Tool{}
	for rows.Next() {
		t, err := scanTool(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListTools returns the complete catalog ordered by key.
func (d *DB) ListTools() ([]*Tool, error) {
	return d.listTools("")
}

// ListCustomTools returns only user-defined rows.
func (d *DB) ListCustomTools() ([]*Tool, error) {
	return d.listTools("WHERE system=false")
}

// GetTool returns one row or (nil, nil) when the key is absent.
func (d *DB) GetTool(key string) (*Tool, error) {
	t, err := scanTool(d.QueryRow(`SELECT `+toolCols+` FROM tools WHERE key=$1`, key))
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return t, err
}

// CreateCustomTool inserts a user-defined tool; an existing key is an error.
func (d *DB) CreateCustomTool(t *Tool) error {
	_, err := d.Exec(`
INSERT INTO tools(key, system, description, schema, agents, enabled, kind, exec, deferred)
VALUES ($1, false, $2, $3, $4, $5, $6, $7, $8)`,
		t.Key, t.Description, schemaOrEmpty(t.Schema), agentsJSON(t.Agents),
		t.Enabled, t.Kind, execOrEmpty(t.Exec), t.Deferred)
	if err == nil {
		bumpToolsGeneration()
	}
	return err
}

// UpdateCustomTool updates a user-defined tool's editable fields.
func (d *DB) UpdateCustomTool(t *Tool) error {
	_, err := d.Exec(`
UPDATE tools SET description=$2, schema=$3, agents=$4, enabled=$5, kind=$6, exec=$7, deferred=$8
WHERE key=$1 AND system=false`,
		t.Key, t.Description, schemaOrEmpty(t.Schema), agentsJSON(t.Agents),
		t.Enabled, t.Kind, execOrEmpty(t.Exec), t.Deferred)
	if err == nil {
		bumpToolsGeneration()
	}
	return err
}

// DeleteCustomTool deletes a user-defined tool; built-ins are protected.
func (d *DB) DeleteCustomTool(key string) error {
	_, err := d.Exec(`DELETE FROM tools WHERE key=$1 AND system=false`, key)
	if err == nil {
		bumpToolsGeneration()
	}
	return err
}

// UpdateTool saves the page-editable fields of any row. The key never changes.
func (d *DB) UpdateTool(key, desc string, schema, agents json.RawMessage, enabled bool) error {
	if len(schema) == 0 {
		schema = json.RawMessage("{}")
	}
	if len(agents) == 0 {
		agents = json.RawMessage("[]")
	}
	_, err := d.Exec(`
UPDATE tools SET description=$2, schema=$3, agents=$4, enabled=$5 WHERE key=$1`,
		key, desc, schema, agents, enabled)
	if err == nil {
		bumpToolsGeneration()
	}
	return err
}
