// SPDX-License-Identifier: AGPL-3.0-or-later
// Operator authentication: password policy, JWT issue/verify, first-run setup,
// the failed-attempt limiter and the role-aware requireAuth gate. Behavior is
// pinned by docs/cleanroom/server-auth.md.

package server

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/golang-jwt/jwt/v5"
	"github.com/itskaism/kudeta/db"
	"golang.org/x/crypto/bcrypt"
)

const (
	jwtKeyFilename = "jwt.key"
	// authPassKey is the settings row holding the admin bcrypt hash.
	authPassKey = "auth.password_hash"
	jwtTTL      = 7 * 24 * time.Hour
	keyChars    = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

	// setupTokenEnv pins the first-run token; without it a random token is
	// printed to the console and reaches the client only by an operator copy.
	setupTokenEnv = "KUDETA_SETUP_TOKEN"
	// adminPasswordEnv initialises the password at startup, but only while the
	// database still has none.
	adminPasswordEnv = "KUDETA_ADMIN_PASSWORD"
	// minPasswordLen mirrors the setup screen; maxPasswordBytes is bcrypt's
	// hard input limit, rejected here so it never surfaces as a 500.
	minPasswordLen   = 8
	maxPasswordBytes = 72
	setupTokenLen    = 32

	authFreeFailures    = 5
	authFailureWindow   = 10 * time.Minute
	authCooldownBase    = 30 * time.Second
	authCooldownMax     = 10 * time.Minute
	authLimiterMaxItems = 10000
)

// User-facing auth messages. The screens toast them verbatim, so they are
// Korean and pinned as constants: the catalog test parses this block and
// requires an entry per value. token stays untranslated as a technical term.
const (
	authErrUnauthorized         = "인증이 필요합니다"
	authErrTokenInvalid         = "token 이 유효하지 않거나 만료되었습니다"
	authErrPasswordAlreadySet   = "비밀번호가 이미 설정되어 있습니다"
	authErrPasswordEmpty        = "비밀번호를 입력해 주세요"
	authErrPasswordTooShort     = "비밀번호는 최소 8자 이상이어야 합니다"
	authErrPasswordTooLong      = "비밀번호는 72바이트를 넘을 수 없습니다"
	authErrNewPasswordEmpty     = "새 비밀번호를 입력해 주세요"
	authErrPasswordHash         = "비밀번호 암호화에 실패했습니다"
	authErrSaveFailedPrefix     = "저장에 실패했습니다: "
	authErrTokenGen             = "token 생성에 실패했습니다"
	authErrBadRequest           = "요청 형식이 올바르지 않습니다"
	authErrPasswordNotInit      = "비밀번호가 초기화되지 않았습니다. 먼저 비밀번호를 설정해 주세요"
	authErrCurrentPasswordWrong = "현재 비밀번호가 올바르지 않습니다"
	authErrBadCredential        = "사용자 이름 또는 비밀번호가 올바르지 않습니다"
	authErrSetupTokenInvalid    = "설정 토큰이 올바르지 않습니다. 서버 콘솔 로그의 [auth] 줄에 출력된 설정 토큰을 입력해 주세요"
	authErrTooManyAttempts      = "실패한 시도가 너무 많습니다. 잠시 후 다시 시도해 주세요"
	authErrTOTPRequired         = "2단계 인증 코드를 입력해 주세요"
	// A failed read must not be answered as "not initialized": the screens
	// would route a user into /setup, whose submit path can overwrite the
	// existing admin password.
	authErrDataSourceUnavailable = "데이터 소스를 일시적으로 사용할 수 없습니다. 잠시 후 다시 시도해 주세요"
	authErrForbidden             = "이 작업에는 관리자 권한이 필요합니다"
	authErrTaskForbidden         = "다른 사용자의 작업입니다"
	authErrLegacyTaskAdminOnly   = "소유자가 없는 기존 작업은 관리자만 사용할 수 있습니다"
	authErrTaskScopeRequired     = "먼저 사용할 작업을 선택해 주세요"
)

