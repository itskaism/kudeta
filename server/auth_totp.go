// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/itskaism/kudeta/db"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/bcrypt"
)

// TOTP second factor per operator. The legacy KUDETA account keeps its secret
// in settings (reset-password.sh and the setup screen preserve it); every other
// operator stores the seed and recovery hashes on their own row. A successful
// password check without a valid code returns 401 with `totp_required`, never
// a token: the second factor is not advisory.
const (
	settingTOTPSecret   = "auth.totp_secret"
	settingTOTPEnabled  = "auth.totp_enabled"
	settingTOTPRecovery = "auth.totp_recovery_hashes"
	totpIssuer          = "KUDETA"
)

func totpEnabled(pg settReader) (bool, error) {
	on, _, err := pg.GetSetting(settingTOTPEnabled)
	return on == "1" || on == "true", err
}

type settReader interface {
	GetSetting(key string) (string, bool, error)
	SetSetting(key, value string) error
}

// operatorTOTPEnabled reports whether the operator has a second factor.
func (s *Server) operatorTOTPEnabled(op *db.Operator) bool {
	if op == nil {
		return false
	}
	if op.Username == db.LegacyOperatorUsername {
		// Settings remain the legacy KUDETA source of truth.
		on, _ := totpEnabled(s.m.pg)
		return on
	}
	return op.TOTPSecret != ""
}

func (s *Server) setPendingTOTP(operatorID int64, secret string) {
	s.authMu.Lock()
	if s.totpPending == nil {
		s.totpPending = map[int64]string{}
	}
	s.totpPending[operatorID] = secret
	s.authMu.Unlock()
}

func (s *Server) pendingTOTP(operatorID int64) string {
	s.authMu.Lock()
	defer s.authMu.Unlock()
	return s.totpPending[operatorID]
}

func (s *Server) clearPendingTOTP(operatorID int64) {
	s.authMu.Lock()
	delete(s.totpPending, operatorID)
	s.authMu.Unlock()
}

func (s *Server) totpStatus(w http.ResponseWriter, r *http.Request) {
	op, ok := s.currentOperator(r)
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, authErrDataSourceUnavailable)
		return
	}
	writeJSON(w, 200, map[string]any{"enabled": s.operatorTOTPEnabled(op)})
}

// totpSetup generates a pending secret and returns the otpauth URL. The legacy
// KUDETA seed is stored immediately in settings; other operators keep it in
// memory until a first code verifies it, so a mis-scanned QR cannot lock the
// account out.
func (s *Server) totpSetup(w http.ResponseWriter, r *http.Request) {
	op, ok := s.currentOperator(r)
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, authErrDataSourceUnavailable)
		return
	}
	if s.operatorTOTPEnabled(op) {
		writeErr(w, 409, "Two-factor authentication is already on")
		return
	}
	key, err := totp.Generate(totp.GenerateOpts{Issuer: totpIssuer, AccountName: op.Username})
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	if op.Username == db.LegacyOperatorUsername {
		if err := s.m.pg.SetSetting(settingTOTPSecret, key.Secret()); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	} else {
		s.setPendingTOTP(op.ID, key.Secret())
	}
	writeJSON(w, 200, map[string]any{"otpauth_url": key.URL(), "secret": key.Secret()})
}

func validTOTP(secret, code string) bool {
	code = strings.TrimSpace(code)
	if secret == "" || len(code) != 6 {
		return false
	}
	// One step of skew either side absorbs clock drift at the cost of a 90 s window.
	ok, err := totp.ValidateCustom(code, secret, time.Now().UTC(), totp.ValidateOpts{
		Period: 30, Skew: 1, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1,
	})
	return err == nil && ok
}

