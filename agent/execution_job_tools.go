// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import actool "github.com/Autumn-27/norma/tool"

type executionJobDefinition struct {
	description string
	schema      map[string]any
}

var executionJobDefinitions = func() map[string]executionJobDefinition {
	object := func(properties map[string]any, required ...string) map[string]any {
		schema := map[string]any{"type": "object", "properties": properties, "additionalProperties": false}
		if len(required) > 0 {
			schema["required"] = required
		}
		return schema
	}
	command := func(monitor bool) map[string]any {
		minimum, defaultTimeout := 1, 300000
		if monitor {
			minimum, defaultTimeout = 0, 0
		}
		properties := map[string]any{
			"command":     map[string]any{"type": "string", "description": "Command executed only inside the engagement sandbox."},
			"description": map[string]any{"type": "string", "description": "Short explanation of the process."},
			"timeout_ms":  map[string]any{"type": "integer", "minimum": minimum, "maximum": 3600000, "default": defaultTimeout, "description": "Hard wall-clock deadline, including background time. Monitor alone permits 0 until stopped or the agent run ends."},
		}
		if !monitor {
			properties["yield_ms"] = map[string]any{"type": "integer", "minimum": 0, "maximum": 60000, "default": 30000, "description": "Wait this long for output, then return the job ID without extending its deadline."}
			properties["run_in_background"] = map[string]any{"type": "boolean", "description": "Return immediately after starting. TaskOutput must be available."}
		}
		return object(properties, "command")
	}
	return map[string]executionJobDefinition{
		"bash":    {"Run a command inside the engagement sandbox. timeout_ms is a hard deadline even in the background; yield_ms only controls how long this call waits. Results retain a durable job ID, process status, exit code and SHA-256 output artifact. Read TaskOutput when a job settles. A completed process or zero exit code is not a verified task/test verdict. All running processes are stopped when this agent run ends.", command(false)},
		"monitor": {"Start a sandboxed run-bound monitor, returning its job ID immediately. Output is retained up to 50 MiB. timeout_ms sets a hard deadline; 0 runs until TaskStop or run cleanup. Use TaskOutput for evidence. Completion is a process fact, not a verification verdict.", command(true)},
		"taskoutput": {"Read a durable process receipt and a bounded output page from this workspace, including earlier runs. block=true (or setting timeout_ms > 0) waits at most timeout_ms without cancelling or extending the job. Terminal output is checked against its recorded SHA-256; interrupted/unsealed or changed artifacts are never verified. Continue at next_offset_bytes when truncated. The result's verdict remains unverified: inspect the actual evidence before claiming success.", object(map[string]any{
			"task_id":      map[string]any{"type": "string", "description": "Exact job ID returned by Bash or Monitor."},
			"block":        map[string]any{"type": "boolean", "default": false},
			"timeout_ms":   map[string]any{"type": "integer", "minimum": 0, "maximum": 60000, "default": 30000},
			"offset_bytes": map[string]any{"type": "integer", "minimum": 0, "default": 0},
			"max_bytes":    map[string]any{"type": "integer", "minimum": 1, "maximum": 65536, "default": 16384},
		}, "task_id")},
		"tasklist": {"List up to 50 recent durable process receipts for this workspace, with running jobs first. Process status is not a verification verdict. Shell PTY sessions are separate; use shell_list for those.", object(map[string]any{})},
		"taskstop": {"Cancel one process owned by this run, or omit task_id to cancel all of this run's processes. Kills the sandbox process group and preserves output and terminal receipts. Cannot cancel another run's jobs. Shell PTY sessions use shell_close.", object(map[string]any{"task_id": map[string]any{"type": "string", "description": "Exact current-run job ID. Empty cancels all current-run jobs."}})},
	}
}()

type executionJobTool struct {
	actool.CoreTool
	definition executionJobDefinition
}

func (t *executionJobTool) Description() string         { return t.definition.description }
func (t *executionJobTool) Prompt() string              { return "" }
func (t *executionJobTool) InputSchema() map[string]any { return t.definition.schema }
