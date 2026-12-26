package main

// Username/password login tests (v0.14.0): bootstrap rule,
// change-password / change-username flows, session tokens and the
// login rate limiter.
//
// Note: the bootstrap password IS the API token, which tests reach
// through the package-global `token` variable (set by
// setTestServerGlobals) — never a literal in source.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// resetLoginLimiter clears the in-memory rate limiter between
// tests: the limiter is keyed by IP, and every httptest request
// comes from the same loopback address, so one test's failures
// would otherwise lock the next test out.
func resetLoginLimiter() {
	loginLimiter.Lock()
	loginLimiter.failures = map[string][]time.Time{}
	loginLimiter.lockedUntil = map[string]time.Time{}
	loginLimiter.Unlock()
}

// resetPasswordSessions drops every issued session token.
func resetPasswordSessions() {
	passwordSessions.Lock()
	passwordSessions.byToken = map[string]passwordSession{}
	passwordSessions.Unlock()
}

// setupPasswordTest installs a fresh store + settings + API token
// and resets the auth globals. The store has no password hash, so
// the bootstrap rule applies (username "admin", password = token).
func setupPasswordTest(t *testing.T) Store {
	t.Helper()
	testSecretKey(t)
	resetSettingsCache(t)
	resetLoginLimiter()
	resetPasswordSessions()
	s := testStore(t)
	setTestServerGlobals(t, s)
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	return s
}

// loginBody builds a login JSON body from variables (never a
// literal credential in source).
func loginBody(username, password string) string {
	return fmt.Sprintf(`{"username":%q,"password":%q}`, username, password)
}

func doLogin(t *testing.T, username, password string) *httptest.ResponseRecorder {
	t.Helper()
	return doRequest(t, handleAuthLogin, "POST", "/api/auth/login", loginBody(username, password), nil)
}

// loginSession logs in and returns the session token.
func loginSession(t *testing.T, username, password string) string {
	t.Helper()
	rec := doLogin(t, username, password)
	if rec.Code != 200 {
		t.Fatalf("login %q: %d: %s", username, rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode login response: %v", err)
	}
	tok, _ := out["token"].(string)
	if tok == "" {
		t.Fatalf("login returned no token: %s", rec.Body.String())
	}
	if out["username"] != username {
		t.Fatalf("login username %v, want %q", out["username"], username)
	}
	return tok
}

func sessionHeaders(tok string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + tok}
}

