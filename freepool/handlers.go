package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// reconcileMu serializes /api/reconcile and purge-all: both walk the
// trash and purge rows, so they must never run against each other.
// Single-file purge does not take it — ClaimForPurge is atomic.
var reconcileMu sync.Mutex

// --- helpers ---

func writeJSON(w http.ResponseWriter, code int, obj any) {
	body, _ := json.Marshal(obj)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(code)
	w.Write(body)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// auth checks the Bearer token. /api/health is public; everything else
// requires it. Request lines are never logged: they may contain
// presigned URLs, which are bearer tokens.
func authed(r *http.Request) bool {
	return token != "" && r.Header.Get("Authorization") == "Bearer "+token
}

// requireAuth accepts a Bearer token OR a valid OAuth session
// cookie (see auth.go). /api/health is public and does not call it.
func requireAuth(w http.ResponseWriter, r *http.Request) bool {
	if authed(r) {
		return true
	}
	if _, _, ok := authedSession(r); ok {
		return true
	}
	writeErr(w, http.StatusUnauthorized, "unauthorized")
	return false
}

func readBody(r *http.Request) (map[string]any, error) {
	defer r.Body.Close()
	data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return map[string]any{}, nil
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func strField(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func intField(m map[string]any, key string) int64 {
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}

func randomID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func encodeName(name string) string { return encodeSegment(name) }

// validateName rejects names that cannot be a logical path: empty,
// leading/trailing slash, empty segments, ".." segments, NUL. Names
// may contain "/" (a logical folder path, e.g. 照片/2026/a.jpg);
// the object key scheme is untouched.
func validateName(name string) error {
	if name == "" {
		return errors.New("name required")
	}
	if strings.ContainsRune(name, 0) {
		return errors.New("name contains NUL")
	}
	if strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") {
		return errors.New("name must not start or end with /")
	}
	if strings.Contains(name, "//") {
		return errors.New("name contains //")
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == ".." {
			return errors.New("name contains ..")
		}
	}
	return nil
}

// normalizePrefix turns a ?prefix= query value into the canonical
// folder prefix: no leading slash, trailing slash when non-empty.
// "" means the root.
func normalizePrefix(p string) string {
	p = strings.TrimPrefix(p, "/")
	if p != "" && !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

// folderEntry is one direct subfolder of a listed prefix, aggregated
// from the file names under it.
type folderEntry struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
	Size  int64  `json:"size"`
}

// splitPrefix separates a filtered file list into direct files and
// direct subfolders of prefix. Only the rows ListFiles returned
// (max 200) are aggregated — very large folders may aggregate
// incompletely; pagination is not reworked here.
func splitPrefix(files []FileRow, prefix string) ([]FileRow, []folderEntry) {
	var direct []FileRow
	folders := map[string]*folderEntry{}
	var order []string
	for _, f := range files {
		if prefix != "" && !strings.HasPrefix(f.Name, prefix) {
			continue
		}
		rest := strings.TrimPrefix(f.Name, prefix)
		if i := strings.Index(rest, "/"); i >= 0 {
			name := rest[:i]
			agg, ok := folders[name]
			if !ok {
				agg = &folderEntry{Name: name}
				folders[name] = agg
				order = append(order, name)
			}
			agg.Count++
			agg.Size += f.Size
			continue
		}
		direct = append(direct, f)
	}
	var out []folderEntry
	for _, name := range order {
		out = append(out, *folders[name])
	}
	if direct == nil {
		direct = []FileRow{}
	}
	if out == nil {
		out = []folderEntry{}
	}
	return direct, out
}

// --- routes ---

func handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func handleQuota(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !requireAuth(w, r) {
		return
	}
	all, err := store.ListBackends()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	type quota struct {
		Name                   string `json:"name"`
		Bucket                 string `json:"bucket"`
		CapacityBytes          int64  `json:"capacity_bytes"`
		EffectiveCapacityBytes int64  `json:"effective_capacity_bytes"`
		UsedBytes              int64  `json:"used_bytes"`
		ReservedBytes          int64  `json:"reserved_bytes"`
		FreeBytes              int64  `json:"free_bytes"`
		EffectiveFreeBytes     int64  `json:"effective_free_bytes"`
		WriteAllowed           bool   `json:"write_allowed"`
	}
	var out []quota
	for _, b := range all {
		used, reserved, _ := store.BackendUsage(b.Name)
		effCap := effectiveCapacity(b.CapacityBytes)
		effFree := effCap - used - reserved
		out = append(out, quota{
			Name: b.Name, Bucket: b.Bucket, CapacityBytes: b.CapacityBytes,
			EffectiveCapacityBytes: effCap, UsedBytes: used, ReservedBytes: reserved,
			FreeBytes: b.CapacityBytes - used, EffectiveFreeBytes: effFree,
			WriteAllowed: effFree > 0,
		})
	}
	if out == nil {
		out = []quota{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"backends": out, "write_stop_fraction": writeStopFraction()})
}

func handleFiles(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !requireAuth(w, r) {
		return
	}
	// ?trash=1 lists soft-deleted files (7-day trash) for restore;
	// default lists live files only. Both read the metadata store,
	// never S3. ?prefix=<folder>/ filters to one logical folder and
	// adds a "folders" list of its direct subfolders (aggregated
	// from the file names; S3 itself has no folders).
	trash := r.URL.Query().Get("trash") == "1"
	prefix := normalizePrefix(r.URL.Query().Get("prefix"))
	out, err := store.ListFiles(trash)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if out == nil {
		out = []FileRow{}
	}
	files, folders := splitPrefix(out, prefix)
	writeJSON(w, http.StatusOK, map[string]any{
		"files": files, "folders": folders, "prefix": prefix, "trash": trash})
}

// handleDownloadURL is the UI-friendly variant of /api/download: it
// returns the presigned GET URL as JSON instead of a 302. Browsers
// cannot read a 302 Location from a fetch with an Authorization header
// (and following it would carry the Bearer token to the backend,
// which the backend rejects as a second auth method), so the UI opens
// the returned URL with a plain navigation instead.
func handleDownloadURL(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !requireAuth(w, r) {
		return
	}
	fid := r.URL.Query().Get("id")
	f, err := store.GetFile(fid)
	if err != nil || f.Status != "completed" {
		writeErr(w, http.StatusNotFound, "file not found")
		return
	}
	b, err := store.BackendByName(f.Backend)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	ak, sk := backendCreds(f.Backend)
	if ak == "" {
		writeErr(w, http.StatusInternalServerError, "no credentials for "+f.Backend)
		return
	}
	url := presignURL(ak, sk, "GET", b.clientEndpoint(), s3URI(f.Bucket, f.ObjKey), b.Region, DownloadExpires, "", nil)
	writeJSON(w, http.StatusOK, map[string]any{"url": url, "expires_in": DownloadExpires})
}

func handleDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !requireAuth(w, r) {
		return
	}
	fid := r.URL.Query().Get("id")
	f, err := store.GetFile(fid)
	if err != nil || f.Status != "completed" {
		writeErr(w, http.StatusNotFound, "file not found")
		return
	}
	b, err := store.BackendByName(f.Backend)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	ak, sk := backendCreds(f.Backend)
	if ak == "" {
		writeErr(w, http.StatusInternalServerError, "no credentials for "+f.Backend)
		return
	}
	url := presignURL(ak, sk, "GET", b.clientEndpoint(), s3URI(f.Bucket, f.ObjKey), b.Region, DownloadExpires, "", nil)
	w.Header().Set("Location", url)
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusFound)
}

