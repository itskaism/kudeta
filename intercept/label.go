// SPDX-License-Identifier: AGPL-3.0-or-later

package intercept

// judgeActionLabels are the three verdict actions as display labels. The enum
// keys and the "[model] " source marker are identifiers, so the English label
// keeps the key; the table stays explicit because approval rows render it.
var judgeActionLabels = map[string]string{
	"allow": "allow",
	"deny":  "deny",
	"ask":   "ask",
}

// judgeActionLabel returns the label for a verdict action and passes an
// unknown action through unchanged.
func judgeActionLabel(action string) string {
	if label, ok := judgeActionLabels[action]; ok {
		return label
	}
	return action
}