func TestPasswordLoginBootstrap(t *testing.T) {
	setupPasswordTest(t)
	// Bootstrap: admin + API token works.
	tok := loginSession(t, "admin", token)
	// The session token authenticates a protected endpoint.
	rec := doRequest(t, handleQuota, "GET", "/api/quota", "", sessionHeaders(tok))
	if rec.Code != 200 {
		t.Fatalf("quota with session token: %d, want 200", rec.Code)
	}
	// Wrong password is a generic 401.
	rec = doLogin(t, "admin", "wrong-password")
	if rec.Code != 401 {
		t.Fatalf("wrong password: %d, want 401", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "invalid username or password") {
		t.Fatalf("failure message must be generic: %s", rec.Body.String())
	}
	// Wrong username is the same generic 401 (no enumeration).
	rec = doLogin(t, "nosuchuser", token)
	if rec.Code != 401 {
		t.Fatalf("wrong username: %d, want 401", rec.Code)
	}
	// Empty credentials are a 401, not a 500.
	rec = doLogin(t, "", "")
	if rec.Code != 401 {
		t.Fatalf("empty login: %d, want 401", rec.Code)
	}
	// A garbage Bearer token is rejected.
	rec = doRequest(t, handleQuota, "GET", "/api/quota", "", map[string]string{"Authorization": "Bearer nope-not-a-token"})
	if rec.Code != 401 {
		t.Fatalf("garbage session token: %d, want 401", rec.Code)
	}
}

func TestPasswordLoginRateLimit(t *testing.T) {
	setupPasswordTest(t)
	user := "lockme"
	for i := 0; i < 5; i++ {
		rec := doLogin(t, user, "wrong-password")
		if rec.Code != 401 {
			t.Fatalf("failure %d: %d, want 401", i+1, rec.Code)
		}
	}
	// The 6th attempt is locked out — even with the right password.
	rec := doLogin(t, user, token)
	if rec.Code != 429 {
		t.Fatalf("6th attempt: %d, want 429", rec.Code)
	}
	// The lockout is per IP too: another username from the same
	// test client is locked out as well.
	rec = doLogin(t, "admin", token)
	if rec.Code != 429 {
		t.Fatalf("other user same IP: %d, want 429", rec.Code)
	}
	// Simulating the lockout expiring (the real lockout is 5
	// minutes) unblocks logins again.
	loginLimiter.Lock()
	for k := range loginLimiter.lockedUntil {
		loginLimiter.lockedUntil[k] = time.Now().Add(-time.Minute)
	}
	loginLimiter.Unlock()
	rec = doLogin(t, "admin", token)
	if rec.Code != 200 {
		t.Fatalf("after lockout expiry: %d, want 200: %s", rec.Code, rec.Body.String())
	}
}

func TestPasswordChangeFlow(t *testing.T) {
	setupPasswordTest(t)
	// Bootstrap login works, and the session authenticates.
	oldTok := loginSession(t, "admin", token)
	rec := doRequest(t, handleQuota, "GET", "/api/quota", "", sessionHeaders(oldTok))
	if rec.Code != 200 {
		t.Fatalf("quota with bootstrap session: %d", rec.Code)
	}
	// A too-short new password is a 400.
	rec = doRequest(t, handleAuthChangePassword, "POST", "/api/auth/change-password",
		fmt.Sprintf(`{"current_password":%q,"new_password":"short"}`, token), bearerHeaders())
	if rec.Code != 400 {
		t.Fatalf("short password: %d, want 400: %s", rec.Code, rec.Body.String())
	}
	// A wrong current password is a 401 and changes nothing.
	rec = doRequest(t, handleAuthChangePassword, "POST", "/api/auth/change-password",
		`{"current_password":"wrong","new_password":"new-password-123"}`, bearerHeaders())
	if rec.Code != 401 {
		t.Fatalf("wrong current password: %d, want 401", rec.Code)
	}
	if tok := loginSession(t, "admin", token); tok == "" {
		t.Fatal("bootstrap login should still work after failed changes")
	}
	// Change the password (API-token Bearer auth, CSRF-exempt).
	rec = doRequest(t, handleAuthChangePassword, "POST", "/api/auth/change-password",
		fmt.Sprintf(`{"current_password":%q,"new_password":"new-password-123"}`, token), bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("change password: %d: %s", rec.Code, rec.Body.String())
	}
	// The token-as-password stops working...
	rec = doLogin(t, "admin", token)
	if rec.Code != 401 {
		t.Fatalf("token-as-password after change: %d, want 401", rec.Code)
	}
	// ...the new password works...
	newTok := loginSession(t, "admin", "new-password-123")
	// ...the old password does not...
	rec = doLogin(t, "admin", "new-password-123-wrong")
	if rec.Code != 401 {
		t.Fatalf("old password after change: %d, want 401", rec.Code)
	}
	// ...the API token still works as a Bearer token...
	rec = doRequest(t, handleQuota, "GET", "/api/quota", "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("API token Bearer after change: %d, want 200", rec.Code)
	}
	// ...but every session issued before the change is dead...
	rec = doRequest(t, handleQuota, "GET", "/api/quota", "", sessionHeaders(oldTok))
	if rec.Code != 401 {
		t.Fatalf("pre-change session: %d, want 401", rec.Code)
	}
	// ...while the session from the new login works.
	rec = doRequest(t, handleQuota, "GET", "/api/quota", "", sessionHeaders(newTok))
	if rec.Code != 200 {
		t.Fatalf("post-change session: %d, want 200", rec.Code)
	}
	// The stored hash is a bcrypt hash, never the plaintext, and
	// the settings API never exposes it.
	st := getSettings()
	if st.AuthPasswordHash == "" || st.AuthPasswordHash == "new-password-123" {
		t.Fatalf("stored hash wrong: %q", st.AuthPasswordHash)
	}
	if !strings.HasPrefix(st.AuthPasswordHash, "$2") {
		t.Fatalf("stored hash is not bcrypt: %q", st.AuthPasswordHash)
	}
	rec = doRequest(t, handleSettings, "GET", "/api/settings", "", bearerHeaders())
	if strings.Contains(rec.Body.String(), "new-password-123") || strings.Contains(rec.Body.String(), st.AuthPasswordHash) {
		t.Fatalf("settings response leaks the password or its hash: %s", rec.Body.String())
	}
	var settingsOut map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &settingsOut); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	authOut, _ := settingsOut["auth"].(map[string]any)
	if authOut["password_set"] != true || authOut["username"] != "admin" {
		t.Fatalf("settings auth block wrong: %+v", authOut)
	}
}