// validatePassword returns "" when the password passes, else the message.
// Runes bound the minimum so multibyte characters count as characters; bytes
// bound the maximum because bcrypt refuses input above 72.
func validatePassword(pw string) string {
	if utf8.RuneCountInString(pw) < minPasswordLen {
		return authErrPasswordTooShort
	}
	if len(pw) > maxPasswordBytes {
		return authErrPasswordTooLong
	}
	return ""
}

// randomToken returns n crypto-random characters from keyChars.
func randomToken(n int) (string, error) {
	out := make([]byte, n)
	limit := big.NewInt(int64(len(keyChars)))
	for i := range out {
		v, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return "", err
		}
		out[i] = keyChars[v.Int64()]
	}
	return string(out), nil
}

// loadOrCreateJWTKey returns the HS256 signing key from keyDir/jwt.key.
// keyDir is the base dir, deliberately outside the workspace the file manager
// can browse. A key still at the legacy dataDir/jwt.key is moved out of the
// browsable tree exactly once, preserving sessions. A missing or too-short
// file is replaced by 32 fresh random characters.
func loadOrCreateJWTKey(keyDir, dataDir string) ([]byte, error) {
	path := filepath.Join(keyDir, jwtKeyFilename)
	if legacy := filepath.Join(dataDir, jwtKeyFilename); legacy != path {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			if old, rerr := os.ReadFile(legacy); rerr == nil {
				if werr := os.WriteFile(path, old, 0o600); werr == nil {
					_ = os.Remove(legacy)
					log.Printf(logT("[auth] JWT 키를 %s 에서 %s 로 이전(탐색 가능한 워크스페이스 밖으로 이동)"), legacy, path)
				}
			}
		}
	}
	if raw, err := os.ReadFile(path); err == nil {
		if key := strings.TrimSpace(string(raw)); len(key) >= 32 {
			return []byte(key), nil
		}
	}
	key, err := randomToken(32)
	if err != nil {
		return nil, fmt.Errorf("generate jwt key: %w", err)
	}
	if err := os.WriteFile(path, []byte(key), 0o600); err != nil {
		return nil, fmt.Errorf("write jwt key: %w", err)
	}
	log.Printf(logT("[auth] 새 JWT 키를 %s 에 기록"), path)
	return []byte(key), nil
}

// appClaims carries the operator identity, its role for the client shell and
// the User-Agent fingerprint beside the registered claims. A token is only
// usable from the agent it was issued to when bound, so a copied cookie is not
// a portable session.
type appClaims struct {
	UA   string `json:"ua,omitempty"`
	Role string `json:"role,omitempty"`
	jwt.RegisteredClaims
}

func uaFingerprint(ua string) string {
	if ua == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("kudeta-ua:" + ua))
	return hex.EncodeToString(sum[:8])
}

// signJWT issues an HS256 token for the legacy KUDETA admin. Passing a UA binds
// it to that fingerprint; callers that pass none get an unbound token.
func signJWT(key []byte, ua ...string) (string, error) {
	return signOperatorJWT(key, db.LegacyOperatorUsername, db.RoleAdmin, ua...)
}

// signOperatorJWT issues a token carrying the operator subject and role.
func signOperatorJWT(key []byte, username, role string, ua ...string) (string, error) {
	now := time.Now()
	claims := appClaims{
		Role: role,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   username,
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(jwtTTL)),
		},
	}
	if len(ua) > 0 {
		claims.UA = uaFingerprint(ua[0])
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(key)
}

// parseJWTClaims decodes the claims without verifying, so the operator row can
// supply the per-account signing key before verification.
func parseJWTClaims(tokenStr string) (*appClaims, error) {
	claims := &appClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(tokenStr, claims); err != nil {
		return nil, err
	}
	return claims, nil
}

// verifyJWT accepts a well-formed, unexpired HS256 token. A bound token must
// match the supplied UA; an unbound one (empty claim) verifies regardless.
func verifyJWT(tokenStr string, key []byte, ua ...string) bool {
	var claims appClaims
	tok, err := jwt.ParseWithClaims(tokenStr, &claims, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, fmt.Errorf("unexpected signing method")
		}
		return key, nil
	})
	if err != nil || !tok.Valid {
		return false
	}
	return len(ua) == 0 || claims.UA == "" || claims.UA == uaFingerprint(ua[0])
}