func handleUploadIntent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !requireAuth(w, r) {
		return
	}
	data, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad json")
		return
	}
	name := strField(data, "name")
	size := intField(data, "size")
	ctype := strField(data, "content_type")
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	sha := strField(data, "sha256")
	if err := validateName(name); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if size <= 0 {
		writeErr(w, http.StatusBadRequest, "size required")
		return
	}
	if size > MaxSinglePut {
		writeErr(w, http.StatusBadRequest, "over 5 GiB single-PUT limit; use multipart")
		return
	}
	// Dedup by content hash: same bytes already stored -> reference it
	// instead of uploading (and charging) a second copy.
	if sha != "" {
		if dup, err := store.FileByHash(sha, size); err == nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"file_id": dup.ID, "backend": dup.Backend, "bucket": dup.Bucket, "key": dup.ObjKey,
				"dedup": true, "howto": "already stored; no upload needed"})
			return
		} else if !errors.Is(err, ErrNotFound) {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	b, err := pickBackend(store, size)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if b == nil {
		writeErr(w, 507, fmt.Sprintf("no backend has room (%.0f%% write-stop)", writeStopFraction()*100))
		return
	}
	ak, sk := backendCreds(b.Name)
	if ak == "" {
		writeErr(w, http.StatusInternalServerError, "no credentials for "+b.Name)
		return
	}
	fid := randomID()
	key := fid + "/" + encodeName(name)
	url := presignURL(ak, sk, "PUT", b.clientEndpoint(), s3URI(b.Bucket, key), b.Region, UploadExpires, ctype, nil)
	now := time.Now().Unix()
	expires := now + UploadExpires
	if err := store.CreateFile(&fileRecord{FileRow: FileRow{
		ID: fid, Name: name, Size: size, SHA256: sha, ContentType: ctype,
		Backend: b.Name, Bucket: b.Bucket, ObjKey: key, Status: "initiated",
		CreatedAt: now, Version: 1,
	}, ExpiresAt: &expires}); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	recordAudit(AuditEntry{Action: "upload-intent", FileID: fid, Name: name,
		Backend: b.Name, ObjKey: key, Result: "ok",
		Detail: fmt.Sprintf(`{"size":%d}`, size)})
	writeJSON(w, http.StatusOK, map[string]any{
		"file_id": fid, "backend": b.Name, "bucket": b.Bucket, "key": key,
		"upload_url": url, "expires_in": UploadExpires, "expires_at": now + UploadExpires,
		"howto": "PUT the file bytes to upload_url with exactly the same Content-Type, then POST /api/complete within 15 minutes"})
}

