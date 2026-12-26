// OAuth login (GitHub + Google) and the Settings API.
//
// Flow: GET /auth/<provider> redirects to the provider; the callback
// exchanges the code, fetches the verified identity (GitHub login /
// Google email), checks it against the project-side allowlist
// (OAuth only proves who you are — it does not decide who may enter),
// then sets an HMAC-signed session cookie. The Bearer token keeps
// working for API clients; requireAuth accepts either.
//
// Sessions are stateless: the cookie carries provider, identity,
// expiry and a per-session CSRF token, all HMAC-signed with the
// session key (derived from the master key, see crypto.go). No
// server-side session store, nothing to expire or clean up.

package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

const (
	sessionCookieName = "freepool_session"
	stateCookieName   = "freepool_oauth_state"
	sessionDuration   = 7 * 24 * time.Hour
	stateDuration     = 10 * time.Minute
)

// oauthProvider describes one login provider. The endpoint URLs are
// package vars so tests can point them at httptest servers.
type oauthProvider struct {
	name     string
	authURL  string
	tokenURL string
	userURL  string
	scopes   []string
}

var (
	githubProvider = oauthProvider{
		name:     "github",
		authURL:  "https://github.com/login/oauth/authorize",
		tokenURL: "https://github.com/login/oauth/access_token",
		userURL:  "https://api.github.com/user",
		scopes:   []string{"read:user"},
	}
	googleProvider = oauthProvider{
		name:     "google",
		authURL:  "https://accounts.google.com/o/oauth2/v2/auth",
		tokenURL: "https://oauth2.googleapis.com/token",
		userURL:  "https://openidconnect.googleapis.com/v1/userinfo",
		scopes:   []string{"openid", "email"},
	}
)

func providerByName(name string) (*oauthProvider, bool) {
	switch name {
	case "github":
		return &githubProvider, true
	case "google":
		return &googleProvider, true
	}
	return nil, false
}

// isTLS reports whether the request arrived over HTTPS, directly or
// through the TLS-terminating reverse proxy (X-Forwarded-Proto).
// Session/state cookies are Secure only on HTTPS, so plain-HTTP
// local testing keeps working.
func isTLS(r *http.Request) bool {
	return r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"
}

// callbackURL is the OAuth redirect URI for this request. It must
// match the URI registered on the provider exactly; behind nginx it
// is https://<host>/auth/<provider>/callback.
func callbackURL(r *http.Request, provider string) string {
	scheme := "http"
	if isTLS(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host + "/auth/" + provider + "/callback"
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// --- sessions ---

// signSession builds a signed session value:
// base64url("v1|provider|identity|expUnix|csrfHex").hex(HMAC).
func signSession(provider, identity string, exp time.Time, csrf string) string {
	payload := "v1|" + provider + "|" + identity + "|" +
		fmt.Sprint(exp.Unix()) + "|" + csrf
	raw := base64.RawURLEncoding.EncodeToString([]byte(payload))
	return raw + "." + hmacSign(raw)
}

// verifySession parses a session cookie value. It returns the
// provider, identity and CSRF token, or ok=false on any failure
// (bad signature, bad shape, expired, unknown provider).
func verifySession(value string) (provider, identity, csrf string, ok bool) {
	parts := strings.Split(value, ".")
	if len(parts) != 2 {
		return "", "", "", false
	}
	raw, sig := parts[0], parts[1]
	if !hmac.Equal([]byte(hmacSign(raw)), []byte(sig)) {
		return "", "", "", false
	}
	payload, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return "", "", "", false
	}
	fields := strings.Split(string(payload), "|")
	if len(fields) != 5 || fields[0] != "v1" {
		return "", "", "", false
	}
	provider, identity, csrf = fields[1], fields[2], fields[4]
	if provider != "github" && provider != "google" {
		return "", "", "", false
	}
	var exp int64
	if _, err := fmt.Sscanf(fields[3], "%d", &exp); err != nil || time.Now().Unix() > exp {
		return "", "", "", false
	}
	return provider, identity, csrf, true
}

// setSessionCookie issues a 7-day session for a verified identity.
func setSessionCookie(w http.ResponseWriter, r *http.Request, provider, identity string) string {
	csrf := randomHex(16)
	value := signSession(provider, identity, time.Now().Add(sessionDuration), csrf)
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    value,
		Path:     "/",
		Expires:  time.Now().Add(sessionDuration),
		HttpOnly: true,
		Secure:   isTLS(r),
		SameSite: http.SameSiteLaxMode,
	})
	return csrf
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   isTLS(r),
		SameSite: http.SameSiteLaxMode,
	})
}

