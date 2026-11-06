// SPDX-License-Identifier: AGPL-3.0-or-later
// Goal ambiguity gate: a task must name a concrete target before it can spend tokens.

package server

import (
	"errors"
	"regexp"
	"strings"
)

// The gate exists because a benchmark task once named no target, passed creation,
// and every worker was dispatched against an unrelated asset. Target-less analysis
// can opt out with the literal [targetless] marker.
var (
	goalMinLen = 80

	goalTargetlessRE = regexp.MustCompile(`\[targetless\]`)
	goalURLRE        = regexp.MustCompile(`(?i)\bhttps?://\S+`)
	goalDomainRE     = regexp.MustCompile(`(?i)\b[a-z0-9][a-z0-9-]{1,61}\.[a-z]{2,}(:[0-9]+)?(/\S*)?\b`)
	goalIPv4RE       = regexp.MustCompile(`\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}(:\d+)?\b`)
	goalLocalhostRE  = regexp.MustCompile(`(?i)\blocalhost:[0-9]+\b`)
	goalPathRE       = regexp.MustCompile(`(?i)(^|\s)/[a-z0-9_-]+(/[a-z0-9_.-]+)+`)
)

// goalGateCheck runs the checks in order: explicit opt-out, minimum length, and
// at least one target form (URL, domain, IPv4, localhost:port or absolute path).
func goalGateCheck(goal string) error {
	text := strings.TrimSpace(goal)
	if goalTargetlessRE.MatchString(text) {
		return nil
	}
	if len(text) < goalMinLen {
		return errors.New("목표가 테스트 가능한 목적을 담기에는 너무 짧습니다(최소 80자): 대상과 성공 기준을 적으세요. 진짜 대상 없는 분석 작업에만 [targetless] 표시를 붙이세요")
	}
	if goalURLRE.MatchString(text) || goalDomainRE.MatchString(text) ||
		goalIPv4RE.MatchString(text) || goalLocalhostRE.MatchString(text) || goalPathRE.MatchString(text) {
		return nil
	}
	return errors.New("goal names no target: include the URL/host/IP/path under test (or the literal marker [targetless] for target-less analysis tasks) so workers cannot be dispatched against an unrelated asset")
}