func handleComplete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !requireAuth(w, r) {
		return
	}
	data, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad json")
		return
	}
	fid := strField(data, "file_id")
	f, err := store.GetFile(fid)
	if err != nil {
		writeErr(w, http.StatusNotFound, "file not found")
		return
	}
	if f.Status == "completed" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "file_id": fid, "already_completed": true})
		return
	}
	if f.ExpiresAt != nil && *f.ExpiresAt < time.Now().Unix() {
		store.ExpireFile(fid)
		writeErr(w, http.StatusGone, "intent expired; request a new upload-intent")
		return
	}
	if verifyOnCompleteEnabled() {
		b, err := store.BackendByName(f.Backend)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		ak, sk := backendCreds(f.Backend)
		code, headers, _, err := signedRequest(ak, sk, "HEAD", b.Endpoint, s3URI(f.Bucket, f.ObjKey), "", b.Region, nil, "")
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		if code != 200 {
			writeErr(w, http.StatusBadGateway, fmt.Sprintf("object not found on %s (HEAD %d); upload may have failed or not finished", f.Backend, code))
			return
		}
		// Size must match the intent; a partial upload must not publish.
		if cl := headers.Get("Content-Length"); cl != "" {
			if n, _ := strconv.ParseInt(cl, 10, 64); n != f.Size {
				writeErr(w, http.StatusBadGateway, fmt.Sprintf("size mismatch: intent %d bytes, remote %d bytes", f.Size, n))
				return
			}
		}
	}
	applied, err := store.CompleteFile(fid)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !applied {
		// Lost a race: re-read and report the real state.
		f2, err := store.GetFile(fid)
		if err != nil {
			writeErr(w, http.StatusNotFound, "file not found")
			return
		}
		if f2.Status == "completed" {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "file_id": fid, "already_completed": true})
			return
		}
		writeErr(w, http.StatusConflict, "file is "+f2.Status+", cannot complete")
		return
	}
	recordAudit(AuditEntry{Action: "complete", FileID: fid, Name: f.Name,
		Backend: f.Backend, ObjKey: f.ObjKey, Result: "ok"})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "file_id": fid})
}

func handleMultipartStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !requireAuth(w, r) {
		return
	}
	data, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad json")
		return
	}
	name := strField(data, "name")
	size := intField(data, "size")
	parts := intField(data, "parts")
	ctype := strField(data, "content_type")
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	sha := strField(data, "sha256")
	if err := validateName(name); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if size <= 0 || parts < 2 {
		writeErr(w, http.StatusBadRequest, "size, parts>=2 required")
		return
	}
	b, err := pickBackend(store, size)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if b == nil {
		writeErr(w, 507, fmt.Sprintf("no backend has room (%.0f%% write-stop)", writeStopFraction()*100))
		return
	}
	ak, sk := backendCreds(b.Name)
	if ak == "" {
		writeErr(w, http.StatusInternalServerError, "no credentials for "+b.Name)
		return
	}
	fid := randomID()
	key := fid + "/" + name
	uri := s3URI(b.Bucket, key)
	code, _, body, err := signedRequest(ak, sk, "POST", b.Endpoint, uri, "uploads", b.Region, nil, ctype)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if code != 200 {
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("CreateMultipartUpload failed: %d", code))
		return
	}
	var result struct {
		XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
		UploadID string   `xml:"UploadId"`
	}
	if err := xml.Unmarshal(body, &result); err != nil || result.UploadID == "" {
		writeErr(w, http.StatusBadGateway, "could not parse UploadId from CreateMultipartUpload response")
		return
	}
	urls := make([]string, 0, parts)
	for i := int64(1); i <= parts; i++ {
		urls = append(urls, presignURL(ak, sk, "PUT", b.clientEndpoint(), uri, b.Region, UploadExpires, ctype,
			map[string]string{"partNumber": strconv.FormatInt(i, 10), "uploadId": result.UploadID}))
	}
	// Multipart rows get a much longer lease than single-PUT intents:
	// a 9 GiB multipart takes ~17 min on these disks (~10 min uploading
	// parts + ~7 min server-side concatenation), which already exceeds
	// the 15-min intent lease — observed 2026-12-17, /api/complete then
	// 410s even though the object exists. The per-part presigned URLs
	// stay at 15 min; only the DB lease is longer.
	now := time.Now().Unix()
	expires := now + MultipartLeaseSeconds
	if err := store.CreateFile(&fileRecord{FileRow: FileRow{
		ID: fid, Name: name, Size: size, SHA256: sha, ContentType: ctype,
		Backend: b.Name, Bucket: b.Bucket, ObjKey: key, Status: "multipart",
		CreatedAt: now, Version: 1,
	}, ExpiresAt: &expires}); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	recordAudit(AuditEntry{Action: "multipart-start", FileID: fid, Name: name,
		Backend: b.Name, ObjKey: key, Result: "ok",
		Detail: fmt.Sprintf(`{"size":%d,"parts":%d}`, size, parts)})
	writeJSON(w, http.StatusOK, map[string]any{
		"file_id": fid, "upload_id": result.UploadID, "part_urls": urls,
		"howto": "PUT each part to its URL, collect ETags, then complete via the S3 CompleteMultipartUpload call (client-side; see MVP-DESIGN.md)"})
}

