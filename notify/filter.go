// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Filter is the JSON contract of the notification_channels.filter column: the
// per-channel-instance delivery conditions. Every field is optional and the
// zero value means "no filtering", which is also the fallback for malformed
// config (see ParseFilter).
type Filter struct {
	// MinSeverity is the lowest severity gate (low/medium/high/critical);
	// empty means no gate.
	MinSeverity string `json:"min_severity"`
	// Empty TaskIDs/AssetIDs mean unrestricted; non-empty requires an
	// intersection with the event.
	TaskIDs  []int64 `json:"task_ids"`
	AssetIDs []int64 `json:"asset_ids"`
	// Empty VulnClassInclude admits everything; non-empty requires the
	// vulnclass to contain at least one keyword. A VulnClassExclude hit
	// excludes before includes are considered. Matching is a case-insensitive
	// substring test, safer than regex: a mistyped pattern must not be able to
	// silently disable a channel.
	VulnClassInclude []string `json:"vulnclass_include"`
	VulnClassExclude []string `json:"vulnclass_exclude"`
	// OnStatusChange decides whether this channel receives finding
	// status-change events (meaningful only in realtime mode).
	OnStatusChange bool `json:"on_status_change"`
}

// ParseFilter parses a channel filter config.
//
// It never returns an error, by design: malformed filter config degrades to
// the zero Filter (no filtering, everything matches). For a finding
// notification system, one extra push beats silently missing a critical
// finding; making a parse error mean "do not push" produces a channel that
// looks configured yet delivers nothing, the worst failure mode.
func ParseFilter(raw []byte) Filter {
	var f Filter
	if len(raw) == 0 {
		return f
	}
	// On failure f stays zero: no filtering.
	_ = json.Unmarshal(raw, &f)
	return f
}

// ValidMinSeverity reports whether s is a legal severity gate (empty means no
// gate).
func ValidMinSeverity(s string) bool {
	if s == "" {
		return true
	}
	_, ok := severityRank[s]
	return ok
}

// Validate checks the restricted-value fields of a filter, for the save path.
//
// It must block at write time: Match treats an unknown gate as rank 0 vs rank 0
// which always passes, so a typo in min_severity ("hgih") would silently
// disable the filter into "deliver everything". That direction matches this
// package's over-deliver bias (nothing is lost), but the operator would believe
// they configured tiered routing while actually flooding the room, with no
// hint of the mistake. Silent degradation is exactly what an entry point
// should catch.
//
// Validate is only for the write path. Reads keep ParseFilter's lenient
// semantics so historical bad values never make a channel unreadable.
func (f Filter) Validate() error {
	if !ValidMinSeverity(f.MinSeverity) {
		return fmt.Errorf("invalid minimum severity: %q. Choose low / medium / high / critical, or leave it empty for no limit", f.MinSeverity)
	}
	for _, id := range f.TaskIDs {
		if id <= 0 {
			return fmt.Errorf("invalid task_id filter: %d (must be a positive integer)", id)
		}
	}
	for _, id := range f.AssetIDs {
		if id <= 0 {
			return fmt.Errorf("invalid asset_id filter: %d (must be a positive integer)", id)
		}
	}
	return nil
}

// Match decides whether an event should be delivered to a channel carrying
// this filter.
//
// It never returns an error, like ParseFilter: every internal surprise counts
// as a match. Order: event kind, severity gate, task/asset scope, vulnclass
// keywords.
func Match(f Filter, s Snapshot) bool {
	// Status-change events only reach channels that opted in. Default off:
	// most people mean "tell me about new findings" by "push", not a running
	// commentary of every status transition.
	if s.Kind == EventFindingStatusChanged && !f.OnStatusChange {
		return false
	}
	if !AtLeast(s.Severity, f.MinSeverity) {
		return false
	}
	if len(f.TaskIDs) > 0 && !slices.Contains(f.TaskIDs, s.TaskID) {
		return false
	}
	if len(f.AssetIDs) > 0 && !intersectsInt(f.AssetIDs, s.AssetIDs) {
		return false
	}
	// Exclude first: any excluded keyword eliminates the event even when an
	// include keyword also matches.
	if len(f.VulnClassExclude) > 0 && containsAnyFold(s.VulnClass, f.VulnClassExclude) {
		return false
	}
	if len(f.VulnClassInclude) > 0 && !containsAnyFold(s.VulnClass, f.VulnClassInclude) {
		return false
	}
	return true
}

func intersectsInt(a, b []int64) bool {
	// Linear scan: both sides are human-checked sets of a few dozen ids, so a
	// map costs more than it saves.
	for _, v := range b {
		if slices.Contains(a, v) {
			return true
		}
	}
	return false
}

// containsAnyFold reports whether s contains any keyword, case-insensitively.
func containsAnyFold(s string, keywords []string) bool {
	lower := strings.ToLower(s)
	for _, kw := range keywords {
		kw = strings.ToLower(strings.TrimSpace(kw))
		if kw != "" && strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}
