package main

// OAuth login, session, allowlist and settings-API tests.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// setTestServerGlobals installs a test store + Bearer token as the
// process globals handlers read, restoring them afterwards.
func setTestServerGlobals(t *testing.T, s Store) {
	t.Helper()
	t.Setenv("FREEPOOL_AUDIT_FILE", filepath.Join(t.TempDir(), "audit.log"))
	oldStore, oldToken := store, token
	store, token = s, "test-bearer-token"
	t.Cleanup(func() { store, token = oldStore, oldToken })
}

func doRequest(t *testing.T, h http.HandlerFunc, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
	} else {
		req = httptest.NewRequest(method, target, nil)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func bearerHeaders() map[string]string {
	return map[string]string{"Authorization": "Bearer test-bearer-token"}
}

func TestSessionSignVerify(t *testing.T) {
	testSecretKey(t)
	csrf := "abc123csrf"
	value := signSession("github", "b1tzer", time.Now().Add(time.Hour), csrf)
	provider, identity, gotCSRF, ok := verifySession(value)
	if !ok || provider != "github" || identity != "b1tzer" || gotCSRF != csrf {
		t.Fatalf("verify: provider=%q identity=%q csrf=%q ok=%v", provider, identity, gotCSRF, ok)
	}
	// Tampering with the payload invalidates the signature.
	tampered := value[:len(value)-4] + "zzzz"
	if _, _, _, ok := verifySession(tampered); ok {
		t.Fatal("tampered session verified")
	}
	// An expired session is rejected.
	expired := signSession("github", "b1tzer", time.Now().Add(-time.Hour), csrf)
	if _, _, _, ok := verifySession(expired); ok {
		t.Fatal("expired session verified")
	}
	// Unknown provider is rejected.
	alien := signSession("facebook", "someone", time.Now().Add(time.Hour), csrf)
	if _, _, _, ok := verifySession(alien); ok {
		t.Fatal("unknown provider session verified")
	}
	// Garbage is rejected.
	if _, _, _, ok := verifySession("not-a-session"); ok {
		t.Fatal("garbage session verified")
	}
}

func TestSessionCookieRoundTrip(t *testing.T) {
	testSecretKey(t)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	setSessionCookie(rec, req, "google", "wk983843@gmail.com")
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != sessionCookieName {
		t.Fatalf("no session cookie set: %v", cookies)
	}
	if !cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteLaxMode {
		t.Fatalf("cookie flags wrong: %+v", cookies[0])
	}
	if cookies[0].Secure {
		t.Fatal("plain-HTTP request must not get a Secure cookie")
	}
	identity, _, ok := authedSession(httptest.NewRequest("GET", "/", nil))
	if ok {
		t.Fatal("request without cookie should not be authed")
	}
	req2 := httptest.NewRequest("GET", "/", nil)
	req2.AddCookie(cookies[0])
	identity, _, ok = authedSession(req2)
	if !ok || identity != "wk983843@gmail.com" {
		t.Fatalf("cookie auth: identity=%q ok=%v", identity, ok)
	}
}

func TestAllowlist(t *testing.T) {
	st := defaultSettings()
	if !allowlisted("github", "b1tzer", st) {
		t.Fatal("b1tzer should be allowlisted")
	}
	if !allowlisted("github", "B1TZER", st) {
		t.Fatal("github allowlist should be case-insensitive")
	}
	if allowlisted("github", "mallory", st) {
		t.Fatal("mallory should not be allowlisted")
	}
	if !allowlisted("google", "WK983843@GMAIL.COM", st) {
		t.Fatal("google allowlist should be case-insensitive")
	}
	if allowlisted("google", "other@gmail.com", st) {
		t.Fatal("other google account should not be allowlisted")
	}
	if allowlisted("facebook", "b1tzer", st) {
		t.Fatal("unknown provider should never be allowlisted")
	}
}

// fakeOAuthServer serves the token + userinfo endpoints for one
// provider. login is the GitHub login or Google email it returns.
func fakeOAuthServer(t *testing.T, provider, login string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_token":"tok-test","token_type":"Bearer"}`))
	})
	if provider == "github" {
		mux.HandleFunc("/user", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer tok-test" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"login": login})
		})
	} else {
		mux.HandleFunc("/userinfo", func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer tok-test" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"email": login, "email_verified": true})
		})
	}
	return httptest.NewServer(mux)
}