// purgeOne permanently deletes one trashed file, in the order that
// cannot lose track of it:
//
//  1. ClaimForPurge atomically moves deleted -> purging (exactly one
//     concurrent claimer wins; the losers see ErrWrongState).
//  2. DELETE the remote object (200/204/404 all count as gone).
//  3. HEAD the object, up to 3 tries 1s apart (U3's eventual
//     consistency), and require 404 before proceeding.
//  4. FinishPurge deletes the DB row and writes the audit entry in
//     one transaction, then the entry goes to the audit file too.
//
// Any failure rolls the row back to 'deleted' (UnclaimPurge) so the
// file stays in trash and the purge can be retried — the row is
// never deleted while the object might still exist, and the object
// is never deleted without a row tracking it.
func purgeOne(id string) (fileRecord, error) {
	var zero fileRecord
	f, err := store.ClaimForPurge(id)
	if err != nil {
		return zero, err
	}
	fail := func(err error) (fileRecord, error) {
		store.UnclaimPurge(id)
		recordAudit(AuditEntry{Action: "purge", FileID: id, Name: f.Name,
			Backend: f.Backend, ObjKey: f.ObjKey, Result: "failed", Error: err.Error()})
		return zero, err
	}
	b, err := store.BackendByName(f.Backend)
	backendMissing := false
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			// The backend was retired from the config (e.g. Garage,
			// retired 2026-12-17 with its bucket verified empty).
			// There is no endpoint to delete from or verify against,
			// so the object is unreachable through FreePool; the
			// purge finishes the bookkeeping and records that the
			// backend was missing, so it stays visible in the audit
			// log. This only triggers when the backend is entirely
			// absent from the config — a backend that merely
			// answers slowly still goes through DELETE + HEAD.
			backendMissing = true
		} else {
			return fail(err)
		}
	}
	if !backendMissing {
		ak, sk := backendCreds(f.Backend)
		if ak == "" {
			return fail(fmt.Errorf("no credentials for %s", f.Backend))
		}
		code, _, _, err := signedRequest(ak, sk, "DELETE", b.Endpoint, s3URI(f.Bucket, f.ObjKey), "", b.Region, nil, "")
		if err != nil {
			return fail(err)
		}
		if code != 200 && code != 204 && code != 404 {
			return fail(fmt.Errorf("DELETE on %s returned %d", f.Backend, code))
		}
		gone := false
		for i := 0; i < 3; i++ {
			code, _, _, err := signedRequest(ak, sk, "HEAD", b.Endpoint, s3URI(f.Bucket, f.ObjKey), "", b.Region, nil, "")
			if err == nil && code == 404 {
				gone = true
				break
			}
			time.Sleep(time.Second)
		}
		if !gone {
			return fail(fmt.Errorf("object still present on %s after DELETE", f.Backend))
		}
	}
	detail := fmt.Sprintf(`{"size":%d}`, f.Size)
	if backendMissing {
		detail = fmt.Sprintf(`{"size":%d,"backend_missing":true}`, f.Size)
	}
	entry := AuditEntry{Action: "purge", FileID: id, Name: f.Name,
		Backend: f.Backend, ObjKey: f.ObjKey, Result: "ok", Detail: detail}
	if err := store.FinishPurge(id, entry); err != nil {
		// The object is already gone but the row is still tracked
		// as 'purging': roll it back to trash rather than lose the
		// record — reconcile will surface it as a missing object
		// and the purge can be retried (DELETE is idempotent).
		store.UnclaimPurge(id)
		recordAudit(AuditEntry{Action: "purge", FileID: id, Name: f.Name,
			Backend: f.Backend, ObjKey: f.ObjKey, Result: "failed",
			Error: "FinishPurge: " + err.Error()})
		return zero, err
	}
	writeAuditFile(entry)
	return *f, nil
}

type purgeResult struct {
	ID    string `json:"id"`
	Name  string `json:"name,omitempty"`
	Error string `json:"error,omitempty"`
}

// purgeAll purges every trashed file, one by one, and returns the
// per-file outcome. Failures stay in trash.
func purgeAll() (purged []purgeResult, failed []purgeResult) {
	trash, err := store.ListFiles(true)
	if err != nil {
		return nil, []purgeResult{{Error: err.Error()}}
	}
	for _, f := range trash {
		rec, err := purgeOne(f.ID)
		if err != nil {
			failed = append(failed, purgeResult{ID: f.ID, Name: f.Name, Error: err.Error()})
			continue
		}
		purged = append(purged, purgeResult{ID: rec.ID, Name: rec.Name})
	}
	if purged == nil {
		purged = []purgeResult{}
	}
	if failed == nil {
		failed = []purgeResult{}
	}
	return purged, failed
}