// authedSession returns the identity and CSRF token of a request
// carrying a valid session cookie.
func authedSession(r *http.Request) (identity, csrf string, ok bool) {
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return "", "", false
	}
	_, identity, csrf, ok = verifySession(c.Value)
	return identity, csrf, ok
}

// --- allowlist ---

// allowlisted reports whether a verified identity may log in.
// GitHub compares logins, Google compares emails, both lowercased.
func allowlisted(provider, identity string, st Settings) bool {
	identity = strings.ToLower(strings.TrimSpace(identity))
	var list []string
	switch provider {
	case "github":
		list = st.AllowGitHub
	case "google":
		list = st.AllowGoogle
	default:
		return false
	}
	for _, entry := range list {
		if entry == identity {
			return true
		}
	}
	return false
}

// --- OAuth handlers ---

// oauthConfig builds the provider config from the cached settings.
// The redirect URI comes from the request, so the same binary works
// behind any host without a config change.
func oauthConfig(p *oauthProvider, st Settings, r *http.Request) *oauth2.Config {
	var clientID, clientSecret string
	if p.name == "github" {
		clientID, clientSecret = st.GitHubClientID, st.GitHubClientSecret
	} else {
		clientID, clientSecret = st.GoogleClientID, st.GoogleClientSecret
	}
	return &oauth2.Config{
		ClientID:     clientID,
		ClientSecret: clientSecret,
		RedirectURL:  callbackURL(r, p.name),
		Scopes:       p.scopes,
		Endpoint: oauth2.Endpoint{
			AuthURL:  p.authURL,
			TokenURL: p.tokenURL,
		},
	}
}

func providerEnabled(p *oauthProvider, st Settings) (bool, string) {
	if p.name == "github" {
		if !st.GitHubEnabled {
			return false, "github login is disabled in Settings"
		}
		if st.GitHubClientID == "" || st.GitHubClientSecret == "" {
			return false, "github login is enabled but client ID/secret are not set"
		}
	} else {
		if !st.GoogleEnabled {
			return false, "google login is disabled in Settings"
		}
		if st.GoogleClientID == "" || st.GoogleClientSecret == "" {
			return false, "google login is enabled but client ID/secret are not set"
		}
	}
	return true, ""
}

// writeAuthError renders a plain error page for browser-navigated
// auth flows (a JSON error would be useless after a redirect).
func writeAuthError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	fmt.Fprintf(w, "<!DOCTYPE html><html lang=\"zh-CN\"><head><meta charset=\"utf-8\"><title>登录失败</title></head>"+
		"<body style=\"font-family:sans-serif;max-width:560px;margin:60px auto;padding:0 16px\">"+
		"<h1>登录失败</h1><p>%s</p><p><a href=\"/\">返回 FreePool</a></p></body></html>",
		templateEscape(msg))
}

// templateEscape escapes text for the error page (the stdlib
// html/template package is not imported anywhere else; a small
// replacer is enough for one error string).
func templateEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;")
	return r.Replace(s)
}

func handleAuthStart(w http.ResponseWriter, r *http.Request, p *oauthProvider) {
	if r.Method != http.MethodGet {
		writeAuthError(w, http.StatusNotFound, "not found")
		return
	}
	st := getSettings()
	if ok, why := providerEnabled(p, st); !ok {
		writeAuthError(w, http.StatusBadRequest, why)
		return
	}
	state := randomHex(16)
	http.SetCookie(w, &http.Cookie{
		Name:     stateCookieName,
		Value:    p.name + ":" + state,
		Path:     "/auth",
		Expires:  time.Now().Add(stateDuration),
		HttpOnly: true,
		Secure:   isTLS(r),
		SameSite: http.SameSiteLaxMode,
	})
	cfg := oauthConfig(p, st, r)
	http.Redirect(w, r, cfg.AuthCodeURL(state), http.StatusFound)
}

