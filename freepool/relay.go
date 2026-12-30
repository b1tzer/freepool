// Upload/download relay (batch 2): every byte goes through
// FreePool — no more direct browser -> backend presigned URLs.
//
//	PUT /api/relay/upload?ticket=...   single-PUT upload, ticket "up"
//	PUT /api/relay/part?ticket=...     one multipart part, ticket "part"
//	GET /api/relay/download?ticket=... download, ticket "dl"
//
// The ticket in the URL is the whole authorisation (see
// tickets.go): the relay endpoints take no Authorization header,
// so the existing scripts work unchanged — they just PUT/GET the
// returned URL — and a new browser tab can download without a
// login header. The relay forwards to the backend streaming (no
// full buffering in memory): signedPutStream for uploads, a
// streaming GET for downloads. Cost: every transfer crosses the
// server, counted once in and once out of its bandwidth.
//
// The single-PUT relay completes nothing by itself: the client
// still POSTs /api/complete afterwards, exactly like the direct
// PUT did. A failed relayed PUT on an overwrite row rolls the
// previous file back (rollbackOverwriteIfIntact), like the other
// relayed uploads.

package main

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// downloadError is a failed serveDownload: the caller reports it
// in its own error style (writeErr for REST, davError for DAV).
// contentRange, when set, is the Content-Range header for a 416.
type downloadError struct {
	code         int
	msg          string
	contentRange string
}

// serveDownload streams one completed file from its backend to the
// client, honouring Range (full, suffix and open-ended ranges via
// davParseRange; an unsatisfiable range is a 416 with
// Content-Range: bytes */size). The Range is forwarded to the
// backend; a backend that ignores it (200 instead of 206) still
// serves the requested slice — the relay skips and truncates the
// stream itself. Content-Type and ETag come from the caller (REST
// uses the stored content type; DAV its guessed type and etag).
// On success the response is fully written and nil is returned.
func serveDownload(w http.ResponseWriter, r *http.Request, f *fileRecord, contentType, etag string) *downloadError {
	b, err := store.BackendByName(f.Backend)
	if err != nil {
		return &downloadError{http.StatusInternalServerError, err.Error(), ""}
	}
	ak, sk := backendCreds(f.Backend)
	if ak == "" {
		return &downloadError{http.StatusInternalServerError, "no credentials for " + f.Backend, ""}
	}
	size := f.Size
	var start, end int64
	ranged := false
	if rng := r.Header.Get("Range"); rng != "" {
		s, e, ok := davParseRange(rng, size)
		if !ok {
			return &downloadError{http.StatusRequestedRangeNotSatisfiable, "invalid range",
				fmt.Sprintf("bytes */%d", size)}
		}
		start, end, ranged = s, e, true
	}
	extra := map[string]string{}
	if ranged {
		extra["Range"] = fmt.Sprintf("bytes=%d-%d", start, end)
	}
	resp, err := signedRequestStream(r.Context(), ak, sk, "GET", b.Endpoint, s3URI(f.Bucket, f.ObjKey), "", b.Region, extra)
	if err != nil {
		return &downloadError{http.StatusBadGateway, err.Error(), ""}
	}
	defer resp.Body.Close()
	// Never cacheable: the ticket URL expires, and a cached 206
	// would serve stale byte ranges.
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", contentType)
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	w.Header().Set("Accept-Ranges", "bytes")
	if ranged {
		switch resp.StatusCode {
		case http.StatusPartialContent:
			// Backend honoured the Range: stream it through.
		case http.StatusOK:
			// Backend ignored the Range: serve the slice from
			// the full stream (skip + truncate) below.
		case http.StatusNotFound:
			return &downloadError{http.StatusNotFound, "file not found on backend", ""}
		default:
			return &downloadError{http.StatusBadGateway, fmt.Sprintf("backend range GET returned %d", resp.StatusCode), ""}
		}
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		w.WriteHeader(http.StatusPartialContent)
		if resp.StatusCode == http.StatusPartialContent {
			io.Copy(w, resp.Body)
			return nil
		}
		// Slice the full stream: skip the bytes before the
		// range, then copy exactly the range. A short backend
		// body ends the copy early (metadata/backend mismatch
		// is already a corrupt state; /complete verifies size
		// at publish).
		if _, err := io.CopyN(io.Discard, resp.Body, start); err != nil {
			return nil
		}
		io.CopyN(w, resp.Body, end-start+1)
		return nil
	}
	if resp.StatusCode == http.StatusNotFound {
		return &downloadError{http.StatusNotFound, "file not found on backend", ""}
	}
	if resp.StatusCode != http.StatusOK {
		return &downloadError{http.StatusBadGateway, fmt.Sprintf("backend GET returned %d", resp.StatusCode), ""}
	}
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)
	io.Copy(w, resp.Body)
	return nil
}

