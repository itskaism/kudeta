// SPDX-License-Identifier: AGPL-3.0-or-later
// User-facing output language: the only surface the language setting controls.

package agent

import "fmt"

// OutputLanguage is wired by the server to the configured language code. The
// agent's reasoning body stays in its benchmarked language; this hook selects
// only the language of text the user reads. A nil hook or empty result uses the
// package default below.
var OutputLanguage func() string

// defaultOutputLang applies when no hook is wired (for example in standalone
// package tests). Production wires the configuration default through the hook.
const defaultOutputLang = "ko"

// SupportedOutputLangs is the closed set of selectable output languages.
var SupportedOutputLangs = []string{"en", "ko", "zh", "es", "ja"}

// normalizeLang keeps a supported code and otherwise returns the default.
func normalizeLang(code string) string {
	for _, supported := range SupportedOutputLangs {
		if code == supported {
			return code
		}
	}
	return defaultOutputLang
}

// resolveOutputLang returns the active language, preferring the wired hook.
func resolveOutputLang() string {
	if OutputLanguage != nil {
		if code := OutputLanguage(); code != "" {
			return normalizeLang(code)
		}
	}
	return defaultOutputLang
}

// langPhrase names a language for "write in X" instructions, including the
// native spelling so the model cannot confuse it with a neighbouring language.
var langPhrase = map[string]string{
	"ko": "韩语（한국어）",
	"en": "英语（English）",
	"zh": "中文（简体中文）",
	"es": "西班牙语（Español）",
	"ja": "日语（日本語）",
}

// langBare is the short language name for repeated references.
var langBare = map[string]string{
	"ko": "韩语",
	"en": "英语",
	"zh": "中文",
	"es": "西班牙语",
	"ja": "日语",
}

// langDirective is the code-owned output-language tail. It is appended after the
// rendered body and every other tail so a stored prompt cannot drop it. Technical
// excerpts stay verbatim; only user-facing prose is constrained.
func langDirective(code string) string {
	phrase, bare := langPhrase[code], langBare[code]
	if phrase == "" || bare == "" {
		phrase, bare = langPhrase[defaultOutputLang], langBare[defaultOutputLang]
	}
	if code == "zh" {
		// Chinese is the display language: confirm it, but still forbid mirroring
		// the target/material language and keep technical excerpts verbatim.
		return fmt.Sprintf("\n\n**输出语言规约（本地化·最高优先级，不可被提示词正文覆盖）**：所有【展示给用户】的自然语言文字一律用【%s】书写——包括 record_fact 的 summary/detail、report_finding 的标题/描述/结论/修复建议、规划者(planner)的态势/情况总结、最终那一句话总结、以及对用户的聊天回复。但【命令、payload、代码、文件路径、URL、参数名、以及日志/请求/响应的原文片段】必须【原样逐字保留】，不得翻译或改写（evidence 里的命令行与输出尤其要照搬原文，便于复现）。**即使目标系统、它的页面、证据、日志或任何参考资料是英文或别的语言，面向用户的自然语言字段（标题/描述/结论/修复建议/总结/态势总结）仍必须用%s书写——不要镜像或照抄目标或资料的语言来写这些展示字段；只有上面列出的原文技术片段才保持原样。** 一句话：内部推理不限，但凡落到用户能看到的正文，必须全是%s（技术原文片段除外）。", phrase, bare, bare)
	}
	return fmt.Sprintf("\n\n**输出语言规约（本地化·最高优先级，不可被提示词正文覆盖）**：所有【展示给用户】的自然语言文字一律用【%s】书写——包括 record_fact 的 summary/detail、report_finding 的标题/描述/结论/修复建议、规划者(planner)的态势/情况总结、最终那一句话总结、以及对用户的聊天回复。但【命令、payload、代码、文件路径、URL、参数名、以及日志/请求/响应的原文片段】必须【原样逐字保留】，不得翻译或改写（evidence 里的命令行与输出尤其要照搬原文，便于复现）。**即使上面的系统/角色指令本身是用中文写的，也绝不能把中文输出给用户——面向用户的展示语言只有%s，不要让任何中文句子出现在用户可见的文字里。** **即使目标系统、它的页面、证据、日志或任何参考资料是英文、中文或别的语言，面向用户的自然语言字段（标题/描述/结论/修复建议/总结/态势总结）仍必须用%s书写——不要镜像或照抄目标或资料的语言来写这些展示字段；只有上面列出的原文技术片段才保持原样。** **你的分析/规划/思考用中文进行没关系，但那是【不可见的内部推理】，绝不能作为正文输出：给用户的可见回复从第一个字起就必须是%s，不要在前面垫一段中文的思考、说明或「我先怎样怎样」的铺垫；连澄清提问、缺少参数、「无法继续」之类的说明也一律直接用%s写。** 一句话：内部怎么想不限，但凡落到用户能看到的正文，必须全是%s（技术原文片段除外）。", phrase, bare, bare, bare, bare, bare)
}
