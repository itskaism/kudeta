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

// severityLabels and statusLabels hold the display strings this package renders
// into push and email messages.
var severityLabels = map[string]string{
	"critical": "🔴 Critical", "high": "🟠 High", "medium": "🟡 Medium", "low": "🔵 Low",
}

var statusLabels = map[string]string{
	"pending": "Pending", "in_progress": "In progress", "confirmed": "Confirmed", "resolved": "Resolved",
	"fixed": "Fixed", "false_positive": "False positive", "ignored": "Ignored", "duplicate": "Duplicate",
	"risk_accepted": "Risk accepted",
}

// SeverityLabel returns the emoji-prefixed severity name for message titles and
// card coloring. Unknown severities are echoed unchanged, never invented.
func SeverityLabel(severity string) string {
	if v, ok := severityLabels[severity]; ok {
		return v
	}
	return severity
}

// StatusLabel turns a triage status into a display label for status-change
// messages. Unknown statuses are echoed unchanged.
func StatusLabel(status string) string {
	if v, ok := statusLabels[status]; ok {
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