func TestPasswordChangeUsername(t *testing.T) {
	setupPasswordTest(t)
	oldTok := loginSession(t, "admin", token)
	// Validation: empty and whitespace usernames are 400s.
	for _, bad := range []string{"", "has space", "a-very-long-username-that-keeps-going-past-the-64-character-limit-0123456789"} {
		rec := doRequest(t, handleAuthChangeUsername, "POST", "/api/auth/change-username",
			fmt.Sprintf(`{"username":%q,"password":%q}`, bad, token), bearerHeaders())
		if rec.Code != 400 {
			t.Fatalf("username %q: %d, want 400", bad, rec.Code)
		}
	}
	// Wrong password is a 401 and changes nothing.
	rec := doRequest(t, handleAuthChangeUsername, "POST", "/api/auth/change-username",
		`{"username":"ken","password":"wrong"}`, bearerHeaders())
	if rec.Code != 401 {
		t.Fatalf("wrong password: %d, want 401", rec.Code)
	}
	// Rename works; bootstrap login follows the new name.
	rec = doRequest(t, handleAuthChangeUsername, "POST", "/api/auth/change-username",
		fmt.Sprintf(`{"username":"ken","password":%q}`, token), bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("change username: %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out["username"] != "ken" {
		t.Fatalf("change-username response wrong: %s", rec.Body.String())
	}
	rec = doLogin(t, "admin", token)
	if rec.Code != 401 {
		t.Fatalf("old username after rename: %d, want 401", rec.Code)
	}
	if tok := loginSession(t, "ken", token); tok == "" {
		t.Fatal("new username login failed")
	}
	// A session issued under the old username still authenticates
	// (sessions authenticate by token, not by username).
	rec = doRequest(t, handleQuota, "GET", "/api/quota", "", sessionHeaders(oldTok))
	if rec.Code != 200 {
		t.Fatalf("pre-rename session: %d, want 200", rec.Code)
	}
	// The auth-config endpoint reports the new username and that
	// no password is set yet.
	rec = doRequest(t, handleAuthConfig, "GET", "/api/auth-config", "", nil)
	if rec.Code != 200 {
		t.Fatalf("auth-config: %d", rec.Code)
	}
	var cfg map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &cfg); err != nil {
		t.Fatalf("decode auth-config: %v", err)
	}
	pw, _ := cfg["password_login"].(map[string]any)
	if pw["username"] != "ken" || pw["password_set"] != false {
		t.Fatalf("auth-config password_login wrong: %+v", pw)
	}
}

// cookieSession builds an OAuth-style signed session cookie
// (github/b1tzer) and returns it with the CSRF token GET /api/csrf
// issues for that session — the same pair a browser logged in via
// OAuth holds.
func cookieSession(t *testing.T) (*http.Cookie, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	setSessionCookie(rec, httptest.NewRequest("GET", "/", nil), "github", "b1tzer")
	var session *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookieName {
			session = c
		}
	}
	if session == nil {
		t.Fatal("no session cookie issued")
	}
	req := httptest.NewRequest("GET", "/api/csrf", nil)
	req.AddCookie(session)
	rec2 := httptest.NewRecorder()
	handleCSRF(rec2, req)
	if rec2.Code != 200 {
		t.Fatalf("GET /api/csrf: %d", rec2.Code)
	}
	var out map[string]any
	if err := json.Unmarshal(rec2.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode csrf: %v", err)
	}
	csrf, _ := out["csrf_token"].(string)
	if csrf == "" {
		t.Fatal("empty csrf token for session caller")
	}
	return session, csrf
}