// handleRelayUpload serves PUT /api/relay/upload?ticket=...: the
// single-PUT leg of an upload intent. The ticket binds the file;
// the row must be an unexpired initiated intent, the
// Content-Length must equal the intent size, and the Content-Type
// must match the intent when the client sends one (the presigned
// URL used to enforce both via its signature). The bytes stream
// to the backend with the intent's stored content type; the
// response carries the backend ETag and no body, like an S3 PUT.
// The client still POSTs /api/complete afterwards.
func handleRelayUpload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	tk, ok := ticketFromQuery(r)
	if !ok || tk.Purpose != ticketPurposeUpload {
		writeErr(w, http.StatusUnauthorized, "invalid or expired upload ticket")
		return
	}
	if !requireNotFrozen(w) {
		return
	}
	if r.ContentLength <= 0 {
		writeErr(w, http.StatusLengthRequired, "relay upload requires Content-Length (no empty files, no chunked uploads)")
		return
	}
	f, err := store.GetFile(tk.FileID)
	if err != nil {
		writeErr(w, http.StatusNotFound, "file not found")
		return
	}
	if f.Status != "initiated" {
		writeErr(w, http.StatusConflict, "file is not an unfinished upload")
		return
	}
	if f.ExpiresAt != nil && *f.ExpiresAt < time.Now().Unix() {
		store.ExpireFile(f.ID)
		writeErr(w, http.StatusGone, "intent expired; request a new upload-intent")
		return
	}
	if r.ContentLength != f.Size {
		writeErr(w, http.StatusBadRequest, "Content-Length does not match the intent size")
		return
	}
	if ct := r.Header.Get("Content-Type"); ct != "" && ct != f.ContentType {
		writeErr(w, http.StatusBadRequest, "Content-Type does not match the intent")
		return
	}
	b, err := store.BackendByName(f.Backend)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	ak, sk := backendCreds(f.Backend)
	if ak == "" {
		writeErr(w, http.StatusBadGateway, "no credentials for "+f.Backend)
		return
	}
	// For the rollback below: an overwrite row carries its
	// pre-overwrite metadata in the snapshot.
	intent := &uploadIntent{FileID: f.ID, Backend: f.Backend, Bucket: f.Bucket, Key: f.ObjKey}
	if snap := f.OverwriteSnapshot; snap != nil {
		intent.Reused = true
		intent.Old = &fileRecord{FileRow: FileRow{
			Size: snap.Size, SHA256: snap.SHA256, ContentType: snap.ContentType, Version: snap.Version,
		}}
	}
	// Server-side PUT, signed with UNSIGNED-PAYLOAD so the body
	// streams without buffering (same as the WebDAV relay).
	code, header, respBody, err := signedPutStreamQuery(r.Context(), ak, sk, b.Endpoint, s3URI(b.Bucket, f.ObjKey), "", b.Region, f.ContentType, r.Body, r.ContentLength)
	if err != nil {
		rollbackOverwriteIfIntact(intent)
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if code != 200 {
		rollbackOverwriteIfIntact(intent)
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("backend PUT returned %d: %s", code, strings.TrimSpace(string(respBody))))
		return
	}
	if etag := header.Get("ETag"); etag != "" {
		w.Header().Set("ETag", etag)
	}
	w.WriteHeader(http.StatusOK)
}

// handleRelayPart serves PUT /api/relay/part?ticket=...: one
// multipart part PUT, for API/CLI clients using the part_urls
// from /api/multipart/start. The ticket binds the file, the
// UploadID and the part number — the URL carries no other
// parameters. The response carries the part ETag in the header
// and no body, like a direct S3 UploadPart. The web UI keeps
// using POST /api/multipart/part, which returns the ETag as JSON.
func handleRelayPart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	tk, ok := ticketFromQuery(r)
	if !ok || tk.Purpose != ticketPurposePart {
		writeErr(w, http.StatusUnauthorized, "invalid or expired part ticket")
		return
	}
	if !requireNotFrozen(w) {
		return
	}
	if r.ContentLength <= 0 {
		writeErr(w, http.StatusLengthRequired, "multipart part requires Content-Length")
		return
	}
	m, ierr := loadMultipartRow(tk.FileID, tk.UploadID)
	if ierr != nil {
		writeErr(w, ierr.status, ierr.msg)
		return
	}
	// Canonical query order is partNumber < uploadId; the raw
	// string is passed through to the signature unchanged.
	qs := "partNumber=" + strconv.Itoa(tk.Part) + "&uploadId=" + url.QueryEscape(tk.UploadID)
	code, header, respBody, err := signedPutStreamQuery(r.Context(), m.ak, m.sk, m.b.Endpoint, s3URI(m.b.Bucket, m.file.ObjKey), qs, m.b.Region, "application/octet-stream", r.Body, r.ContentLength)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if code != 200 {
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("backend UploadPart returned %d: %s", code, strings.TrimSpace(string(respBody))))
		return
	}
	etag := header.Get("ETag")
	if etag == "" {
		writeErr(w, http.StatusBadGateway, "backend UploadPart returned 200 without an ETag")
		return
	}
	w.Header().Set("ETag", etag)
	w.WriteHeader(http.StatusOK)
}

// handleRelayDownload serves GET /api/relay/download?ticket=...:
// the download leg for /api/download, /api/download-url and any
// client holding a ticket URL. No Authorization header is needed
// — the ticket is the authorisation, which is what lets a new
// browser tab download. Only completed files download.
func handleRelayDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	tk, ok := ticketFromQuery(r)
	if !ok || tk.Purpose != ticketPurposeDownload {
		writeErr(w, http.StatusUnauthorized, "invalid or expired download ticket")
		return
	}
	f, err := store.GetFile(tk.FileID)
	if err != nil || f.Status != "completed" {
		writeErr(w, http.StatusNotFound, "file not found")
		return
	}
	if derr := serveDownload(w, r, f, f.ContentType, ""); derr != nil {
		if derr.contentRange != "" {
			w.Header().Set("Content-Range", derr.contentRange)
		}
		writeErr(w, derr.code, derr.msg)
	}
}