// handleReconcile now does real reconciliation work (serialized by
// reconcileMu, shared with purge-all):
//
//  1. Expire stale intents, recount usage.
//  2. HEAD-check every completed row's object; missing objects are
//     reported, never deleted.
//  3. Physically purge trash older than 7 days via purgeOne, with
//     the full safety sequence and audit entries.
//  4. List every backend's objects; keys no DB row references are
//     orphans — reported only, never auto-deleted.
func handleReconcile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !requireAuth(w, r) {
		return
	}
	reconcileMu.Lock()
	defer reconcileMu.Unlock()
	now := time.Now().Unix()
	expired, err := store.ExpireIntents(now)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Redis keeps usage in counters; re-derive them from the rows so
	// any drift self-heals. SQL stores treat this as a no-op.
	store.RecountUsage()

	type missingEntry struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Backend string `json:"backend"`
		Key     string `json:"key"`
	}
	type orphanEntry struct {
		Backend string `json:"backend"`
		Key     string `json:"key"`
	}
	var missing []missingEntry
	var orphans []orphanEntry
	backends, err := store.ListBackends()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	for _, b := range backends {
		rows, err := store.ListBackendFiles(b.Name)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		known := map[string]bool{}
		for _, f := range rows {
			known[f.ObjKey] = true
			if f.Status != "completed" {
				continue
			}
			ak, sk := backendCreds(b.Name)
			if ak == "" {
				missing = append(missing, missingEntry{ID: f.ID, Name: f.Name, Backend: b.Name, Key: f.ObjKey})
				continue
			}
			code, _, _, err := signedRequest(ak, sk, "HEAD", b.Endpoint, s3URI(f.Bucket, f.ObjKey), "", b.Region, nil, "")
			if err != nil || code != 200 {
				missing = append(missing, missingEntry{ID: f.ID, Name: f.Name, Backend: b.Name, Key: f.ObjKey})
			}
		}
		keys, err := listBackendObjects(b)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		for _, k := range keys {
			if !known[k] {
				orphans = append(orphans, orphanEntry{Backend: b.Name, Key: k})
			}
		}
	}
	cands, err := store.TrashCandidates(now - trashRetentionSeconds())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var purged, purgeFailed []purgeResult
	for _, c := range cands {
		rec, err := purgeOne(c.ID)
		if err != nil {
			purgeFailed = append(purgeFailed, purgeResult{ID: c.ID, Name: c.Name, Error: err.Error()})
			continue
		}
		purged = append(purged, purgeResult{ID: rec.ID, Name: rec.Name})
	}
	if missing == nil {
		missing = []missingEntry{}
	}
	if orphans == nil {
		orphans = []orphanEntry{}
	}
	if purged == nil {
		purged = []purgeResult{}
	}
	if purgeFailed == nil {
		purgeFailed = []purgeResult{}
	}
	recordAudit(AuditEntry{Action: "reconcile", Result: "ok",
		Detail: fmt.Sprintf(`{"expired_intents":%d,"missing":%d,"orphans":%d,"purged":%d,"purge_failed":%d}`,
			expired, len(missing), len(orphans), len(purged), len(purgeFailed))})
	writeJSON(w, http.StatusOK, map[string]any{
		"expired_intents": expired,
		"missing":         missing,
		"orphans":         orphans,
		"purged":          purged,
		"purge_failed":    purgeFailed,
		"note":            fmt.Sprintf("missing objects are reported, never deleted; orphan objects are reported, never auto-deleted; trash older than %d days is physically purged", getSettings().TrashRetentionDays)})
}