// doCookieRequest calls a handler as a cookie-session user,
// optionally with extra headers (e.g. X-CSRF-Token).
func doCookieRequest(h http.HandlerFunc, method, target, body string, session *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	if session != nil {
		req.AddCookie(session)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func TestPasswordChangeCSRF(t *testing.T) {
	// v0.14.1: the frontend change-username / change-password
	// calls shipped without the CSRF header, so every OAuth
	// (cookie-session) user got 403 "missing or invalid CSRF
	// token" from Settings → 账号安全 while Bearer callers were
	// unaffected. The backend already enforces the check; this
	// test pins the contract both calls must satisfy.
	setupPasswordTest(t)
	session, csrf := cookieSession(t)
	csrfHeaders := map[string]string{"X-CSRF-Token": csrf}
	wrongHeaders := map[string]string{"X-CSRF-Token": "wrong"}

	// change-username, cookie session, no CSRF header -> 403.
	rec := doCookieRequest(handleAuthChangeUsername, "POST", "/api/auth/change-username",
		fmt.Sprintf(`{"username":"ken","password":%q}`, token), session, nil)
	if rec.Code != 403 {
		t.Fatalf("username change without CSRF: %d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "CSRF") {
		t.Fatalf("403 should name CSRF: %s", rec.Body.String())
	}
	// Wrong CSRF token -> 403.
	rec = doCookieRequest(handleAuthChangeUsername, "POST", "/api/auth/change-username",
		fmt.Sprintf(`{"username":"ken","password":%q}`, token), session, wrongHeaders)
	if rec.Code != 403 {
		t.Fatalf("username change with wrong CSRF: %d, want 403", rec.Code)
	}
	// Correct CSRF token -> 200, username renamed.
	rec = doCookieRequest(handleAuthChangeUsername, "POST", "/api/auth/change-username",
		fmt.Sprintf(`{"username":"ken","password":%q}`, token), session, csrfHeaders)
	if rec.Code != 200 {
		t.Fatalf("username change with CSRF: %d: %s", rec.Code, rec.Body.String())
	}

	// change-password, cookie session, no CSRF header -> 403.
	rec = doCookieRequest(handleAuthChangePassword, "POST", "/api/auth/change-password",
		fmt.Sprintf(`{"current_password":%q,"new_password":"new-password-123"}`, token), session, nil)
	if rec.Code != 403 {
		t.Fatalf("password change without CSRF: %d, want 403", rec.Code)
	}
	// Wrong CSRF token -> 403.
	rec = doCookieRequest(handleAuthChangePassword, "POST", "/api/auth/change-password",
		fmt.Sprintf(`{"current_password":%q,"new_password":"new-password-123"}`, token), session, wrongHeaders)
	if rec.Code != 403 {
		t.Fatalf("password change with wrong CSRF: %d, want 403", rec.Code)
	}
	// Correct CSRF token -> 200; the new password works.
	rec = doCookieRequest(handleAuthChangePassword, "POST", "/api/auth/change-password",
		fmt.Sprintf(`{"current_password":%q,"new_password":"new-password-123"}`, token), session, csrfHeaders)
	if rec.Code != 200 {
		t.Fatalf("password change with CSRF: %d: %s", rec.Code, rec.Body.String())
	}
	if tok := loginSession(t, "ken", "new-password-123"); tok == "" {
		t.Fatal("login with the new password failed")
	}
}

func TestPasswordSessionExpiryAndLogout(t *testing.T) {
	setupPasswordTest(t)
	tok := loginSession(t, "admin", token)
	// Expire the session in place: the next use is a 401.
	passwordSessions.Lock()
	passwordSessions.byToken[tok] = passwordSession{username: "admin", expiresAt: time.Now().Add(-time.Hour)}
	passwordSessions.Unlock()
	rec := doRequest(t, handleQuota, "GET", "/api/quota", "", sessionHeaders(tok))
	if rec.Code != 401 {
		t.Fatalf("expired session: %d, want 401", rec.Code)
	}
	// A fresh session works, and logout revokes it.
	tok2 := loginSession(t, "admin", token)
	rec = doRequest(t, handleLogout, "POST", "/api/logout", "", sessionHeaders(tok2))
	if rec.Code != 200 {
		t.Fatalf("logout: %d: %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, handleQuota, "GET", "/api/quota", "", sessionHeaders(tok2))
	if rec.Code != 401 {
		t.Fatalf("logged-out session: %d, want 401", rec.Code)
	}
	// Logout does not revoke the API token itself.
	rec = doRequest(t, handleQuota, "GET", "/api/quota", "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("API token after logout: %d, want 200", rec.Code)
	}
}

func TestPasswordHashSurvivesSettingsSave(t *testing.T) {
	// A later Settings-tab save must not wipe the password hash:
	// saveSettings rewrites every key, so the hash has to round-trip.
	setupPasswordTest(t)
	rec := doRequest(t, handleAuthChangePassword, "POST", "/api/auth/change-password",
		fmt.Sprintf(`{"current_password":%q,"new_password":"new-password-123"}`, token), bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("change password: %d", rec.Code)
	}
	rec = doRequest(t, handleSettings, "POST", "/api/settings",
		`{"write_stop_fraction":0.9}`, bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("settings save: %d: %s", rec.Code, rec.Body.String())
	}
	if tok := loginSession(t, "admin", "new-password-123"); tok == "" {
		t.Fatal("password stopped working after a settings save")
	}
	rec = doLogin(t, "admin", token)
	if rec.Code != 401 {
		t.Fatalf("token-as-password came back after settings save: %d", rec.Code)
	}
}