// fetchIdentity exchanges the code for a token and reads the
// verified identity from the provider's userinfo endpoint.
func fetchIdentity(ctx context.Context, p *oauthProvider, cfg *oauth2.Config, code string) (string, error) {
	ctx = context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Timeout: 10 * time.Second})
	tok, err := cfg.Exchange(ctx, code)
	if err != nil {
		return "", fmt.Errorf("code exchange failed: %v", err)
	}
	client := cfg.Client(ctx, tok)
	resp, err := client.Get(p.userURL)
	if err != nil {
		return "", fmt.Errorf("userinfo request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("userinfo returned %d", resp.StatusCode)
	}
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", fmt.Errorf("userinfo decode failed: %v", err)
	}
	if p.name == "github" {
		login, _ := body["login"].(string)
		if login == "" {
			return "", fmt.Errorf("github userinfo has no login")
		}
		return login, nil
	}
	email, _ := body["email"].(string)
	verified, _ := body["email_verified"].(bool)
	if email == "" {
		return "", fmt.Errorf("google userinfo has no email")
	}
	if !verified {
		return "", fmt.Errorf("google email %s is not verified", email)
	}
	return email, nil
}

func handleAuthCallback(w http.ResponseWriter, r *http.Request, p *oauthProvider) {
	if r.Method != http.MethodGet {
		writeAuthError(w, http.StatusNotFound, "not found")
		return
	}
	// The state cookie binds this callback to the login we started:
	// a callback with no (or a mismatched) state is a CSRF attempt.
	stateCookie, err := r.Cookie(stateCookieName)
	if err != nil {
		writeAuthError(w, http.StatusForbidden, "登录已过期或不是从本站发起的，请重新点登录。")
		return
	}
	want := p.name + ":" + r.URL.Query().Get("state")
	if stateCookie.Value != want || r.URL.Query().Get("state") == "" {
		writeAuthError(w, http.StatusForbidden, "登录校验失败（state 不一致），请重新点登录。")
		return
	}
	// One use only.
	http.SetCookie(w, &http.Cookie{
		Name: stateCookieName, Value: "", Path: "/auth", MaxAge: -1,
		HttpOnly: true, Secure: isTLS(r), SameSite: http.SameSiteLaxMode,
	})
	if errMsg := r.URL.Query().Get("error"); errMsg != "" {
		writeAuthError(w, http.StatusForbidden, "登录被拒绝："+errMsg)
		return
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		writeAuthError(w, http.StatusBadRequest, "登录回调缺少 code。")
		return
	}
	st := getSettings()
	if ok, why := providerEnabled(p, st); !ok {
		writeAuthError(w, http.StatusBadRequest, why)
		return
	}
	cfg := oauthConfig(p, st, r)
	identity, err := fetchIdentity(r.Context(), p, cfg, code)
	if err != nil {
		recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "login", Result: "failed", Error: p.name + ": " + err.Error()})
		writeAuthError(w, http.StatusBadGateway, "登录失败："+err.Error())
		return
	}
	if !allowlisted(p.name, identity, st) {
		recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "login", Result: "failed", Actor: identity,
			Detail: fmt.Sprintf(`{"provider":%q,"identity":%q}`, p.name, identity),
			Error:  "not in allowlist"})
		writeAuthError(w, http.StatusForbidden, "这个账号不在登录白名单里（"+p.name+"："+identity+"）。请联系管理员把账号加进设置里的白名单。")
		return
	}
	setSessionCookie(w, r, p.name, identity)
	// The session cookie is set on the response, not the request,
	// so the actor cannot be derived from r yet — record it.
	recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "login", Result: "ok", Actor: identity,
		Detail: fmt.Sprintf(`{"provider":%q,"identity":%q}`, p.name, identity)})
	http.Redirect(w, r, "/", http.StatusFound)
}

// --- CSRF (double-submit, bound to the session) ---

// requireCSRF enforces the double-submit check for cookie sessions.
// Bearer-token callers are exempt: the token itself is the
// credential, and it is never auto-sent by a browser.
func requireCSRF(w http.ResponseWriter, r *http.Request) bool {
	if authed(r) {
		return true
	}
	if _, ok := authedPasswordSession(r); ok {
		return true
	}
	_, csrf, ok := authedSession(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return false
	}
	if csrf == "" || r.Header.Get("X-CSRF-Token") != csrf {
		writeErr(w, http.StatusForbidden, "missing or invalid CSRF token")
		return false
	}
	return true
}

