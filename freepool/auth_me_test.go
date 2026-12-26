package main

// GET /api/auth/me: identity + auth method for each login kind.

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAuthMe(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}

	// Unauthenticated -> 401.
	rec := doRequest(t, handleAuthMe, "GET", "/api/auth/me", "", nil)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no auth: %d, want 401", rec.Code)
	}

	// API token Bearer -> method "token", username is the configured one.
	rec = doRequest(t, handleAuthMe, "GET", "/api/auth/me", "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("token auth: %d: %s", rec.Code, rec.Body.String())
	}
	out := decodeJSON(t, rec)
	if out["method"] != "token" || out["username"] != "admin" {
		t.Fatalf("token auth: %+v, want method=token username=admin", out)
	}

	// Password session Bearer -> method "password", identity is the
	// session username.
	tok, _ := issuePasswordSession("admin")
	rec = doRequest(t, handleAuthMe, "GET", "/api/auth/me", "",
		map[string]string{"Authorization": "Bearer " + tok})
	if rec.Code != 200 {
		t.Fatalf("password auth: %d: %s", rec.Code, rec.Body.String())
	}
	out = decodeJSON(t, rec)
	if out["method"] != "password" || out["identity"] != "admin" || out["username"] != "admin" {
		t.Fatalf("password auth: %+v, want method=password identity=admin username=admin", out)
	}

	// OAuth session cookie -> method "oauth", identity is the OAuth identity.
	cookieRec := httptest.NewRecorder()
	cookieReq := httptest.NewRequest("GET", "/", nil)
	setSessionCookie(cookieRec, cookieReq, "github", "b1tzer")
	cookies := cookieRec.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("no session cookie set: %v", cookies)
	}
	req := httptest.NewRequest("GET", "/api/auth/me", nil)
	req.AddCookie(cookies[0])
	oauthRec := httptest.NewRecorder()
	handleAuthMe(oauthRec, req)
	if oauthRec.Code != 200 {
		t.Fatalf("oauth auth: %d: %s", oauthRec.Code, oauthRec.Body.String())
	}
	out = decodeJSON(t, oauthRec)
	if out["method"] != "oauth" || out["identity"] != "b1tzer" || out["username"] != "admin" {
		t.Fatalf("oauth auth: %+v, want method=oauth identity=b1tzer username=admin", out)
	}

	// An expired OAuth session is still 401.
	expired := signSession("github", "b1tzer", time.Now().Add(-time.Hour), "csrf")
	req = httptest.NewRequest("GET", "/api/auth/me", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: expired})
	expiredRec := httptest.NewRecorder()
	handleAuthMe(expiredRec, req)
	if expiredRec.Code != http.StatusUnauthorized {
		t.Fatalf("expired oauth: %d, want 401", expiredRec.Code)
	}
}
