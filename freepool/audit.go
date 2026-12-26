package main

// Audit log, second copy: every audit entry is written to the store
// (audit_log table / Redis list, queryable via GET /api/audit) and to
// a JSON-lines file on disk, so the trail survives even if the
// metadata store is lost. Entries carry key names / object keys only
// — never credential values.
//
// Writes are best-effort: a failure is logged to stderr and never
// fails the request that produced the entry. The one exception is
// FinishPurge, where the database audit row is part of the same
// transaction as the row delete (see store_sql.go / store_redis.go).

import (
	"crypto/subtle"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

var (
	auditFileMu sync.Mutex
	auditFile   *os.File
)

func openAuditFile() {
	path := os.Getenv("FREEPOOL_AUDIT_FILE")
	if path == "" {
		path = "/srv/freepool/audit.log"
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		log.Printf("audit file: cannot open %s: %v", path, err)
		return
	}
	auditFile = f
}

func writeAuditFile(e AuditEntry) {
	auditFileMu.Lock()
	defer auditFileMu.Unlock()
	if auditFile == nil {
		openAuditFile()
		if auditFile == nil {
			return
		}
	}
	body, err := json.Marshal(e)
	if err != nil {
		return
	}
	body = append(body, '\n')
	if _, err := auditFile.Write(body); err != nil {
		log.Printf("audit file: write failed: %v", err)
	}
}

// recordAudit writes an entry to the store and to the audit file.
// A store failure is logged, not returned: auditing must never break
// the operation it records.
func recordAudit(e AuditEntry) {
	if e.Ts == 0 {
		e.Ts = time.Now().Unix()
	}
	if e.Result == "" {
		e.Result = "ok"
	}
	if err := store.AppendAudit(e); err != nil {
		log.Printf("audit store: append %s failed: %v", e.Action, err)
	}
	writeAuditFile(e)
}

// --- request source (v0.14.3) ---
//
// The source fields say WHERE an audit entry came from: the client
// IP, the raw User-Agent, the derived client/platform labels, the
// endpoint invoked and the actor. HTTP handlers record them with
// recordAuditReq; entries written without a request (the background
// migration worker, lazy DAV completion) leave them empty.

// clientIP returns the client address: the first X-Forwarded-For
// entry, else X-Real-IP, else the TCP peer (port stripped).
//
// Only this chain is trusted because the only entry point is nginx:
// the container binds 127.0.0.1:8080 only, and nginx (files.conf
// lines 42–43) forwards the real client IP in X-Forwarded-For and
// X-Real-IP. Nothing else can reach the server directly, so a
// client-supplied X-Forwarded-For never arrives unfiltered.
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if ip := strings.TrimSpace(strings.Split(xff, ",")[0]); ip != "" {
			return ip
		}
	}
	if rip := strings.TrimSpace(r.Header.Get("X-Real-IP")); rip != "" {
		return rip
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}

// deriveClient labels the client from the User-Agent (lowercased,
// substring match, in this order — a UA can match several, e.g. a
// browser UA contains "mozilla/" and an OS token, so the specific
// clients are checked first).
func deriveClient(ua string) string {
	lower := strings.ToLower(ua)
	switch {
	case strings.Contains(lower, "floccus"):
		return "floccus"
	case strings.Contains(lower, "rclone"):
		return "rclone"
	case strings.Contains(lower, "curl/"):
		return "curl"
	case strings.Contains(lower, "boto3") || strings.Contains(lower, "botocore"):
		return "boto3"
	case strings.Contains(lower, "python-requests"):
		return "python-requests"
	case strings.Contains(lower, "webdavfs"):
		return "macOS Finder"
	case strings.Contains(lower, "microsoft-webdav-miniredir"):
		return "Windows 迷你重定向器"
	case strings.Contains(lower, "mozilla/"):
		return "Web界面"
	case ua == "":
		return "未知"
	default:
		return "API"
	}
}

// derivePlatform labels the OS from the User-Agent. iOS is checked
// before macOS (an iPhone UA contains "Mac OS X") and Android
// before Linux (an Android UA contains "Linux").
func derivePlatform(ua string) string {
	lower := strings.ToLower(ua)
	switch {
	case strings.Contains(lower, "iphone") || strings.Contains(lower, "ipad"):
		return "iOS"
	case strings.Contains(lower, "android"):
		return "Android"
	case strings.Contains(lower, "windows"):
		return "Windows"
	case strings.Contains(lower, "mac os x") || strings.Contains(lower, "macintosh"):
		return "macOS"
	case strings.Contains(lower, "linux"):
		return "Linux"
	default:
		return "其他"
	}
}

// actorFromRequest reports who made the request: the username of a
// password session, the identity of an OAuth session, "API 令牌"
// for the Bearer API token, or "WebDAV:<user>" for valid WebDAV
// Basic credentials. "" means no identity could be derived (e.g. a
// login attempt, which has no session yet — those call sites fill
// Actor with the username that was tried).
func actorFromRequest(r *http.Request) string {
	if username, ok := authedPasswordSession(r); ok {
		return username
	}
	if identity, _, ok := authedSession(r); ok {
		return identity
	}
	if authed(r) {
		return "API 令牌"
	}
	if user, pass, ok := r.BasicAuth(); ok {
		st := getSettings()
		if st.DavUsername != "" &&
			subtle.ConstantTimeCompare([]byte(user), []byte(st.DavUsername)) == 1 &&
			subtle.ConstantTimeCompare([]byte(pass), []byte(st.DavPassword)) == 1 {
			return "WebDAV:" + user
		}
	}
	return ""
}

// truncateUA caps a stored User-Agent at 512 characters (runes, so
// multi-byte text is never split mid-character).
func truncateUA(ua string) string {
	if len([]rune(ua)) <= 512 {
		return ua
	}
	return string([]rune(ua)[:512])
}

// fillAuditSource fills the v0.14.3 request-source fields of e from
// r. It is shared by recordAuditReq and by callers that write the
// entry through another path (FinishPurge, where the audit row and
// the file-row delete share one transaction). Actor is only derived
// when e.Actor is empty — a call site that knows the actor (a
// failed login records the username that was tried) sets it first.
// A nil request leaves the entry untouched.
func fillAuditSource(r *http.Request, endpoint string, e *AuditEntry) {
	if r == nil {
		return
	}
	ua := r.UserAgent()
	e.ClientIP = clientIP(r)
	e.UserAgent = truncateUA(ua)
	e.Client = deriveClient(ua)
	e.Platform = derivePlatform(ua)
	e.Endpoint = endpoint
	if e.Actor == "" {
		e.Actor = actorFromRequest(r)
	}
}

// recordAuditReq is recordAudit for HTTP-triggered entries: it
// fills the request-source fields from r and the endpoint name,
// then writes the entry. The endpoint names the capability
// invoked — REST uses method + path (e.g. "POST /api/upload-intent"),
// DAV uses "DAV " + method (e.g. "DAV PUT"). A nil request writes
// the entry unchanged, like recordAudit.
func recordAuditReq(r *http.Request, endpoint string, e AuditEntry) {
	fillAuditSource(r, endpoint, &e)
	recordAudit(e)
}

// restEndpoint names a REST call for the audit log: the method plus
// the request path, e.g. "POST /api/upload-intent".
func restEndpoint(r *http.Request) string {
	return r.Method + " " + r.URL.Path
}

// davEndpoint names a WebDAV call for the audit log: "DAV " plus
// the method, e.g. "DAV PUT". The DAV path itself lives in the
// entry's Name field.
func davEndpoint(r *http.Request) string {
	return "DAV " + r.Method
}