func handleCSRF(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !requireAuth(w, r) {
		return
	}
	_, csrf, _ := authedSession(r)
	writeJSON(w, http.StatusOK, map[string]any{"csrf_token": csrf})
}

// --- logout ---

func handleLogout(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !requireAuth(w, r) {
		return
	}
	// A password-session Bearer token is revoked on logout; the
	// API token is a static credential and cannot be revoked here.
	if tok := bearerToken(r); tok != "" {
		revokePasswordSession(tok)
	}
	clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- public auth config (login screen only needs the booleans) ---

func handleAuthConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	st := getSettings()
	writeJSON(w, http.StatusOK, map[string]any{
		"github_enabled": st.GitHubEnabled,
		"google_enabled": st.GoogleEnabled,
		// Username/password login (v0.14.0): the login screen shows
		// the current username and whether a password is set. The
		// hash itself never leaves the server.
		"password_login": map[string]any{
			"username":     st.AuthUsername,
			"password_set": st.AuthPasswordHash != "",
		},
	})
}

// --- settings API ---

type providerSettingsOut struct {
	Enabled    bool   `json:"enabled"`
	ClientID   string `json:"client_id"`
	HasSecret  bool   `json:"has_secret"`
	SecretLast string `json:"secret_last4"`
}

func settingsResponse(st Settings) map[string]any {
	ghHas, ghLast := maskSecret(st.GitHubClientSecret)
	gHas, gLast := maskSecret(st.GoogleClientSecret)
	davHas, davLast := maskSecret(st.DavPassword)
	return map[string]any{
		"github": providerSettingsOut{Enabled: st.GitHubEnabled, ClientID: st.GitHubClientID, HasSecret: ghHas, SecretLast: ghLast},
		"google": providerSettingsOut{Enabled: st.GoogleEnabled, ClientID: st.GoogleClientID, HasSecret: gHas, SecretLast: gLast},
		"auth": map[string]any{
			"username":     st.AuthUsername,
			"password_set": st.AuthPasswordHash != "",
		},
		"allowlist": map[string]any{
			"github": st.AllowGitHub,
			"google": st.AllowGoogle,
		},
		"verify_on_complete":   st.VerifyOnComplete,
		"write_stop_fraction":  st.WriteStopFraction,
		"trash_retention_days": st.TrashRetentionDays,
		"webdav": map[string]any{
			"enabled":              st.DavEnabled,
			"username":             st.DavUsername,
			"has_password":         davHas,
			"password_last4":       davLast,
			"backend":              st.DavBackend,
			"max_upload_bytes":     st.DavMaxUploadBytes,
			"lock_timeout_seconds": st.DavLockTimeoutSecond,
			"max_depth":            st.DavMaxDepth,
		},
	}
}

func boolField(m map[string]any, key string, def bool) bool {
	v, ok := m[key]
	if !ok {
		return def
	}
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return t == "1" || t == "true"
	case float64:
		return t != 0
	}
	return def
}

func floatField(m map[string]any, key string, def float64) (float64, error) {
	v, ok := m[key]
	if !ok {
		return def, nil
	}
	switch t := v.(type) {
	case float64:
		return t, nil
	case string:
		// Strict parse: a malformed string is a 400, not a silent
		// keep-the-current-value (the old code swallowed "abc").
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		if err != nil {
			return 0, fmt.Errorf("%s must be a number: %q", key, t)
		}
		return f, nil
	}
	return 0, fmt.Errorf("%s must be a number", key)
}

func parseFloat(s string) (float64, error) {
	return strconv.ParseFloat(strings.TrimSpace(s), 64)
}

func intFieldOr(m map[string]any, key string, def int) (int, error) {
	v, ok := m[key]
	if !ok {
		return def, nil
	}
	switch t := v.(type) {
	case float64:
		return int(t), nil
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(t))
		if err != nil {
			return 0, fmt.Errorf("%s must be an integer: %q", key, t)
		}
		return n, nil
	}
	return 0, fmt.Errorf("%s must be an integer", key)
}

// int64Field parses a JSON number (or a numeric string) as int64.
func int64Field(v any, def int64) (int64, error) {
	switch t := v.(type) {
	case float64:
		return int64(t), nil
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(t), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("must be an integer: %q", t)
		}
		return n, nil
	}
	return 0, fmt.Errorf("must be an integer")
}

