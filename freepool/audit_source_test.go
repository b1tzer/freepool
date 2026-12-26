package main

// Audit source fields (v0.14.3): client IP extraction, User-Agent
// derivation, actor derivation and the recordAuditReq round trip.
// All tokens and passwords here are test-only fixtures, never real
// credentials.

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientIP(t *testing.T) {
	cases := []struct {
		name       string
		xff        string
		xrip       string
		remoteAddr string
		want       string
	}{
		{"multi-level XFF takes the first entry",
			"203.0.113.1, 198.51.100.2, 192.0.2.1", "", "192.0.2.9:1234", "203.0.113.1"},
		{"XFF entries are trimmed",
			"  203.0.113.5  , 198.51.100.2", "", "192.0.2.9:1234", "203.0.113.5"},
		{"only X-Real-IP",
			"", "198.51.100.9", "192.0.2.9:1234", "198.51.100.9"},
		{"only RemoteAddr, port stripped",
			"", "", "192.0.2.44:52341", "192.0.2.44"},
		{"IPv6 RemoteAddr with port",
			"", "", "[2001:db8::1]:443", "2001:db8::1"},
		{"IPv6 RemoteAddr without port is kept as-is",
			"", "", "2001:db8::2", "2001:db8::2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/", nil)
			if c.xff != "" {
				r.Header.Set("X-Forwarded-For", c.xff)
			}
			if c.xrip != "" {
				r.Header.Set("X-Real-IP", c.xrip)
			}
			r.RemoteAddr = c.remoteAddr
			if got := clientIP(r); got != c.want {
				t.Fatalf("clientIP = %q, want %q", got, c.want)
			}
		})
	}
}

func TestDeriveClientAndPlatform(t *testing.T) {
	const chromeMac = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"
	const iphoneSafari = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_2 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.2 Mobile/15E148 Safari/604.1"
	const androidChrome = "Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Mobile Safari/537.36"
	cases := []struct {
		name, ua, wantClient, wantPlatform string
	}{
		{"Chrome on macOS", chromeMac, "Web界面", "macOS"},
		{"iPhone Safari is iOS, not macOS", iphoneSafari, "Web界面", "iOS"},
		{"Android Chrome is Android, not Linux", androidChrome, "Web界面", "Android"},
		{"floccus", "floccus/5.1.0 (Windows NT 10.0; Win64; x64)", "floccus", "Windows"},
		{"rclone", "rclone/v1.66.0", "rclone", "其他"},
		{"curl", "curl/8.5.0", "curl", "其他"},
		{"boto3", "Boto3/1.34.0 Python/3.11.0 Linux/5.15.0", "boto3", "Linux"},
		{"botocore counts as boto3", "botocore/1.34.0 Python/3.11.0 Windows/10", "boto3", "Windows"},
		{"python-requests", "python-requests/2.31.0", "python-requests", "其他"},
		{"macOS Finder", "WebDAVFS/3.0.0 (Macintosh; Intel Mac OS X 10_15_7)", "macOS Finder", "macOS"},
		{"Windows mini-redirector", "Microsoft-WebDAV-MiniRedir/10.0.19045", "Windows 迷你重定向器", "其他"},
		{"empty UA", "", "未知", "其他"},
		{"unknown non-empty UA is API", "MySyncTool/1.0", "API", "其他"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := deriveClient(c.ua); got != c.wantClient {
				t.Fatalf("deriveClient(%q) = %q, want %q", c.ua, got, c.wantClient)
			}
			if got := derivePlatform(c.ua); got != c.wantPlatform {
				t.Fatalf("derivePlatform(%q) = %q, want %q", c.ua, got, c.wantPlatform)
			}
		})
	}
}

