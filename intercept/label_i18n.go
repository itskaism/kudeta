// SPDX-License-Identifier: AGPL-3.0-or-later

package intercept

import "github.com/itskaism/kudeta/config"

// judgeActionLabels translates the three verdict actions into the active UI
// language. Enum keys and the "[model] " source marker are identifiers and are
// never translated; an unwired or unsupported language falls back to Korean.
var judgeActionLabels = map[string]map[string]string{
	"en": {"allow": "allow", "deny": "deny", "ask": "ask"},
	"ko": {"allow": "허용", "deny": "차단", "ask": "확인 요청"},
	"zh": {"allow": "允许", "deny": "拦截", "ask": "询问"},
	"es": {"allow": "permitir", "deny": "bloquear", "ask": "preguntar"},
	"ja": {"allow": "許可", "deny": "ブロック", "ask": "確認"},
}

func judgeActionLang() string {
	lang := config.ActiveLanguage()
	if _, ok := judgeActionLabels[lang]; ok {
		return lang
	}
	return "ko"
}

// judgeActionLabel returns the localized label for a verdict action and passes
// an unknown action through unchanged.
func judgeActionLabel(action string) string {
	switch action {
	case "allow", "deny", "ask":
		return judgeActionLabels[judgeActionLang()][action]
	default:
		return action
	}
}