func strListField(m map[string]any, key string, def []string) []string {
	v, ok := m[key]
	if !ok {
		return def
	}
	switch t := v.(type) {
	case string:
		return splitAllowlist(t)
	case []any:
		var out []string
		for _, item := range t {
			if s, ok := item.(string); ok {
				out = append(out, strings.ToLower(strings.TrimSpace(s)))
			}
		}
		return out
	}
	return def
}

// handleSettings serves GET /api/settings (masked) and POST
// /api/settings (save + validate + audit). A blank client_secret in
// the POST keeps the stored secret; a non-empty one replaces it.
func handleSettings(w http.ResponseWriter, r *http.Request) {
	if !requireAuth(w, r) {
		return
	}
	cur := getSettings()
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, http.StatusOK, settingsResponse(cur))
		return
	case http.MethodPost:
		if !requireNotFrozen(w) {
			return
		}
		if !requireCSRF(w, r) {
			return
		}
	default:
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	data, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad json")
		return
	}
	st := cur
	if gh, ok := data["github"].(map[string]any); ok {
		st.GitHubEnabled = boolField(gh, "enabled", cur.GitHubEnabled)
		if v, ok := gh["client_id"].(string); ok {
			st.GitHubClientID = strings.TrimSpace(v)
		}
		if v, ok := gh["client_secret"].(string); ok && v != "" {
			st.GitHubClientSecret = v
		}
	}
	if g, ok := data["google"].(map[string]any); ok {
		st.GoogleEnabled = boolField(g, "enabled", cur.GoogleEnabled)
		if v, ok := g["client_id"].(string); ok {
			st.GoogleClientID = strings.TrimSpace(v)
		}
		if v, ok := g["client_secret"].(string); ok && v != "" {
			st.GoogleClientSecret = v
		}
	}
	if al, ok := data["allowlist"].(map[string]any); ok {
		st.AllowGitHub = strListField(al, "github", cur.AllowGitHub)
		st.AllowGoogle = strListField(al, "google", cur.AllowGoogle)
	}
	st.VerifyOnComplete = boolField(data, "verify_on_complete", cur.VerifyOnComplete)
	frac, err := floatField(data, "write_stop_fraction", cur.WriteStopFraction)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	st.WriteStopFraction = frac
	days, err := intFieldOr(data, "trash_retention_days", cur.TrashRetentionDays)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	st.TrashRetentionDays = days
	// WebDAV (v0.6.0). A blank password keeps the stored one, like
	// the OAuth client secrets. A pinned backend must exist.
	if dv, ok := data["webdav"].(map[string]any); ok {
		st.DavEnabled = boolField(dv, "enabled", cur.DavEnabled)
		if v, ok := dv["username"].(string); ok {
			st.DavUsername = strings.TrimSpace(v)
		}
		if v, ok := dv["password"].(string); ok && v != "" {
			st.DavPassword = v
		}
		if v, ok := dv["backend"].(string); ok {
			st.DavBackend = strings.TrimSpace(v)
		}
		if v, ok := dv["max_upload_bytes"]; ok {
			n, err := int64Field(v, cur.DavMaxUploadBytes)
			if err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			st.DavMaxUploadBytes = n
		}
		if n, err := intFieldOr(dv, "lock_timeout_seconds", cur.DavLockTimeoutSecond); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		} else {
			st.DavLockTimeoutSecond = n
		}
		if n, err := intFieldOr(dv, "max_depth", cur.DavMaxDepth); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		} else {
			st.DavMaxDepth = n
		}
	}
	if st.DavBackend != "" {
		if _, err := store.BackendByName(st.DavBackend); err != nil {
			writeErr(w, http.StatusBadRequest, "dav backend not found: "+st.DavBackend)
			return
		}
	}

	changed, err := saveSettings(store, st)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	detail := `{"keys":[]}`
	if len(changed) > 0 {
		keys, _ := json.Marshal(changed)
		detail = fmt.Sprintf(`{"keys":%s}`, keys)
	}
	recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "settings", Result: "ok", Detail: detail})
	writeJSON(w, http.StatusOK, settingsResponse(getSettings()))
}