func TestActorFromRequest(t *testing.T) {
	s := setupPasswordTest(t)

	// Password session -> username.
	tok, _ := issuePasswordSession("alice")
	r := httptest.NewRequest("POST", "/api/files", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	if got := actorFromRequest(r); got != "alice" {
		t.Fatalf("password session actor = %q, want %q", got, "alice")
	}

	// OAuth session cookie -> identity.
	cookie, _ := cookieSession(t)
	r = httptest.NewRequest("GET", "/api/quota", nil)
	r.AddCookie(cookie)
	if got := actorFromRequest(r); got != "b1tzer" {
		t.Fatalf("oauth session actor = %q, want %q", got, "b1tzer")
	}

	// Bearer API token -> "API 令牌".
	r = httptest.NewRequest("GET", "/api/quota", nil)
	r.Header.Set("Authorization", "Bearer test-bearer-token")
	if got := actorFromRequest(r); got != "API 令牌" {
		t.Fatalf("bearer token actor = %q, want %q", got, "API 令牌")
	}

	// Valid WebDAV Basic credentials -> "WebDAV:<user>".
	st := getSettings()
	st.DavUsername = "davuser"
	st.DavPassword = "davpass"
	if _, err := saveSettings(s, st); err != nil {
		t.Fatalf("saveSettings for DAV creds: %v", err)
	}
	r = httptest.NewRequest("PUT", "/dav/file.txt", nil)
	r.SetBasicAuth("davuser", "davpass")
	if got := actorFromRequest(r); got != "WebDAV:davuser" {
		t.Fatalf("dav basic actor = %q, want %q", got, "WebDAV:davuser")
	}
	// Wrong DAV password -> no actor.
	r = httptest.NewRequest("PUT", "/dav/file.txt", nil)
	r.SetBasicAuth("davuser", "not-the-password")
	if got := actorFromRequest(r); got != "" {
		t.Fatalf("wrong dav password actor = %q, want empty", got)
	}

	// No credentials at all -> "".
	r = httptest.NewRequest("GET", "/api/quota", nil)
	if got := actorFromRequest(r); got != "" {
		t.Fatalf("anonymous actor = %q, want empty", got)
	}

	// Precedence: an OAuth session beats a Bearer API token.
	r = httptest.NewRequest("GET", "/api/quota", nil)
	r.AddCookie(cookie)
	r.Header.Set("Authorization", "Bearer test-bearer-token")
	if got := actorFromRequest(r); got != "b1tzer" {
		t.Fatalf("oauth+bearer actor = %q, want %q", got, "b1tzer")
	}
}

func TestRecordAuditReqRoundTrip(t *testing.T) {
	setupPasswordTest(t)
	const ua = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36"

	r := httptest.NewRequest("POST", "/api/upload-intent", nil)
	r.Header.Set("X-Forwarded-For", "203.0.113.7, 198.51.100.1")
	r.Header.Set("User-Agent", ua)
	r.Header.Set("Authorization", "Bearer test-bearer-token")
	recordAuditReq(r, "POST /api/upload-intent", AuditEntry{
		Action: "upload-intent", FileID: "f1", Result: "ok"})

	entries, err := store.ListAudit(10, AuditFilter{})
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("ListAudit: %d entries, want 1", len(entries))
	}
	e := entries[0]
	if e.ClientIP != "203.0.113.7" {
		t.Fatalf("ClientIP = %q, want %q", e.ClientIP, "203.0.113.7")
	}
	if e.UserAgent != ua {
		t.Fatalf("UserAgent = %q, want the request UA", e.UserAgent)
	}
	if e.Client != "Web界面" {
		t.Fatalf("Client = %q, want %q", e.Client, "Web界面")
	}
	if e.Platform != "macOS" {
		t.Fatalf("Platform = %q, want %q", e.Platform, "macOS")
	}
	if e.Endpoint != "POST /api/upload-intent" {
		t.Fatalf("Endpoint = %q, want %q", e.Endpoint, "POST /api/upload-intent")
	}
	if e.Actor != "API 令牌" {
		t.Fatalf("Actor = %q, want %q", e.Actor, "API 令牌")
	}

	// A caller-set Actor is not overwritten by derivation.
	r2 := httptest.NewRequest("POST", "/api/auth/login", nil)
	r2.Header.Set("User-Agent", ua)
	recordAuditReq(r2, "POST /api/auth/login", AuditEntry{
		Action: "login", Result: "failed", Actor: "tried-user", Error: "invalid username or password"})
	entries, err = store.ListAudit(10, AuditFilter{Action: "login"})
	if err != nil || len(entries) != 1 {
		t.Fatalf("ListAudit login: %d entries, err %v", len(entries), err)
	}
	if entries[0].Actor != "tried-user" {
		t.Fatalf("login Actor = %q, want %q", entries[0].Actor, "tried-user")
	}
	if entries[0].Client != "Web界面" || entries[0].Endpoint != "POST /api/auth/login" {
		t.Fatalf("login entry source = client %q endpoint %q", entries[0].Client, entries[0].Endpoint)
	}

	// A User-Agent over 512 chars is truncated to 512.
	longUA := strings.Repeat("a", 600)
	r3 := httptest.NewRequest("GET", "/api/quota", nil)
	r3.Header.Set("User-Agent", longUA)
	recordAuditReq(r3, "GET /api/quota", AuditEntry{Action: "quota", Result: "ok"})
	entries, err = store.ListAudit(10, AuditFilter{Action: "quota"})
	if err != nil || len(entries) != 1 {
		t.Fatalf("ListAudit quota: %d entries, err %v", len(entries), err)
	}
	if len([]rune(entries[0].UserAgent)) != 512 {
		t.Fatalf("truncated UA length = %d runes, want 512", len([]rune(entries[0].UserAgent)))
	}

	// No request -> source fields stay empty, like the migration worker.
	recordAuditReq(nil, "", AuditEntry{Action: "migration-started", Result: "ok"})
	entries, err = store.ListAudit(10, AuditFilter{Action: "migration-started"})
	if err != nil || len(entries) != 1 {
		t.Fatalf("ListAudit migration-started: %d entries, err %v", len(entries), err)
	}
	m := entries[0]
	if m.ClientIP != "" || m.UserAgent != "" || m.Client != "" ||
		m.Platform != "" || m.Endpoint != "" || m.Actor != "" {
		t.Fatalf("nil-request entry has source fields: %+v", m)
	}

	// The client filter narrows ListAudit and CountAudit.
	if n, err := store.CountAudit(AuditFilter{Client: "Web界面"}); err != nil || n != 2 {
		t.Fatalf("CountAudit client=Web界面: %d, %v (want 2)", n, err)
	}
	if n, err := store.CountAudit(AuditFilter{Client: "floccus"}); err != nil || n != 0 {
		t.Fatalf("CountAudit client=floccus: %d, %v (want 0)", n, err)
	}
}

func TestHandleAuditClientFilter(t *testing.T) {
	setupPasswordTest(t)
	r := httptest.NewRequest("POST", "/api/upload-intent", nil)
	r.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) Chrome/120.0.0.0")
	r.Header.Set("Authorization", "Bearer test-bearer-token")
	recordAuditReq(r, "POST /api/upload-intent", AuditEntry{Action: "upload-intent", Result: "ok"})
	r2 := httptest.NewRequest("PUT", "/dav/a.txt", nil)
	r2.Header.Set("User-Agent", "floccus/5.1.0")
	recordAuditReq(r2, "DAV PUT", AuditEntry{Action: "dav-put", Result: "ok"})

	rec := doRequest(t, handleAudit, "GET", "/api/audit?client=floccus", "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("GET /api/audit?client=floccus: %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"total":1`) {
		t.Fatalf("client=floccus total is not 1: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"client":"floccus"`) {
		t.Fatalf("client=floccus entry missing client field: %s", rec.Body.String())
	}
	rec = doRequest(t, handleAudit, "GET", "/api/audit", "", bearerHeaders())
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"total":2`) {
		t.Fatalf("unfiltered audit: %d: %s (want total 2)", rec.Code, rec.Body.String())
	}
}
