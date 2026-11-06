// SPDX-License-Identifier: AGPL-3.0-or-later

package agent

import (
	"strings"

	"github.com/itskaism/kudeta/db"
)

// constraintBlock renders this task's operation constraints (task_constraints)
// as a high-priority block appended to the planner/worker system prompt.
// allow/deny are grouped; empty when there are no constraints (or ts is nil).
// The framing deliberately puts these ABOVE the exploration/expansion
// heuristics so a declared boundary wins against "chase another entry surface".
func constraintBlock(ts *db.ExplorationStore) string {
	if ts == nil {
		return ""
	}
	rows, err := ts.ListConstraints()
	if err != nil || len(rows) == 0 {
		return ""
	}
	var allow, deny []string
	for _, c := range rows {
		text := strings.TrimSpace(c.Text)
		if text == "" {
			continue
		}
		if c.Kind == "allow" {
			allow = append(allow, "- "+text)
		} else {
			deny = append(deny, "- "+text)
		}
	}
	if len(allow) == 0 && len(deny) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n[Operation constraints (highest priority, above every exploration/expansion heuristic below; before generating any intent or executing any action you must first self-check for violations — if it violates a constraint, do not proceed)]:")
	if len(allow) > 0 {
		b.WriteString("\nAllowed operations:\n")
		b.WriteString(strings.Join(allow, "\n"))
	}
	if len(deny) > 0 {
		b.WriteString("\nForbidden operations:\n")
		b.WriteString(strings.Join(deny, "\n"))
	}
	b.WriteString("\n(Discovering a new target/port/host outside the constraints does not grant authorization: unless it falls within the allowed range above, record it as an out-of-scope fact and skip it — do not spawn intents or execute actions for it.)")
	return b.String()
}

// scopeBlock renders the pinned authorized scope. It repeats what the guard
// enforces so agents do not waste calls on targets that will be denied, and
// names the digest so reports can cite the reviewed revision.
func scopeBlock(ts *db.ExplorationStore) string {
	if ts == nil {
		return ""
	}
	source, digest, err := ts.TaskScope()
	if err != nil || source == "" {
		return ""
	}
	return "\n\n[Authorized scope (enforced before every network call; scope digest " + digest[:12] + "):\n" +
		source + "\n(traffic to a host outside `allow` or matched by `deny` is blocked by the platform, not by the target.)]"
}

// OpsecEnabled is wired by the server to the opsec_mode setting (default on).
var OpsecEnabled func() bool

func opsecOn() bool { return OpsecEnabled != nil && OpsecEnabled() }

// opsecBlock is the offensive-first doctrine. It is separate from the
// authorized scope: scope says where you may go, this says how loud to be on
// the way.
func opsecBlock() string {
	if !opsecOn() {
		return ""
	}
	return "\n\n[OPSEC doctrine (default until the goal says otherwise)]\n" +
		"- Passive before active: read what the graph and traffic already hold, then send the smallest probe that answers the question.\n" +
		"- Keep one identity: do not mix a browser UA with raw tool signatures in the same session; curl/wget already carry a rotated UA and Accept-Language.\n" +
		"- One request when one proves it. Batch only after a path is confirmed. Between heavier steps, let a jitter pass instead of firing back to back.\n" +
		"- Prefer paths a defender would not alert on: existing endpoints, documented APIs, normal methods, before fuzzing or spray.\n" +
		"- Stage anything you take under the work dir (loot/) with the command and timestamp in the fact, and note what was written vs. only read.\n" +
		"- Record the exact tool output a claim rests on. An unrecorded hit is a rumour.\n"
}
