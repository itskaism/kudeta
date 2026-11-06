// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Auth messages reach the Korean UI as toasts. requireAuth is checked through
// real HTTP bodies; the remaining messages are named constants checked
// directly, so the contract holds even without a database.

func TestRequireAuthMessagesLocalized(t *testing.T) {
	pinKorean(t)
	s := &Server{jwtKey: []byte(strings.Repeat("k", 32))}
	h := s.requireAuth(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	for name, c := range map[string]struct{ bearer, want string }{
		"missing token": {"", authErrUnauthorized},
		"invalid token": {"Bearer not-a-valid-token", authErrTokenInvalid},
	} {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/api/tasks", nil)
			if c.bearer != "" {
				r.Header.Set("Authorization", c.bearer)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("status = %d, want 401", rec.Code)
			}
			body := rec.Body.String()
			if !strings.Contains(body, c.want) {
				t.Errorf("body %q does not contain %q", body, c.want)
			}
			assertKoreanError(t, name, body)
		})
	}
}

func TestAuthErrorConstantsLocalized(t *testing.T) {
	for name, msg := range map[string]string{
		"authErrUnauthorized":          authErrUnauthorized,
		"authErrTokenInvalid":          authErrTokenInvalid,
		"authErrPasswordAlreadySet":    authErrPasswordAlreadySet,
		"authErrPasswordEmpty":         authErrPasswordEmpty,
		"authErrPasswordTooShort":      authErrPasswordTooShort,
		"authErrPasswordTooLong":       authErrPasswordTooLong,
		"authErrNewPasswordEmpty":      authErrNewPasswordEmpty,
		"authErrPasswordHash":          authErrPasswordHash,
		"authErrSaveFailedPrefix":      authErrSaveFailedPrefix,
		"authErrTokenGen":              authErrTokenGen,
		"authErrBadRequest":            authErrBadRequest,
		"authErrPasswordNotInit":       authErrPasswordNotInit,
		"authErrCurrentPasswordWrong":  authErrCurrentPasswordWrong,
		"authErrBadCredential":         authErrBadCredential,
		"authErrSetupTokenInvalid":     authErrSetupTokenInvalid,
		"authErrTooManyAttempts":       authErrTooManyAttempts,
		"authErrTOTPRequired":          authErrTOTPRequired,
		"authErrDataSourceUnavailable": authErrDataSourceUnavailable,
		"authErrForbidden":             authErrForbidden,
		"authErrTaskForbidden":         authErrTaskForbidden,
		"authErrLegacyTaskAdminOnly":   authErrLegacyTaskAdminOnly,
		"authErrTaskScopeRequired":     authErrTaskScopeRequired,
		"errOperatorNameInvalid":       errOperatorNameInvalid,
		"errOperatorRoleInvalid":       errOperatorRoleInvalid,
		"errOperatorExists":            errOperatorExists,
		"errOperatorNotFound":          errOperatorNotFound,
		"errOperatorLastAdmin":         errOperatorLastAdmin,
		"errOperatorSelfDelete":        errOperatorSelfDelete,
		"errOperatorPasswordEmpty":     errOperatorPasswordEmpty,
		"errAPITokenNameEmpty":         errAPITokenNameEmpty,
		"errAPITokenNameTooLong":       errAPITokenNameTooLong,
		"errAPITokenNotFound":          errAPITokenNotFound,
		"errAPITokenRoleTooHigh":       errAPITokenRoleTooHigh,
		"errAccountDisabled":           errAccountDisabled,
	} {
		assertKoreanError(t, name, msg)
	}
}
