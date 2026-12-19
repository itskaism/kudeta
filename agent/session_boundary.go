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
	for _, tool := range opts.Tools {
		if bound, ok := tool.(*runBoundTool); ok && bound.run != nil {
			if opts.MaxDuration > 0 {
				bound.run.setDeadline(time.Now().Add(opts.MaxDuration))
			}
			opts.Hooks = &runLifecycleHooks{inner: opts.Hooks, run: bound.run}
			if opts.Provider != nil {
				runtime := &runStateProvider{Provider: opts.Provider, run: bound.run, callModel: opts.Deps.CallModel, callModelSync: opts.Deps.CallModelSync}
				opts.Deps.CallModel = runtime.Stream
				opts.Deps.CallModelSync = runtime.Complete
			}
			break
		}
	}
	return opts
}

func executionBaseTools(base []actool.CoreTool) []actool.CoreTool {
	existing := make(map[string]bool, len(base))
	for _, t := range base {
		existing[executionName(t.Name())] = true
	}
	extras := []actool.CoreTool{actool.NewWebFetch(actool.WebFetchConfig{})}
	if !actool.BackgroundTasksDisabled() {
		extras = append(extras, actool.NewMonitor(), actool.NewTaskOutput(), actool.NewTaskList(), actool.NewTaskStop())
	}
	out := make([]actool.CoreTool, 0, len(base)+len(extras))
	out = append(out, base...)
	for _, t := range extras {
		if !existing[executionName(t.Name())] {
			out = append(out, t)
		}
	}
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