// setupOAuthTest installs a store with one provider enabled and a
// fake provider endpoint. It returns the server and the test store.
func setupOAuthTest(t *testing.T, provider, login string) (*httptest.Server, Store) {
	t.Helper()
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	srv := fakeOAuthServer(t, provider, login)
	if provider == "github" {
		old := githubProvider
		githubProvider.authURL = srv.URL + "/authorize"
		githubProvider.tokenURL = srv.URL + "/token"
		githubProvider.userURL = srv.URL + "/user"
		t.Cleanup(func() { githubProvider = old })
	} else {
		old := googleProvider
		googleProvider.authURL = srv.URL + "/authorize"
		googleProvider.tokenURL = srv.URL + "/token"
		googleProvider.userURL = srv.URL + "/userinfo"
		t.Cleanup(func() { googleProvider = old })
	}
	st := defaultSettings()
	if provider == "github" {
		st.GitHubEnabled = true
		st.GitHubClientID = "Ov23testid"
		st.GitHubClientSecret = "test-gh-secret"
	} else {
		st.GoogleEnabled = true
		st.GoogleClientID = "123-test.apps.googleusercontent.com"
		st.GoogleClientSecret = "test-gg-secret"
	}
	if _, err := saveSettings(s, st); err != nil {
		t.Fatalf("saveSettings: %v", err)
	}
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	return srv, s
}

// startLogin runs GET /auth/<provider> and returns the state cookie
// and the redirect Location.
func startLogin(t *testing.T, provider string) (*http.Cookie, string) {
	t.Helper()
	p, _ := providerByName(provider)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/auth/"+provider, nil)
	handleAuthStart(rec, req, p)
	res := rec.Result()
	if res.StatusCode != http.StatusFound {
		t.Fatalf("auth start: status %d, want 302", res.StatusCode)
	}
	var stateCookie *http.Cookie
	for _, c := range res.Cookies() {
		if c.Name == stateCookieName {
			stateCookie = c
		}
	}
	if stateCookie == nil {
		t.Fatal("no state cookie set")
	}
	loc := res.Header.Get("Location")
	if !strings.Contains(loc, "client_id=") || !strings.Contains(loc, "state=") {
		t.Fatalf("redirect location wrong: %q", loc)
	}
	return stateCookie, loc
}

func TestOAuthCallbackHappyPath(t *testing.T) {
	for _, provider := range []string{"github", "google"} {
		t.Run(provider, func(t *testing.T) {
			login := "b1tzer"
			if provider == "google" {
				login = "wk983843@gmail.com"
			}
			srv, _ := setupOAuthTest(t, provider, login)
			defer srv.Close()
			stateCookie, loc := startLogin(t, provider)
			state := ""
			for _, part := range strings.Split(strings.SplitN(loc, "?", 2)[1], "&") {
				if strings.HasPrefix(part, "state=") {
					state = strings.TrimPrefix(part, "state=")
				}
			}
			if state == "" {
				t.Fatal("no state in redirect URL")
			}
			p, _ := providerByName(provider)
			rec := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/auth/"+provider+"/callback?code=test-code&state="+state, nil)
			req.AddCookie(stateCookie)
			handleAuthCallback(rec, req, p)
			res := rec.Result()
			if res.StatusCode != http.StatusFound || res.Header.Get("Location") != "/" {
				t.Fatalf("callback: status %d location %q, want 302 to /", res.StatusCode, res.Header.Get("Location"))
			}
			var session *http.Cookie
			for _, c := range res.Cookies() {
				if c.Name == sessionCookieName {
					session = c
				}
			}
			if session == nil {
				t.Fatal("no session cookie set on callback")
			}
			// The session cookie authenticates API calls.
			req2 := httptest.NewRequest("GET", "/api/quota", nil)
			req2.AddCookie(session)
			rec2 := httptest.NewRecorder()
			handleQuota(rec2, req2)
			if rec2.Code != http.StatusOK {
				t.Fatalf("quota with session cookie: %d, want 200", rec2.Code)
			}
		})
	}
}

func TestOAuthCallbackBadState(t *testing.T) {
	srv, _ := setupOAuthTest(t, "github", "b1tzer")
	defer srv.Close()
	stateCookie, _ := startLogin(t, "github")
	p, _ := providerByName("github")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/auth/github/callback?code=test-code&state=wrong-state", nil)
	req.AddCookie(stateCookie)
	handleAuthCallback(rec, req, p)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bad state: %d, want 403", rec.Code)
	}
	// No state cookie at all is also a 403.
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest("GET", "/auth/github/callback?code=test-code&state=anything", nil)
	handleAuthCallback(rec2, req2, p)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("missing state cookie: %d, want 403", rec2.Code)
	}
}

