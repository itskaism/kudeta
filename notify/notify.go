// SPDX-License-Identifier: AGPL-3.0-or-later

// Package notify is the delivery adapter layer that turns finding events into
// messages for IM and email channels. It is a leaf package: standard library
// only, no database, no server. Channel configuration arrives as a decoded
// JSONB map and the payload as a Message, so signing, truncation and filter
// matching stay testable without PostgreSQL; the host orchestrates the rest.
//
// Concurrency: Channel implementations are stateless. One instance serves many
// channel configs concurrently and every credential comes from the cfg
// argument; nothing webhook-shaped is ever cached in an instance field.
package notify

// Channel kind identifiers. The values are also the legal set of
// notification_channels.kind; the server whitelist-checks them.
const (
	KindDingTalk = "dingtalk" // DingTalk custom robot
	KindFeishu   = "feishu"   // Feishu (incl. Lark) custom robot
	KindWeCom    = "wecom"    // WeCom group robot
	KindWebhook  = "webhook"  // generic webhook: custom method/headers/JSON template
	KindTelegram = "telegram" // Telegram Bot API
	KindEmail    = "email"    // SMTP email
)

// Event kinds, mirroring notification_events.kind.
const (
	EventFindingCreated       = "finding_created"
	EventFindingStatusChanged = "finding_status_changed"
)

// InitKind is the fallback when a stored config has an empty kind.
const InitKind = KindDingTalk

// severityRank maps a finding severity to a comparable ordinal. Unknown
// severities rank 0, so every non-empty min_severity blocks them: when in
// doubt, skip instead of flooding the room with guesses.
var severityRank = map[string]int{
	"low":      1,
	"medium":   2,
	"high":     3,
	"critical": 4,
}

// SeverityRank returns the severity ordinal; unknown severities return 0.
func SeverityRank(severity string) int { return severityRank[severity] }

// Lang, when wired by the server, returns the active user-facing output
// language ("en"/"ko"/"zh"/"es"/"ja") for the strings this package renders
// into push and email messages (severity and status labels). It stays an
// injected func so the package keeps its standard-library-only dependency set:
// it must not import config, db or server. nil (unit tests, standalone use)
// makes labelLang fall back to "ko", which is what the localization golden
// tests pin.
var Lang func() string

func labelLang() string {
	if Lang != nil {
		switch v := Lang(); v {
		case "en", "ko", "zh", "es", "ja":
			return v
		}
	}
	return "ko"
}

// severityLabels and statusLabels hold the per-language display strings. The
// "ko" table carries the exact Korean values the golden tests pin.
var severityLabels = map[string]map[string]string{
	"ko": {"critical": "🔴 심각", "high": "🟠 높음", "medium": "🟡 중간", "low": "🔵 낮음"},
	"en": {"critical": "🔴 Critical", "high": "🟠 High", "medium": "🟡 Medium", "low": "🔵 Low"},
	"zh": {"critical": "🔴 严重", "high": "🟠 高危", "medium": "🟡 中危", "low": "🔵 低危"},
	"es": {"critical": "🔴 Crítico", "high": "🟠 Alto", "medium": "🟡 Medio", "low": "🔵 Bajo"},
	"ja": {"critical": "🔴 重大", "high": "🟠 高", "medium": "🟡 中", "low": "🔵 低"},
}

var statusLabels = map[string]map[string]string{
	"ko": {"pending": "처리 대기", "in_progress": "처리 중", "confirmed": "확인됨", "resolved": "처리됨", "fixed": "수정됨", "false_positive": "오탐", "ignored": "무시", "duplicate": "중복", "risk_accepted": "위험 수용"},
	"en": {"pending": "Pending", "in_progress": "In progress", "confirmed": "Confirmed", "resolved": "Resolved", "fixed": "Fixed", "false_positive": "False positive", "ignored": "Ignored", "duplicate": "Duplicate", "risk_accepted": "Risk accepted"},
	"zh": {"pending": "待处理", "in_progress": "处理中", "confirmed": "已确认", "resolved": "已处理", "fixed": "已修复", "false_positive": "误报", "ignored": "忽略", "duplicate": "重复", "risk_accepted": "接受风险"},
	"es": {"pending": "Pendiente", "in_progress": "En curso", "confirmed": "Confirmado", "resolved": "Resuelto", "fixed": "Corregido", "false_positive": "Falso positivo", "ignored": "Ignorado", "duplicate": "Duplicado", "risk_accepted": "Riesgo aceptado"},
	"ja": {"pending": "対応待ち", "in_progress": "対応中", "confirmed": "確認済み", "resolved": "対応済み", "fixed": "修正済み", "false_positive": "誤検知", "ignored": "無視", "duplicate": "重複", "risk_accepted": "リスク受容"},
}

// SeverityLabel returns the emoji-prefixed severity name in the current output
// language, for message titles and card coloring. Unknown severities are
// echoed unchanged, never invented.
func SeverityLabel(severity string) string {
	if v, ok := severityLabels[labelLang()][severity]; ok {
		return v
	}
	return severity
}

// StatusLabel translates a triage status into the current output language for
// status-change messages. Unknown statuses are echoed unchanged.
func StatusLabel(status string) string {
	if v, ok := statusLabels[labelLang()][status]; ok {
		return v
	}
	return status
}

// AtLeast reports whether severity meets the min gate. An empty min means no
// gate at all. Unknown severities rank 0 and are rejected by any non-empty min
// (see severityRank).
func AtLeast(severity, min string) bool {
	if min == "" {
		return true
	}
	return SeverityRank(severity) >= SeverityRank(min)
}