// signingKey binds tokens to the stored password hash: HMAC over the file key
// with the hash as message. Changing the password — through any path, even a
// direct database edit — therefore invalidates every earlier token. With no
// hash the raw file key is used (DB-less tests).
func (s *Server) signingKey(hash string) []byte {
	if hash == "" {
		return s.jwtKey
	}
	mac := hmac.New(sha256.New, s.jwtKey)
	mac.Write([]byte(hash))
	return mac.Sum(nil)
}

// readPassHash reads the stored hash. A store error is returned as such: ""
// alone cannot distinguish "unset" from "unreadable" for the caller.
func (s *Server) readPassHash() (string, error) {
	if s.m == nil || s.m.pg == nil {
		return "", nil
	}
	hash, _, err := s.m.pg.GetSetting(authPassKey)
	if err != nil {
		return "", err
	}
	return hash, nil
}

// passHashCacheTTL bounds how long verification trusts the in-memory hash.
// Within it, an out-of-process reset (reset-password.sh) still takes effect
// after the window without a restart, while normal traffic does at most one
// settings read per window.
var passHashCacheTTL = 2 * time.Second

func (s *Server) setPassHash(hash string) {
	s.authMu.Lock()
	s.passHash, s.passHashLoaded, s.passHashAt = hash, true, time.Now()
	s.authMu.Unlock()
}

// reloadPassHash refreshes the cache from the store. On a read error the old
// cache survives, so a database blip cannot masquerade as "no password".
func (s *Server) reloadPassHash() (string, error) {
	hash, err := s.readPassHash()
	if err != nil {
		return "", err
	}
	s.setPassHash(hash)
	return hash, nil
}

func (s *Server) cachedPassHash() (string, error) {
	s.authMu.Lock()
	fresh := s.passHashLoaded && time.Since(s.passHashAt) < passHashCacheTTL
	hash := s.passHash
	s.authMu.Unlock()
	if fresh {
		return hash, nil
	}
	return s.reloadPassHash()
}

// verifyToken checks tok against the current password-bound key. One failed
// check re-reads the hash and retries when it changed, which is how an
// out-of-process reset revokes sessions inside a running process.
func (s *Server) verifyToken(tok string, ua ...string) bool {
	if tok == "" {
		return false
	}
	hash, err := s.cachedPassHash()
	if err != nil {
		return false
	}
	if verifyJWT(tok, s.signingKey(hash), ua...) {
		return true
	}
	fresh, err := s.reloadPassHash()
	return err == nil && verifyJWT(tok, s.signingKey(fresh), ua...)
}