func TestOAuthCallbackNotAllowlisted(t *testing.T) {
	srv, _ := setupOAuthTest(t, "github", "mallory")
	defer srv.Close()
	stateCookie, loc := startLogin(t, "github")
	state := ""
	for _, part := range strings.Split(strings.SplitN(loc, "?", 2)[1], "&") {
		if strings.HasPrefix(part, "state=") {
			state = strings.TrimPrefix(part, "state=")
		}
	}
	p, _ := providerByName("github")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/auth/github/callback?code=test-code&state="+state, nil)
	req.AddCookie(stateCookie)
	handleAuthCallback(rec, req, p)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-allowlisted user: %d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "白名单") {
		t.Fatalf("denial page should mention the allowlist: %q", rec.Body.String())
	}
}

func TestOAuthDisabledProvider(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	// Defaults: both providers disabled.
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	p, _ := providerByName("github")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/auth/github", nil)
	handleAuthStart(rec, req, p)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("disabled provider: %d, want 400", rec.Code)
	}
}

func TestSettingsAPIMasking(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	st := defaultSettings()
	st.GitHubEnabled = true
	st.GitHubClientID = "Ov23testid"
	st.GitHubClientSecret = "super-secret-value-1234"
	if _, err := saveSettings(s, st); err != nil {
		t.Fatalf("saveSettings: %v", err)
	}
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	rec := doRequest(t, handleSettings, "GET", "/api/settings", "", bearerHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("GET settings: %d", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "super-secret-value-1234") {
		t.Fatalf("GET settings leaks the secret: %q", body)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	gh := out["github"].(map[string]any)
	if gh["has_secret"] != true || gh["secret_last4"] != "1234" {
		t.Fatalf("github masking wrong: %+v", gh)
	}
	if gh["client_id"] != "Ov23testid" {
		t.Fatalf("client_id should be visible: %+v", gh)
	}
}

func TestSettingsAPIValidation(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	// Fraction out of range.
	rec := doRequest(t, handleSettings, "POST", "/api/settings",
		`{"write_stop_fraction":0.1}`, bearerHeaders())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("fraction 0.1: %d, want 400", rec.Code)
	}
	// Trash days out of range.
	rec = doRequest(t, handleSettings, "POST", "/api/settings",
		`{"trash_retention_days":0}`, bearerHeaders())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("0 days: %d, want 400", rec.Code)
	}
	// Malformed numbers must fail, not silently keep the old value.
	rec = doRequest(t, handleSettings, "POST", "/api/settings",
		`{"write_stop_fraction":"abc"}`, bearerHeaders())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("fraction \"abc\": %d, want 400", rec.Code)
	}
	rec = doRequest(t, handleSettings, "POST", "/api/settings",
		`{"trash_retention_days":"soon"}`, bearerHeaders())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("days \"soon\": %d, want 400", rec.Code)
	}
	if got := writeStopFraction(); got != 0.85 {
		t.Fatalf("fraction changed by bad input: %v, want 0.85", got)
	}
	// Bad allowlist entry.
	rec = doRequest(t, handleSettings, "POST", "/api/settings",
		`{"allowlist":{"google":["not-an-email"]}}`, bearerHeaders())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad email: %d, want 400", rec.Code)
	}
	// Valid save applies and updates the cache.
	rec = doRequest(t, handleSettings, "POST", "/api/settings",
		`{"write_stop_fraction":0.9,"trash_retention_days":30,"verify_on_complete":false}`,
		bearerHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("valid save: %d: %s", rec.Code, rec.Body.String())
	}
	if got := writeStopFraction(); got != 0.9 {
		t.Fatalf("cache fraction %v, want 0.9", got)
	}
	if got := trashRetentionSeconds(); got != 30*24*3600 {
		t.Fatalf("cache retention %v", got)
	}
	if verifyOnCompleteEnabled() {
		t.Fatal("cache verify should be false")
	}
	// A blank secret keeps the stored one.
	st := getSettings()
	st.GitHubClientSecret = "keep-me-secret"
	if _, err := saveSettings(s, st); err != nil {
		t.Fatalf("saveSettings: %v", err)
	}
	rec = doRequest(t, handleSettings, "POST", "/api/settings",
		`{"github":{"enabled":true,"client_id":"Ov23testid"}}`, bearerHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("save without secret: %d: %s", rec.Code, rec.Body.String())
	}
	if got := getSettings().GitHubClientSecret; got != "keep-me-secret" {
		t.Fatalf("blank secret should keep stored value, got %q", got)
	}
	// A supplied secret replaces it (last4 changes).
	rec = doRequest(t, handleSettings, "POST", "/api/settings",
		`{"github":{"client_secret":"brand-new-secret-9999"}}`, bearerHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("save with secret: %d: %s", rec.Code, rec.Body.String())
	}
	if got := getSettings().GitHubClientSecret; got != "brand-new-secret-9999" {
		t.Fatalf("secret not replaced: %q", got)
	}
}

