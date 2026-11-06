// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"encoding/json"

	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
)

// deferredSystem appends the finding guidance and, when globally available MCP
// names exist, a final <available-deferred-tools> segment. That segment is part
// of the session-fixed system prompt, so the boundary covers the whole prompt
// and the block is cached with it. Skill-gated names stay out; they surface
// when their skill is unlocked. With no block the prompt stays one segment and
// the boundary is zero.
func deferredSystem(sysText string, def DeferredInfo) (system []string, boundary int) {
	sysText += def.FindingGuidance
	block := actool.RenderDeferredToolsBlock(def.GlobalNames)
	if block == "" {
		return []string{sysText}, 0
	}
	system = []string{sysText, block}
	boundary = len(system)
	return system, boundary
}

// seedUnlockFromHistory replays Skill uses from prior messages so a fresh
// session does not lose the MCPs a resumed conversation already unlocked. The
// main agent rebuilds its session every turn; without the replay the model can
// see a revealed name but not call it.
func seedUnlockFromHistory(msgs []llm.Message, unlockSkill func(string)) {
	if unlockSkill == nil {
		return
	}
	for _, msg := range msgs {
		for _, block := range msg.ToolUses() {
			if block.Name != "Skill" {
				continue
			}
			var input struct {
				Name string `json:"name"`
			}
			if json.Unmarshal(block.Input, &input) == nil && input.Name != "" {
				unlockSkill(input.Name)
			}
		}
	}
}
