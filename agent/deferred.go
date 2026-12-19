// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"encoding/json"

	"github.com/Autumn-27/norma/llm"
	actool "github.com/Autumn-27/norma/tool"
)

// deferredSystem marks the whole session-fixed prefix for caching. Per-turn
// runtime context comes after this boundary; skill-gated names stay out.
func deferredSystem(sysText string, def DeferredInfo) (system []string, boundary int) {
	sysText += def.FindingGuidance
	block := actool.RenderDeferredToolsBlock(def.GlobalNames)
	switch {
	case block != "":
		system = []string{sysText, block}
	case sysText != "":
		system = []string{sysText}
	default:
		return []string{""}, 0
	}
	return system, len(system)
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