func TestSettingsAPICSRF(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	// Bearer callers are exempt from CSRF.
	rec := doRequest(t, handleSettings, "POST", "/api/settings",
		`{"write_stop_fraction":0.8}`, bearerHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("bearer save: %d, want 200", rec.Code)
	}
	// Build a session cookie.
	recCookie := httptest.NewRecorder()
	setSessionCookie(recCookie, httptest.NewRequest("GET", "/", nil), "github", "b1tzer")
	var session *http.Cookie
	for _, c := range recCookie.Result().Cookies() {
		if c.Name == sessionCookieName {
			session = c
		}
	}
	// Cookie session without CSRF token -> 403.
	req := httptest.NewRequest("POST", "/api/settings", strings.NewReader(`{"write_stop_fraction":0.8}`))
	req.AddCookie(session)
	rec2 := httptest.NewRecorder()
	handleSettings(rec2, req)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("session save without CSRF: %d, want 403", rec2.Code)
	}
	// Cookie session with a wrong CSRF token -> 403.
	req = httptest.NewRequest("POST", "/api/settings", strings.NewReader(`{"write_stop_fraction":0.8}`))
	req.AddCookie(session)
	req.Header.Set("X-CSRF-Token", "wrong")
	rec2 = httptest.NewRecorder()
	handleSettings(rec2, req)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("session save with wrong CSRF: %d, want 403", rec2.Code)
	}
	// Cookie session with the right CSRF token -> 200. The token
	// comes from GET /api/csrf with the same session.
	req = httptest.NewRequest("GET", "/api/csrf", nil)
	req.AddCookie(session)
	rec3 := httptest.NewRecorder()
	handleCSRF(rec3, req)
	if rec3.Code != http.StatusOK {
		t.Fatalf("GET /api/csrf: %d", rec3.Code)
	}
	var csrfOut map[string]any
	if err := json.Unmarshal(rec3.Body.Bytes(), &csrfOut); err != nil {
		t.Fatalf("decode csrf: %v", err)
	}
	csrfToken, _ := csrfOut["csrf_token"].(string)
	if csrfToken == "" {
		t.Fatal("empty csrf token for session caller")
	}
	req = httptest.NewRequest("POST", "/api/settings", strings.NewReader(`{"write_stop_fraction":0.8}`))
	req.AddCookie(session)
	req.Header.Set("X-CSRF-Token", csrfToken)
	rec2 = httptest.NewRecorder()
	handleSettings(rec2, req)
	if rec2.Code != http.StatusOK {
		t.Fatalf("session save with CSRF: %d: %s", rec2.Code, rec2.Body.String())
	}
	// Unauthenticated callers get 401 on settings.
	rec4 := doRequest(t, handleSettings, "GET", "/api/settings", "", nil)
	if rec4.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET: %d, want 401", rec4.Code)
	}
}

func TestSettingsAPIAuditEntry(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	rec := doRequest(t, handleSettings, "POST", "/api/settings",
		`{"write_stop_fraction":0.8}`, bearerHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("save: %d", rec.Code)
	}
	entries, err := s.ListAudit(10, AuditFilter{Action: "settings"})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("want 1 settings audit entry, got %d", len(entries))
	}
	if !strings.Contains(entries[0].Detail, "write_stop_fraction") {
		t.Fatalf("audit detail should name the changed key: %q", entries[0].Detail)
	}
	if strings.Contains(entries[0].Detail, "0.8") {
		t.Fatalf("audit detail must not carry values: %q", entries[0].Detail)
	}
}