func (s *Server) totpEnable(w http.ResponseWriter, r *http.Request) {
	op, ok := s.currentOperator(r)
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, authErrDataSourceUnavailable)
		return
	}
	var req struct {
		Code string `json:"code"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, authErrBadRequest)
		return
	}
	secret := s.pendingTOTP(op.ID)
	if op.Username == db.LegacyOperatorUsername {
		secret, _, _ = s.m.pg.GetSetting(settingTOTPSecret)
	}
	if secret == "" {
		writeErr(w, 400, "Start two-factor setup first")
		return
	}
	if !validTOTP(secret, req.Code) {
		writeErr(w, 400, "The authentication code is incorrect")
		return
	}
	codes, err := newRecoveryCodes(8)
	if err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	hashes := make([]string, len(codes))
	for i, c := range codes {
		hashes[i] = hashRecovery(c)
	}
	joined := strings.Join(hashes, ",")
	if op.Username == db.LegacyOperatorUsername {
		if err := s.m.pg.SetSetting(settingTOTPRecovery, joined); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
		if err := s.m.pg.SetSetting(settingTOTPEnabled, "1"); err != nil {
			writeErr(w, 500, err.Error())
			return
		}
	}
	if err := s.m.pg.SetOperatorTOTP(op.ID, secret, joined); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.clearPendingTOTP(op.ID)
	writeJSON(w, 200, map[string]any{"enabled": true, "recovery_codes": codes})
}

// totpDisable needs the password again: a stolen token alone must not be able to
// remove the factor.
func (s *Server) totpDisable(w http.ResponseWriter, r *http.Request) {
	op, ok := s.currentOperator(r)
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, authErrDataSourceUnavailable)
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, 400, authErrBadRequest)
		return
	}
	hash := s.operatorLoginHash(op)
	if hash == "" || bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) != nil {
		writeErr(w, 401, authErrBadCredential)
		return
	}
	if op.Username == db.LegacyOperatorUsername {
		for _, k := range []string{settingTOTPEnabled, settingTOTPSecret, settingTOTPRecovery} {
			if err := s.m.pg.SetSetting(k, ""); err != nil {
				writeErr(w, 500, err.Error())
				return
			}
		}
	}
	if err := s.m.pg.SetOperatorTOTP(op.ID, "", ""); err != nil {
		writeErr(w, 500, err.Error())
		return
	}
	s.clearPendingTOTP(op.ID)
	writeJSON(w, 200, map[string]any{"enabled": false})
}

// checkSecondFactor verifies a TOTP code or consumes a recovery code.
func (s *Server) checkSecondFactor(op *db.Operator, code string) (bool, error) {
	secret, recovery := "", ""
	if op != nil {
		secret, recovery = op.TOTPSecret, op.TOTPRecovery
	}
	if op != nil && op.Username == db.LegacyOperatorUsername {
		on, err := totpEnabled(s.m.pg)
		if err != nil {
			return false, err
		}
		if !on {
			return true, nil
		}
		secret, _, err = s.m.pg.GetSetting(settingTOTPSecret)
		if err != nil {
			return false, err
		}
		recovery, _, err = s.m.pg.GetSetting(settingTOTPRecovery)
		if err != nil {
			return false, err
		}
	}
	if secret == "" {
		return true, nil
	}
	code = strings.TrimSpace(code)
	if validTOTP(secret, code) {
		return true, nil
	}
	if recovery == "" {
		return false, nil
	}
	want := hashRecovery(strings.ToUpper(code))
	parts := strings.Split(recovery, ",")
	for i, h := range parts {
		if h == want {
			// Consume: one code, one login.
			rest := append(parts[:i:i], parts[i+1:]...)
			joined := strings.Join(rest, ",")
			if op.Username == db.LegacyOperatorUsername {
				_ = s.m.pg.SetSetting(settingTOTPRecovery, joined)
			}
			_ = s.m.pg.SetOperatorTOTP(op.ID, secret, joined)
			return true, nil
		}
	}
	return false, nil
}

func hashRecovery(code string) string {
	sum := sha256.Sum256([]byte("kudeta-recovery:" + strings.ToUpper(strings.TrimSpace(code))))
	return hex.EncodeToString(sum[:])
}

func newRecoveryCodes(n int) ([]string, error) {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	out := make([]string, n)
	for i := range out {
		var b strings.Builder
		for j := range 10 {
			if j == 5 {
				b.WriteByte('-')
			}
			k, err := rand.Int(rand.Reader, big.NewInt(int64(len(alphabet))))
			if err != nil {
				return nil, err
			}
			b.WriteByte(alphabet[k.Int64()])
		}
		out[i] = b.String()
	}
	return out, nil
}

// hmacEqual is timing-safe equality for short ASCII values.
func hmacEqual(a, b string) bool { return hmac.Equal([]byte(a), []byte(b)) }
