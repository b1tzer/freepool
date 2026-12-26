// Username/password login (v0.14.0).
//
// One login identity, stored in the encrypted settings store (see
// settings.go: auth.username / auth.password_hash, the hash bcrypt
// and AES-GCM-encrypted at rest like the OAuth secrets). Sessions
// are random server-side tokens (32 bytes, hex) kept in an
// in-memory map with a 30-day expiry — a restart logs password
// sessions out, the same trade-off as the in-memory upload state
// elsewhere; the API token and OAuth cookies are unaffected.
//
// Bootstrap (user-approved): until a password is set (no
// auth.password_hash in settings), the credentials are username
// "admin" (or the stored username, if changed) and password = the
// API token value. Once the password is changed, the stored bcrypt
// hash takes over and the token-as-password stops working; the API
// token still works as a Bearer token for API calls. Login checks
// the stored hash first when present, else the bootstrap rule.
//
// Password change invalidates every password session (including
// the caller's own — the client must log in again); a username
// change does not (sessions carry the username they were issued
// for, and requireAuth only checks the token's validity).
//
// Login attempts are rate-limited in memory: 5 failed attempts for
// one IP or one username within 10 minutes locks that IP/username
// out for 5 minutes (further attempts get 429). A successful login
// clears the failures for that IP and username.

package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

const (
	passwordSessionDuration = 30 * 24 * time.Hour
	minPasswordLength       = 8
	loginMaxFailures        = 5
	loginFailWindow         = 10 * time.Minute
	loginLockout            = 5 * time.Minute
)

// --- password sessions ---

type passwordSession struct {
	username  string
	expiresAt time.Time
}

var passwordSessions struct {
	sync.Mutex
	byToken map[string]passwordSession
}

func init() { passwordSessions.byToken = map[string]passwordSession{} }

// issuePasswordSession mints a random session token (32 bytes,
// hex-encoded) valid for 30 days.
func issuePasswordSession(username string) (string, time.Time) {
	b := make([]byte, 32)
	rand.Read(b)
	tok := hex.EncodeToString(b)
	exp := time.Now().Add(passwordSessionDuration)
	passwordSessions.Lock()
	passwordSessions.byToken[tok] = passwordSession{username: username, expiresAt: exp}
	passwordSessions.Unlock()
	return tok, exp
}

// validatePasswordSession returns the username for a live session
// token. Expired tokens are dropped on sight (lazy expiry).
func validatePasswordSession(tok string) (string, bool) {
	passwordSessions.Lock()
	defer passwordSessions.Unlock()
	s, ok := passwordSessions.byToken[tok]
	if !ok {
		return "", false
	}
	if time.Now().After(s.expiresAt) {
		delete(passwordSessions.byToken, tok)
		return "", false
	}
	return s.username, true
}

// revokePasswordSession drops one session token (logout).
func revokePasswordSession(tok string) {
	passwordSessions.Lock()
	delete(passwordSessions.byToken, tok)
	passwordSessions.Unlock()
}

// invalidatePasswordSessions drops every password session — used on
// password change, so a compromised password stops working at once.
func invalidatePasswordSessions() {
	passwordSessions.Lock()
	passwordSessions.byToken = map[string]passwordSession{}
	passwordSessions.Unlock()
}

// startPasswordSessionJanitor sweeps expired sessions once an hour,
// so the map does not grow with dead tokens between restarts.
func startPasswordSessionJanitor() {
	go func() {
		for range time.Tick(time.Hour) {
			now := time.Now()
			passwordSessions.Lock()
			for tok, s := range passwordSessions.byToken {
				if now.After(s.expiresAt) {
					delete(passwordSessions.byToken, tok)
				}
			}
			passwordSessions.Unlock()
		}
	}()
}

// bearerToken returns the Bearer token from the request, or "".
func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, "Bearer ") {
		return ""
	}
	return strings.TrimPrefix(h, "Bearer ")
}

// authedPasswordSession reports whether the request carries a valid
// password-session Bearer token, and its username.
func authedPasswordSession(r *http.Request) (string, bool) {
	tok := bearerToken(r)
	if tok == "" {
		return "", false
	}
	return validatePasswordSession(tok)
}

// --- password verification ---

// checkPassword verifies a username/password pair. When a bcrypt
// hash is set it wins; otherwise the bootstrap rule applies (the
// username is the stored one, the password is the API token). A
// wrong username and a wrong password are indistinguishable to the
// caller (both false) — no user-enumeration detail.
func checkPassword(username, password string) bool {
	st := getSettings()
	if username != st.AuthUsername {
		return false
	}
	if st.AuthPasswordHash != "" {
		return bcrypt.CompareHashAndPassword([]byte(st.AuthPasswordHash), []byte(password)) == nil
	}
	// Bootstrap: no password set yet — the API token is the password.
	if token == "" || password == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(password), []byte(token)) == 1
}

// --- login rate limiting (in-memory) ---

var loginLimiter struct {
	sync.Mutex
	failures    map[string][]time.Time
	lockedUntil map[string]time.Time
}

func init() {
	loginLimiter.failures = map[string][]time.Time{}
	loginLimiter.lockedUntil = map[string]time.Time{}
}

