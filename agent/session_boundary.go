// SPDX-License-Identifier: AGPL-3.0-or-later
package agent

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	actool "github.com/Autumn-27/norma/tool"
)

// sealedSessionOptions stops the SDK from appending unwrapped host executors
// after KUDETA has applied its tool catalog, workspace and network boundaries.
func sealedSessionOptions(opts agentcore.Options) agentcore.Options {
	opts.DisableBackgroundTasks = true
	opts.EnableWebFetch = false
	opts.EnableWebSearch = false
	if opts.Tools == nil {
		opts.Tools = []actool.CoreTool{}
	}
	aliasMap := buildToolAliasMap(opts.Tools)
	var run *runLifecycle
	for _, tool := range opts.Tools {
		if bound, ok := tool.(*runBoundTool); ok && bound.run != nil {
			run = bound.run
			break
		}
	}
	if run != nil {
		run.mu.Lock()
		if opts.MaxDuration > 0 {
			run.setDeadline(time.Now().Add(opts.MaxDuration))
			run.maxDuration = opts.MaxDuration
		}
		if opts.MaxTurns > 0 {
			run.maxTurns = opts.MaxTurns
		}
		if opts.Compaction != nil && opts.Compaction.ContextWindow > 0 {
			run.contextWindowTokens = opts.Compaction.ContextWindow
		}
		run.activeSession = true
		if run.loopGuard == nil {
			run.loopGuard = newToolCallLoopGuard()
		}
		run.mu.Unlock()
		opts.Hooks = &runLifecycleHooks{inner: opts.Hooks, run: run}
	}
	if opts.Provider != nil && (run != nil || len(aliasMap) > 0) {
		runtime := &runStateProvider{
			Provider:      opts.Provider,
			run:           run,
			callModel:     opts.Deps.CallModel,
			callModelSync: opts.Deps.CallModelSync,
			aliasMap:      aliasMap,
		}
		opts.Deps.CallModel = runtime.Stream
		opts.Deps.CallModelSync = runtime.Complete
	}
	return opts
}

func executionBaseTools(base []actool.CoreTool) []actool.CoreTool {
	return executionBaseToolsForRole("", base)
}

func executionBaseToolsForRole(agentKey string, base []actool.CoreTool) []actool.CoreTool {
	// Reporter writes Markdown reports from stored graph/trace/traffic records
	// and needs neither WebFetch nor background process management tools.
	if agentKey == "reporter" {
		return wrapExecutionJobTools(base)
	}
	existing := make(map[string]bool, len(base))
	for _, t := range base {
		existing[executionName(t.Name())] = true
	}
	extras := []actool.CoreTool{newWebFetchBaseTool()}
	includeBackground := !actool.BackgroundTasksDisabled() &&
		agentKey != "planner" &&
		agentKey != "retester" &&
		agentKey != "mainagent" &&
		agentKey != "goals"
	if includeBackground {
		extras = append(extras, actool.NewMonitor(), actool.NewTaskOutput(), actool.NewTaskList(), actool.NewTaskStop())
	}
	out := make([]actool.CoreTool, 0, len(base)+len(extras))
	out = append(out, base...)
	for _, t := range extras {
		if !existing[executionName(t.Name())] {
			out = append(out, t)
		}
	}
	return wrapExecutionJobTools(out)
}

func wrapExecutionJobTools(tools []actool.CoreTool) []actool.CoreTool {
	out := make([]actool.CoreTool, len(tools))
	copy(out, tools)
	for index, tool := range out {
		if definition, ok := executionJobDefinitions[executionName(tool.Name())]; ok {
			out[index] = &executionJobTool{CoreTool: tool, definition: definition}
		}
	}
	return out
}

func (s *executionState) taskManager() (*actool.Manager, error) {
	if actool.BackgroundTasksDisabled() {
		return nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("execution session is closed")
	}
	if s.tasks != nil {
		return s.tasks, nil
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	manager, err := actool.NewManager("kudeta-" + hex.EncodeToString(id[:]))
	if err != nil {
		return nil, errors.New("cannot create isolated background task state")
	}
	s.tasks = manager
	return manager, nil
}
