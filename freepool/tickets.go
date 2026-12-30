// Relay tickets (batch 2, upload/download relay): short-lived signed
// tickets that let an unauthenticated client PUT/GET one operation
// through FreePool.
//
// Why tickets: a browser tab opened with window.open carries no
// Authorization header, and the existing scripts just PUT/GET the
// URL the API returned — so the URL itself must carry the
// authorisation. A ticket is HMAC-SHA256 over a base64url payload
// under ticketKey (derived from the master key, see crypto.go), so
// it is unforgeable without the server secret. Tickets are
// single-purpose (upload vs multipart part vs download), bound to
// one file (and, for parts, one multipart UploadID and part
// number), and expire quickly. They are bearer tokens while valid
// — the same exposure a presigned S3 URL always had — so request
// lines are never logged and tickets must never be shared beyond
// the client performing the transfer.
//
// Format: "fp1." + base64url("purpose|file_id|upload_id|part|exp")
// + "." + hex(HMAC-SHA256(ticketKey, base64url-payload)).
// The payload is encoded so any UploadID characters survive.
//
// TTLs: uploads and parts 15 minutes (the intent lease / the old
// per-part presigned-URL TTL); downloads 10 minutes (long enough
// for a new tab to start, short enough to limit replay).

package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// TicketUploadTTL bounds a single-PUT relay upload: the same
	// 15 minutes as the intent lease (UploadExpires).
	TicketUploadTTL = 15 * time.Minute
	// TicketPartTTL bounds one multipart part PUT: the same 15
	// minutes the per-part presigned URLs used to carry. The
	// multipart row itself lives for the 2-hour lease.
	TicketPartTTL = 15 * time.Minute
	// TicketDownloadTTL bounds a relayed download: 10 minutes,
	// long enough for a new browser tab to start the transfer.
	TicketDownloadTTL = 10 * time.Minute
)

const (
	ticketPurposeUpload   = "up"
	ticketPurposePart     = "part"
	ticketPurposeDownload = "dl"
)

// Relay endpoint paths (registered in main.go).
const (
	relayUploadPath   = "/api/relay/upload"
	relayPartPath     = "/api/relay/part"
	relayDownloadPath = "/api/relay/download"
)

// relayTicket is one verified ticket: the operation it authorises.
type relayTicket struct {
	Purpose  string
	FileID   string
	UploadID string
	Part     int
	Expires  int64
}

// mintRelayTicket signs a ticket for one operation. part is only
// meaningful for part tickets (1..10000); uploadID only for part
// tickets. An uninitialised ticket key (no initSecretKey yet) is
// an error, never a ticket signed under an empty key.
func mintRelayTicket(purpose, fileID, uploadID string, part int, ttl time.Duration) (string, error) {
	if ticketKey == nil {
		return "", fmt.Errorf("ticket key not initialized")
	}
	exp := time.Now().Add(ttl).Unix()
	payload := fmt.Sprintf("%s|%s|%s|%d|%d", purpose, fileID, uploadID, part, exp)
	enc := base64.RawURLEncoding.EncodeToString([]byte(payload))
	mac := hmac.New(sha256.New, ticketKey)
	mac.Write([]byte(enc))
	sig := hex.EncodeToString(mac.Sum(nil))
	return "fp1." + enc + "." + sig, nil
}

// verifyRelayTicket checks the format, the HMAC (constant-time),
// the purpose, the bound fields and the expiry. It does not check
// the file row — the handler does that (status, lease, size).
func verifyRelayTicket(raw string) (*relayTicket, error) {
	if ticketKey == nil {
		return nil, fmt.Errorf("ticket key not initialized")
	}
	parts := strings.Split(raw, ".")
	if len(parts) != 3 || parts[0] != "fp1" {
		return nil, fmt.Errorf("malformed ticket")
	}
	enc, sigHex := parts[1], parts[2]
	mac := hmac.New(sha256.New, ticketKey)
	mac.Write([]byte(enc))
	want := mac.Sum(nil)
	sig, err := hex.DecodeString(sigHex)
	if err != nil || !hmac.Equal(sig, want) {
		return nil, fmt.Errorf("bad ticket signature")
	}
	rawPayload, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return nil, fmt.Errorf("malformed ticket payload")
	}
	fields := strings.Split(string(rawPayload), "|")
	if len(fields) != 5 {
		return nil, fmt.Errorf("malformed ticket payload")
	}
	part, err := strconv.Atoi(fields[3])
	if err != nil {
		return nil, fmt.Errorf("malformed ticket payload")
	}
	exp, err := strconv.ParseInt(fields[4], 10, 64)
	if err != nil {
		return nil, fmt.Errorf("malformed ticket payload")
	}
	tk := &relayTicket{Purpose: fields[0], FileID: fields[1], UploadID: fields[2], Part: part, Expires: exp}
	switch tk.Purpose {
	case ticketPurposeUpload, ticketPurposePart, ticketPurposeDownload:
	default:
		return nil, fmt.Errorf("unknown ticket purpose")
	}
	if tk.FileID == "" {
		return nil, fmt.Errorf("malformed ticket payload")
	}
	if tk.Purpose == ticketPurposePart && (tk.Part < 1 || tk.UploadID == "") {
		return nil, fmt.Errorf("malformed ticket payload")
	}
	if time.Now().Unix() > tk.Expires {
		return nil, fmt.Errorf("ticket expired")
	}
	return tk, nil
}

// relayURL builds the absolute URL for a relay endpoint carrying
// the ticket, from the request that minted it: same origin as the
// API call, so browsers and scripts use it as-is with no new
// headers. The scheme honours X-Forwarded-Proto (FreePool sits
// behind a reverse proxy) and TLS. With no request in scope
// (non-HTTP callers, tests) it returns the origin-relative path,
// which a caller can resolve against its own base URL.
func relayURL(r *http.Request, path, ticket string) string {
	u := path + "?ticket=" + url.QueryEscape(ticket)
	if r == nil {
		return u
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
		scheme = strings.ToLower(strings.TrimSpace(strings.Split(proto, ",")[0]))
	}
	return scheme + "://" + r.Host + u
}

// ticketFromQuery verifies the ?ticket= query parameter. A missing,
// malformed, tampered or expired ticket is indistinguishable to
// the caller (all 401): there is nothing to learn from which.
func ticketFromQuery(r *http.Request) (*relayTicket, bool) {
	tk, err := verifyRelayTicket(r.URL.Query().Get("ticket"))
	if err != nil {
		return nil, false
	}
	return tk, true
}
