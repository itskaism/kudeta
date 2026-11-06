// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import "testing"

// Side-question status and HTTP errors share the chat panel, so both the handler
// constants and the persisted status reasons must be Korean.
func TestSideQuestionAPIErrorsLocalized(t *testing.T) {
	for label, message := range map[string]string{
		"ctx_not_saved":       sideErrCtxNotSaved,
		"model_config":        sideErrModelConfigChanged,
		"service_unavailable": sideErrServiceUnavailable,
		"task_archived":       sideErrTaskArchived,
		"worker_deleted":      sideErrWorkerDeleted,
		"bad_question":        sideErrBadQuestion,
		"task_archiving":      sideErrTaskArchiving,
		"request_id_reused":   sideErrRequestIDReused,
		"no_snapshot":         sideErrNoSnapshot,
		"concurrency_limit":   sideErrConcurrencyLimit,
		"answer_stopped":      sideErrAnswerStopped,
		"answer_timeout":      sideErrAnswerTimeout,
	} {
		assertKoreanError(t, label, message)
	}
}