// bootstrapAuth prepares the first-run state: cache the stored hash, claim an
// empty database from KUDETA_ADMIN_PASSWORD, or print a setup token. A read
// failure means "unknown", so nothing is claimed and no token is issued here.
func (s *Server) bootstrapAuth() {
	if s.m == nil || s.m.pg == nil {
		return
	}
	hash, err := s.reloadPassHash()
	if err != nil {
		log.Printf(logT("[auth] 비밀번호 상태를 읽지 못해 첫 실행 초기화를 건너뜁니다: %v"), err)
		return
	}
	if hash != "" {
		if _, err := s.m.pg.EnsureLegacyOperator(hash); err != nil {
			log.Printf(logT("[auth] KUDETA 운영자 계정을 준비하지 못했습니다: %v"), err)
		}
		return
	}
	if pw := os.Getenv(adminPasswordEnv); pw != "" {
		if utf8.RuneCountInString(pw) < minPasswordLen {
			log.Printf(logT("[auth] %s 가 %d자 미만이라 무시합니다. 설정 토큰 방식으로 초기화하세요"), adminPasswordEnv, minPasswordLen)
		} else if len(pw) > maxPasswordBytes {
			log.Printf(logT("[auth] %s 가 %d바이트를 넘어 무시합니다. 설정 토큰 방식으로 초기화하세요"), adminPasswordEnv, maxPasswordBytes)
		} else if hashed, herr := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost); herr != nil {
			log.Printf(logT("[auth] %s 해시 생성 실패: %v"), adminPasswordEnv, herr)
		} else if inserted, ierr := s.m.pg.InsertSettingIfAbsent(authPassKey, string(hashed)); ierr != nil {
			// Insert-if-absent, not upsert: a second instance with another env
			// value must not overwrite the password the first one stored.
			log.Printf(logT("[auth] %s 저장 실패: %v"), adminPasswordEnv, ierr)
		} else if !inserted {
			hash, _ := s.reloadPassHash()
			_, _ = s.m.pg.EnsureLegacyOperator(hash)
			return
		} else {
			s.setPassHash(string(hashed))
			_, _ = s.m.pg.EnsureLegacyOperator(string(hashed))
			log.Printf(logT("[auth] 환경 변수 %s 로 관리자 비밀번호를 초기화했습니다(사용자 이름 KUDETA)"), adminPasswordEnv)
			return
		}
	}
	s.currentSetupToken()
}

// currentSetupToken returns the token required by /api/auth/init, generating
// and printing it once. KUDETA_SETUP_TOKEN pins it and stays out of the log.
func (s *Server) currentSetupToken() string {
	s.authMu.Lock()
	defer s.authMu.Unlock()
	if s.setupToken != "" {
		return s.setupToken
	}
	if pinned := strings.TrimSpace(os.Getenv(setupTokenEnv)); pinned != "" {
		s.setupToken = pinned
		log.Printf(logT("[auth] 관리자 비밀번호가 아직 설정되지 않았습니다. 설정 토큰은 환경 변수 %s 값입니다(로그에 출력하지 않음)"), setupTokenEnv)
		return pinned
	}
	tok, err := randomToken(setupTokenLen)
	if err != nil {
		log.Printf(logT("[auth] 설정 토큰 생성 실패: %v"), err)
		return ""
	}
	s.setupToken = tok
	log.Printf(logT("[auth] 관리자 비밀번호가 아직 설정되지 않았습니다. 설정 토큰: %s"), tok)
	log.Print(logT("[auth] 첫 화면(/setup)의 \"설정 토큰\" 칸에 위 값을 입력하거나 POST /api/auth/init 본문의 setup_token 으로 보내십시오. 이 토큰은 네트워크로 전달되지 않으며 이 콘솔 로그에서만 확인할 수 있습니다"))
	return tok
}

// checkSetupToken compares in constant time after trimming; a generation
// failure (empty expected value) never matches.
func (s *Server) checkSetupToken(given string) bool {
	want := s.currentSetupToken()
	given = strings.TrimSpace(given)
	return want != "" && subtle.ConstantTimeCompare([]byte(want), []byte(given)) == 1
}

func (s *Server) clearSetupToken() {
	s.authMu.Lock()
	s.setupToken = ""
	s.authMu.Unlock()
}

// limiter lazily creates the per-client failure limiter shared by login,
// init and password change.
func (s *Server) limiter() *authLimiter {
	s.authMu.Lock()
	defer s.authMu.Unlock()
	if s.loginLimiter == nil {
		s.loginLimiter = newAuthLimiter()
	}
	return s.loginLimiter
}

// authLimiter throttles failures per client: the first authFreeFailures are
// free, then every further failure doubles the cooldown up to the cap and the
// client gets 429 until it elapses. A success clears the record.
type authLimiter struct {
	mu      sync.Mutex
	now     func() time.Time
	clients map[string]*authAttempts
}

type authAttempts struct {
	fails int
	last  time.Time
	until time.Time
}

func newAuthLimiter() *authLimiter {
	return &authLimiter{now: time.Now, clients: map[string]*authAttempts{}}
}

