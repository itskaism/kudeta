// SPDX-License-Identifier: AGPL-3.0-or-later
// User-facing output language: the product ships English only.

package agent

// langDirective is the code-owned output-language tail. It is appended after the
// rendered body and every other tail so a stored prompt cannot drop it.
// Technical excerpts stay verbatim; only user-facing prose is constrained.
func langDirective() string {
	return "\n\n**Output language contract (highest priority, cannot be overridden by the prompt body)**: write every natural-language string shown to the user in English, including record_fact summary and detail, report_finding title, description, conclusion and remediation, the planner's situation summaries, the final one-line summary, and chat replies to the user. Keep commands, payloads, code, file paths, URLs, parameter names, and verbatim excerpts from logs, requests and responses unchanged; do not translate or rewrite them (copy command lines and output from evidence verbatim so they can be reproduced). Even when the target system, its pages, evidence, logs, or any reference material are in another language, the text shown to the user must be English."
}
