// SPDX-License-Identifier: AGPL-3.0-or-later

package notify

// Snapshot is the JSON contract of the notification_events.snapshot column.
// The db layer writes it inside the finding-persistence transaction and the
// server delivery engine reads it for rendering and filter matching; the type
// lives here because it is notification-domain payload: db only serializes it
// and does not interpret the fields.
//
// Finding fields are stored redundantly instead of re-read at render time
// because findings get renamed, retriaged and refixed afterwards, while the
// push must reflect the state at event time; a re-read would silently report
// "downgraded to low after the fact". The redundancy also frees fan-out and
// rendering from joining three tables.
type Snapshot struct {
	// Event kind: finding_created / finding_status_changed.
	Kind      string  `json:"kind"`
	FindingID int64   `json:"finding_id"`
	TaskID    int64   `json:"task_id"`
	VulnClass string  `json:"vulnclass"`
	Name      string  `json:"name"`
	Severity  string  `json:"severity"`
	Summary   string  `json:"summary"`
	AssetIDs  []int64 `json:"asset_ids"`
	// Non-empty only for kind=finding_status_changed.
	FromStatus string `json:"from_status,omitempty"`
	ToStatus   string `json:"to_status,omitempty"`
}

// Item is one finding to deliver, ready for channel rendering.
type Item struct {
	FindingID int64
	Name      string
	VulnClass string
	Severity  string
	Summary   string
	// Assets holds resolved asset display names (domains/IPs). The server
	// fills it; this package never touches the database.
	Assets []string
	// DetailURL is the finding back-link; empty means no public_base_url was
	// configured and the link is omitted at render time.
	DetailURL string
	// Status-change events only; when both are non-empty the message renders
	// as "pending → fixed".
	FromStatus string
	ToStatus   string
}

// IsStatusChange reports whether the item is a status-change event.
func (i Item) IsStatusChange() bool { return i.FromStatus != "" || i.ToStatus != "" }

// Title returns the display title: the human-assigned name when present, the
// vulnclass as fallback, and a placeholder when both are empty. It never
// returns an empty title.
func (i Item) Title() string {
	if i.Name != "" {
		return i.Name
	}
	if i.VulnClass != "" {
		return i.VulnClass
	}
	return "(untitled finding)"
}

// Message is the complete content of one channel send.
type Message struct {
	// Length 1 for a single push; a whole batch for digest sends. Empty is
	// illegal, callers must guarantee at least one item.
	Items []Item
	// Batch=true renders as a digest message (own title, time window, count).
	Batch bool
	// WindowMinutes is the digest period in minutes, used only for the copy
	// "in the last N minutes" when Batch=true. The value comes from config
	// instead of time.Now() at render time so rendering stays deterministic
	// and testable.
	WindowMinutes int
	// HomeURL is the platform panel address (global public_base_url); empty
	// means no panel entry link.
	HomeURL string
}