// allow reports whether the client is outside a cooldown right now. A record
// older than the failure window is forgotten.
func (l *authLimiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.clients[key]
	if a == nil {
		return true
	}
	now := l.now()
	if now.Sub(a.last) > authFailureWindow {
		delete(l.clients, key)
		return true
	}
	return !now.Before(a.until)
}

// fail records one failure. Past the free allowance it sets a cooldown that
// doubles with each further failure and clamps at the cap.
func (l *authLimiter) fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	a := l.clients[key]
	if a == nil || now.Sub(a.last) > authFailureWindow {
		if len(l.clients) >= authLimiterMaxItems {
			l.clients = map[string]*authAttempts{}
		}
		a = &authAttempts{}
		l.clients[key] = a
	}
	a.fails++
	a.last = now
	if extra := a.fails - authFreeFailures; extra >= 0 {
		wait := authCooldownBase << uint(extra)
		if wait > authCooldownMax || wait <= 0 {
			wait = authCooldownMax
		}
		a.until = now.Add(wait)
	}
}

func (l *authLimiter) reset(key string) {
	l.mu.Lock()
	delete(l.clients, key)
	l.mu.Unlock()
}

// clientKey is the TCP peer host only: X-Forwarded-For is client-controlled
// and must not be able to dodge the limiter. clientLogID still surfaces it for
// an operator behind a reverse proxy.
func clientKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func clientLogID(r *http.Request) string {
	xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For"))
	if xff == "" {
		return r.RemoteAddr
	}
	return r.RemoteAddr + " (X-Forwarded-For: " + xff + ")"
}

// isLoopbackAddr reports whether the listen address accepts only local peers.
func isLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	if host == "localhost" {
		return true
	}
	if host == "" {
		return false
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// WarnIfExposed warns when the password is unset while the socket is not
// loopback-only: the setup token still guards init, but the port should not be
// reachable before setup is done.
func (s *Server) WarnIfExposed(addr string) {
	if s.m == nil || s.m.pg == nil || isLoopbackAddr(addr) {
		return
	}
	if hash, err := s.cachedPassHash(); err != nil || hash != "" {
		return
	}
	log.Printf(logT("[auth] 경고: 관리자 비밀번호가 아직 설정되지 않았는데 서버가 %q 에 바인딩되어 다른 호스트에서도 접속할 수 있습니다. 설정 토큰 없이는 초기화할 수 없지만, 초기 설정을 마칠 때까지 이 포트를 외부 네트워크에 노출하지 마십시오(기본값 127.0.0.1:8787)"), addr)
}

// extractToken reads a bearer header, the kudeta_token cookie, or ?token=
// (the last for SSE).
func extractToken(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimPrefix(h, "Bearer ")
	}
	if c, err := r.Cookie("kudeta_token"); err == nil && c.Value != "" {
		return c.Value
	}
	return r.URL.Query().Get("token")
}

// publicAuthPath lists the routes the gate leaves open. The auth handlers
// validate their own tokens.
func publicAuthPath(p string) bool {
	switch p {
	case "/api/health", "/api/auth/status", "/api/auth/init", "/api/auth/login",
		"/api/auth/change-password":
		return true
	}
	return strings.HasPrefix(p, "/api/auth/totp/")
}

// requireAuth resolves the caller to an operator, enforces the admin-only route
// groups and then the task-ownership scope. The identity is attached to the
// request for attribution.
func (s *Server) requireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if publicAuthPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		identity, status, message := s.authenticate(r)
		if identity == nil {
			writeErr(w, status, message)
			return
		}
		if identity.Role != db.RoleAdmin {
			if adminOnlyRequest(r) {
				writeErr(w, http.StatusForbidden, authErrForbidden)
				return
			}
			// Task isolation runs last, before dispatch: operators reach only
			// their own tasks, the data behind them and the surfaces that can be
			// pinned to one of them.
			if !s.authorizeTaskRequest(w, r, identity) {
				return
			}
		}
		next.ServeHTTP(w, withOperator(r, identity))
	})
}