// clientIP returns the client address: the first X-Forwarded-For
// entry behind the proxy, else the TCP peer.
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if ip := strings.TrimSpace(strings.Split(xff, ",")[0]); ip != "" {
			return ip
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

func loginLimitKeys(r *http.Request, username string) []string {
	return []string{"ip:" + clientIP(r), "user:" + strings.ToLower(username)}
}

func loginLocked(r *http.Request, username string) bool {
	now := time.Now()
	loginLimiter.Lock()
	defer loginLimiter.Unlock()
	for _, key := range loginLimitKeys(r, username) {
		if until, ok := loginLimiter.lockedUntil[key]; ok && now.Before(until) {
			return true
		}
	}
	return false
}

func recordLoginFailure(r *http.Request, username string) {
	now := time.Now()
	loginLimiter.Lock()
	defer loginLimiter.Unlock()
	for _, key := range loginLimitKeys(r, username) {
		kept := loginLimiter.failures[key][:0]
		for _, t := range loginLimiter.failures[key] {
			if now.Sub(t) <= loginFailWindow {
				kept = append(kept, t)
			}
		}
		kept = append(kept, now)
		loginLimiter.failures[key] = kept
		if len(kept) >= loginMaxFailures {
			loginLimiter.lockedUntil[key] = now.Add(loginLockout)
		}
	}
}

func clearLoginFailures(r *http.Request, username string) {
	loginLimiter.Lock()
	defer loginLimiter.Unlock()
	for _, key := range loginLimitKeys(r, username) {
		delete(loginLimiter.failures, key)
		delete(loginLimiter.lockedUntil, key)
	}
}

// --- handlers ---

// handleAuthLogin serves POST /api/auth/login {username, password}.
// Success returns a session token; failure is a generic 401 (no
// user-enumeration detail). Rate-limited attempts get 429.
func handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	data, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad json")
		return
	}
	username := strings.TrimSpace(strField(data, "username"))
	password := strField(data, "password")
	if loginLocked(r, username) {
		writeErr(w, http.StatusTooManyRequests, "too many login attempts, try again later")
		return
	}
	if username == "" || password == "" || !checkPassword(username, password) {
		recordLoginFailure(r, username)
		recordAudit(AuditEntry{Action: "login", Result: "failed",
			Detail: `{"method":"password"}`, Error: "invalid username or password"})
		writeErr(w, http.StatusUnauthorized, "invalid username or password")
		return
	}
	clearLoginFailures(r, username)
	tok, exp := issuePasswordSession(username)
	recordAudit(AuditEntry{Action: "login", Result: "ok",
		Detail: fmt.Sprintf(`{"method":"password","username":%q}`, username)})
	writeJSON(w, http.StatusOK, map[string]any{
		"token": tok, "username": username, "expires_at": exp.Unix()})
}

// handleAuthMe serves GET /api/auth/me: who the caller authenticated
// as, and how. method is "token" (API token Bearer), "password"
// (password-session Bearer, identity is the session username) or
// "oauth" (OAuth session cookie, identity is the OAuth identity).
// username is always the currently configured login username.
func handleAuthMe(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !requireAuth(w, r) {
		return
	}
	method, identity := "", ""
	if authed(r) {
		method = "token"
	} else if username, ok := authedPasswordSession(r); ok {
		method, identity = "password", username
	} else if id, _, ok := authedSession(r); ok {
		method, identity = "oauth", id
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"username": getSettings().AuthUsername, "method": method, "identity": identity})
}

// handleAuthChangePassword serves POST /api/auth/change-password
// {current_password, new_password}. The caller must already be
// authenticated (API token, password session or OAuth cookie) and
// must know the current password. The new password is at least 8
// characters, server-enforced. All password sessions are
// invalidated on success — the caller must log in again.
func handleAuthChangePassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !requireAuth(w, r) {
		return
	}
	if !requireNotFrozen(w) {
		return
	}
	if !requireCSRF(w, r) {
		return
	}
	data, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad json")
		return
	}
	current := strField(data, "current_password")
	newPw := strField(data, "new_password")
	st := getSettings()
	if !checkPassword(st.AuthUsername, current) {
		recordAudit(AuditEntry{Action: "password-change", Result: "failed",
			Error: "current password is incorrect"})
		writeErr(w, http.StatusUnauthorized, "current password is incorrect")
		return
	}
	if len(newPw) < minPasswordLength {
		writeErr(w, http.StatusBadRequest, "new password must be at least 8 characters")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPw), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not hash password")
		return
	}
	st.AuthPasswordHash = string(hash)
	if _, err := saveSettings(store, st); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// The password changed: every issued session stops working.
	invalidatePasswordSessions()
	recordAudit(AuditEntry{Action: "password-change", Result: "ok"})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleAuthChangeUsername serves POST /api/auth/change-username
// {username, password} — password is the CURRENT password. The
// caller must already be authenticated. Existing sessions stay
// valid (they authenticate by token, not by username).
func handleAuthChangeUsername(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !requireAuth(w, r) {
		return
	}
	if !requireNotFrozen(w) {
		return
	}
	if !requireCSRF(w, r) {
		return
	}
	data, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad json")
		return
	}
	username := strings.TrimSpace(strField(data, "username"))
	password := strField(data, "password")
	if err := validateAuthUsername(username); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	st := getSettings()
	if !checkPassword(st.AuthUsername, password) {
		recordAudit(AuditEntry{Action: "username-change", Result: "failed",
			Error: "current password is incorrect"})
		writeErr(w, http.StatusUnauthorized, "current password is incorrect")
		return
	}
	old := st.AuthUsername
	st.AuthUsername = username
	if _, err := saveSettings(store, st); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	recordAudit(AuditEntry{Action: "username-change", Result: "ok",
		Detail: fmt.Sprintf(`{"old_username":%q,"username":%q}`, old, username)})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "username": username})
}