// handleAudit serves GET /api/audit?limit=100&action=purge — the
// newest audit entries first. limit defaults to 100, clamped to
// 1..500.
func handleAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !requireAuth(w, r) {
		return
	}
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 500 {
		limit = 500
	}
	entries, err := store.ListAudit(limit, r.URL.Query().Get("action"))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if entries == nil {
		entries = []AuditEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries, "limit": limit})
}

// handleFileByID serves /api/files/<id> (DELETE = soft-delete),
// /api/files/<id>/restore (POST), /api/files/<id>/purge (POST =
// permanent delete, trash only) and /api/files/purge-all (POST =
// empty the trash).
func handleFileByID(w http.ResponseWriter, r *http.Request) {
	if !requireAuth(w, r) {
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/files/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	// Empty the trash: purge every trashed file, report per-file
	// outcomes. Serialized with reconcile by the same mutex.
	if len(parts) == 1 && parts[0] == "purge-all" && r.Method == http.MethodPost {
		reconcileMu.Lock()
		purged, failed := purgeAll()
		reconcileMu.Unlock()
		recordAudit(AuditEntry{Action: "purge-all", Result: "ok",
			Detail: fmt.Sprintf(`{"purged":%d,"failed":%d}`, len(purged), len(failed))})
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "purged": purged, "failed": failed})
		return
	}
	if len(parts) == 2 && parts[1] == "purge" && r.Method == http.MethodPost {
		fid := parts[0]
		// A live file is a 409 up front. A missing row is NOT a 404
		// here: it means the file was already purged (the row is
		// deleted by a successful purge), so purgeOne runs and its
		// ErrNotFound maps to 409 already_purged below.
		if f, err := store.GetFile(fid); err == nil && f.Status != "deleted" {
			writeErr(w, http.StatusConflict, "file is not in trash")
			return
		}
		rec, err := purgeOne(fid)
		if err != nil {
			if errors.Is(err, ErrNotFound) || errors.Is(err, ErrWrongState) {
				// Lost the race: re-read to say what happened.
				if _, gerr := store.GetFile(fid); gerr != nil {
					writeJSON(w, http.StatusConflict, map[string]any{
						"error": "already purged", "already_purged": true})
					return
				}
				writeErr(w, http.StatusConflict, "purge no longer applies (state changed)")
				return
			}
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "file_id": rec.ID, "purged": true})
		return
	}
	if len(parts) == 1 && r.Method == http.MethodDelete {
		fid := parts[0]
		f, err := store.GetFile(fid)
		if err != nil {
			writeErr(w, http.StatusNotFound, "file not found")
			return
		}
		if f.Status == "deleted" {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "already_deleted": true})
			return
		}
		if err := store.SoftDelete(fid, time.Now().Unix()); err != nil {
			if errors.Is(err, ErrWrongState) {
				writeErr(w, http.StatusConflict, "only completed files can be deleted")
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		recordAudit(AuditEntry{Action: "delete", FileID: fid, Name: f.Name,
			Backend: f.Backend, ObjKey: f.ObjKey, Result: "ok"})
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "file_id": fid, "trashed": true,
			"note": fmt.Sprintf("remote object kept for %d days; restore via POST /api/files/<id>/restore", getSettings().TrashRetentionDays)})
		return
	}
	if len(parts) == 2 && parts[1] == "restore" && r.Method == http.MethodPost {
		fid := parts[0]
		f, err := store.GetFile(fid)
		if err != nil {
			writeErr(w, http.StatusNotFound, "file not found")
			return
		}
		if f.Status != "deleted" {
			writeErr(w, http.StatusConflict, "file is not in trash")
			return
		}
		if err := store.Restore(fid); err != nil {
			if errors.Is(err, ErrWrongState) {
				writeErr(w, http.StatusConflict, "file is not in trash")
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		recordAudit(AuditEntry{Action: "restore", FileID: fid, Name: f.Name,
			Backend: f.Backend, ObjKey: f.ObjKey, Result: "ok"})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "file_id": fid})
		return
	}
	writeErr(w, http.StatusNotFound, "not found")
}