// GET /api/auth/status reports whether a password exists and whether the
// setup screen must ask for the console token. A read failure is a 503, never
// initialized:false.
func (s *Server) authStatus(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	hash, _, err := pg.GetSetting(authPassKey)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, authErrDataSourceUnavailable)
		return
	}
	s.setPassHash(hash)
	if hash == "" {
		s.currentSetupToken()
	}
	writeJSON(w, http.StatusOK, map[string]any{"initialized": hash != "", "setup_token_required": hash == ""})
}

// POST /api/auth/init sets the first password. The route is unauthenticated,
// so the console setup token proves the caller can see the server. The check
// and the write are serialised; the primary key still makes "first only" hold
// when a read was stale.
func (s *Server) authInit(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	key := clientKey(r)
	if !s.limiter().allow(key) {
		writeErr(w, http.StatusTooManyRequests, authErrTooManyAttempts)
		return
	}
	var req struct {
		Password   string `json:"password"`
		SetupToken string `json:"setup_token"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, authErrBadRequest)
		return
	}
	s.initMu.Lock()
	defer s.initMu.Unlock()
	existing, _, err := pg.GetSetting(authPassKey)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, authErrDataSourceUnavailable)
		return
	}
	s.setPassHash(existing)
	if existing != "" {
		writeErr(w, http.StatusForbidden, authErrPasswordAlreadySet)
		return
	}
	if !s.checkSetupToken(req.SetupToken) {
		s.limiter().fail(key)
		log.Printf(logT("[auth] 초기 설정 거부: 설정 토큰 불일치 (client=%s)"), clientLogID(r))
		writeErr(w, http.StatusForbidden, authErrSetupTokenInvalid)
		return
	}
	if req.Password == "" {
		writeErr(w, http.StatusBadRequest, authErrPasswordEmpty)
		return
	}
	if msg := validatePassword(req.Password); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, authErrPasswordHash)
		return
	}
	inserted, err := pg.InsertSettingIfAbsent(authPassKey, string(hash))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, trMsg(authErrSaveFailedPrefix)+err.Error())
		return
	}
	if !inserted {
		writeErr(w, http.StatusForbidden, authErrPasswordAlreadySet)
		return
	}
	_, _ = pg.EnsureLegacyOperator(string(hash))
	s.setPassHash(string(hash))
	s.clearSetupToken()
	s.limiter().reset(key)
	tok, err := signOperatorJWT(s.signingKey(string(hash)), db.LegacyOperatorUsername, db.RoleAdmin)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, authErrTokenGen)
		return
	}
	log.Printf(logT("[auth] 관리자 비밀번호를 초기화했습니다 (client=%s)"), clientLogID(r))
	writeJSON(w, http.StatusOK, map[string]any{"token": tok})
}

// POST /api/auth/change-password needs a valid token and the current
// password. The response carries a fresh token because the hash-bound key
// kills every token issued before the write, including the caller's.
func (s *Server) authChangePassword(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	identity := s.optionalIdentity(r)
	if identity == nil {
		writeErr(w, http.StatusUnauthorized, authErrUnauthorized)
		return
	}
	op := identity.Operator
	key := clientKey(r)
	if !s.limiter().allow(key) {
		writeErr(w, http.StatusTooManyRequests, authErrTooManyAttempts)
		return
	}
	var req struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, authErrBadRequest)
		return
	}
	if req.NewPassword == "" {
		writeErr(w, http.StatusBadRequest, authErrNewPasswordEmpty)
		return
	}
	if msg := validatePassword(req.NewPassword); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	hash := s.operatorLoginHash(&op)
	if hash == "" {
		writeErr(w, http.StatusForbidden, authErrPasswordNotInit)
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.OldPassword)); err != nil {
		s.limiter().fail(key)
		log.Printf(logT("[auth] 비밀번호 변경 거부: 현재 비밀번호 불일치 (client=%s)"), clientLogID(r))
		writeErr(w, http.StatusUnauthorized, authErrCurrentPasswordWrong)
		return
	}
	newHash, err := bcrypt.GenerateFromPassword([]byte(req.NewPassword), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, authErrPasswordHash)
		return
	}
	if err := pg.SetOperatorPassword(op.ID, string(newHash)); err != nil {
		writeErr(w, http.StatusInternalServerError, trMsg(authErrSaveFailedPrefix)+err.Error())
		return
	}
	if op.Username == db.LegacyOperatorUsername {
		if err := pg.SetSetting(authPassKey, string(newHash)); err != nil {
			writeErr(w, http.StatusInternalServerError, trMsg(authErrSaveFailedPrefix)+err.Error())
			return
		}
		s.setPassHash(string(newHash))
	}
	s.limiter().reset(key)
	tok, err := signOperatorJWT(s.signingKey(string(newHash)), op.Username, op.Role)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, authErrTokenGen)
		return
	}
	log.Printf(logT("[auth] 관리자 비밀번호를 변경했습니다. 기존 세션은 모두 무효화됩니다 (client=%s)"), clientLogID(r))
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "token": tok})
}

// POST /api/auth/login resolves an operator and issues a token bound to the
// request User-Agent. bcrypt always runs, so a wrong user name costs the same
// as a wrong password.
func (s *Server) authLogin(w http.ResponseWriter, r *http.Request) {
	pg := s.pg(w)
	if pg == nil {
		return
	}
	key := clientKey(r)
	if !s.limiter().allow(key) {
		writeErr(w, http.StatusTooManyRequests, authErrTooManyAttempts)
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		TOTP     string `json:"totp"`
	}
	if err := decode(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, authErrBadRequest)
		return
	}
	username := strings.TrimSpace(req.Username)
	op, err := pg.GetOperatorByUsername(username)
	if errors.Is(err, db.ErrOperatorNotFound) && username == db.LegacyOperatorUsername {
		hash, _, _ := pg.GetSetting(authPassKey)
		op, err = pg.EnsureLegacyOperator(hash)
	}
	if err != nil && !errors.Is(err, db.ErrOperatorNotFound) {
		writeErr(w, http.StatusServiceUnavailable, authErrDataSourceUnavailable)
		return
	}
	hash := ""
	if op != nil {
		hash = s.operatorLoginHash(op)
	}
	if hash == "" {
		// Keep the response comparable for unknown names: bcrypt over a fixed
		// hash still costs one comparison.
		if errors.Is(err, db.ErrOperatorNotFound) || op == nil {
			_ = bcrypt.CompareHashAndPassword([]byte(dummyPasswordHash), []byte(req.Password))
			s.limiter().fail(key)
			log.Printf(logT("[auth] 로그인 실패: 알 수 없는 사용자 이름 %q (client=%s)"), username, clientLogID(r))
			writeErr(w, http.StatusUnauthorized, authErrBadCredential)
			return
		}
		writeErr(w, http.StatusForbidden, authErrPasswordNotInit)
		return
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) != nil {
		s.limiter().fail(key)
		log.Printf(logT("[auth] 로그인 실패 (client=%s)"), clientLogID(r))
		writeErr(w, http.StatusUnauthorized, authErrBadCredential)
		return
	}
	if op.Disabled {
		s.limiter().fail(key)
		log.Printf(logT("[auth] 로그인 거부: 비활성화된 계정 %q (client=%s)"), op.Username, clientLogID(r))
		writeErr(w, http.StatusUnauthorized, errAccountDisabled)
		return
	}
	second, err := s.checkSecondFactor(op, req.TOTP)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, authErrDataSourceUnavailable)
		return
	}
	if !second {
		// The password was right; count the missing second factor so codes
		// cannot be guessed indefinitely.
		s.limiter().fail(key)
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": authErrTOTPRequired, "totp_required": true})
		return
	}
	if op.Username == db.LegacyOperatorUsername {
		s.setPassHash(hash)
	}
	s.limiter().reset(key)
	tok, err := signOperatorJWT(s.signingKey(hash), op.Username, op.Role, r.UserAgent())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, authErrTokenGen)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": tok})
}

// dummyPasswordHash is a valid bcrypt digest used for unknown user names so the
// comparison cost matches a real account.
const dummyPasswordHash = "$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy"
