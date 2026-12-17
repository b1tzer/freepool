package main

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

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

func requireAuth(w http.ResponseWriter, r *http.Request) bool {
	if !authed(r) {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return false
	}
	return true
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
	rows, err := db.Query("SELECT name, endpoint, bucket, region, capacity_bytes FROM backends")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var all []Backend
	for rows.Next() {
		var b Backend
		if err := rows.Scan(&b.Name, &b.Endpoint, &b.Bucket, &b.Region, &b.CapacityBytes); err != nil {
			rows.Close()
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		all = append(all, b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Materialize first: with MaxOpenConns(1), querying usage while
	// the rows cursor is still open deadlocks on the one connection.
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
		used, _ := backendUsage(db, b.Name)
		reserved, _ := backendReserved(db, b.Name)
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
	writeJSON(w, http.StatusOK, map[string]any{"backends": out, "write_stop_fraction": WriteStopFraction})
}

func handleFiles(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !requireAuth(w, r) {
		return
	}
	// ?trash=1 lists soft-deleted files (7-day trash) for restore;
	// default lists live files only. Both read SQLite, never S3.
	trash := r.URL.Query().Get("trash") == "1"
	query := "SELECT id,name,size,content_type,backend,bucket,obj_key,status,created_at,version,deleted_at " +
		"FROM files WHERE status != 'deleted' AND deleted_at IS NULL " +
		"ORDER BY created_at DESC LIMIT 200"
	if trash {
		query = "SELECT id,name,size,content_type,backend,bucket,obj_key,status,created_at,version,deleted_at " +
			"FROM files WHERE status='deleted' AND deleted_at IS NOT NULL " +
			"ORDER BY deleted_at DESC LIMIT 200"
	}
	rows, err := db.Query(query)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	var out []FileRow
	for rows.Next() {
		var f FileRow
		var deletedAt sql.NullInt64
		if err := rows.Scan(&f.ID, &f.Name, &f.Size, &f.ContentType, &f.Backend, &f.Bucket, &f.ObjKey, &f.Status, &f.CreatedAt, &f.Version, &deletedAt); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if deletedAt.Valid {
			v := deletedAt.Int64
			f.DeletedAt = &v
		}
		out = append(out, f)
	}
	if out == nil {
		out = []FileRow{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": out, "trash": trash})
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
	var backendName, bucket, key string
	err := db.QueryRow(
		"SELECT backend,bucket,obj_key FROM files "+
			"WHERE id=? AND status='completed'", fid).Scan(&backendName, &bucket, &key)
	if err != nil {
		writeErr(w, http.StatusNotFound, "file not found")
		return
	}
	b, err := backendByName(db, backendName)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	ak, sk := backendCreds(backendName)
	if ak == "" {
		writeErr(w, http.StatusInternalServerError, "no credentials for "+backendName)
		return
	}
	url := presignURL(ak, sk, "GET", b.Endpoint, s3URI(bucket, key), b.Region, DownloadExpires, "", nil)
	writeJSON(w, http.StatusOK, map[string]any{"url": url, "expires_in": DownloadExpires})
}

func handleDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !requireAuth(w, r) {
		return
	}
	fid := r.URL.Query().Get("id")
	var backendName, bucket, key, ctype string
	err := db.QueryRow(
		"SELECT backend,bucket,obj_key,content_type FROM files "+
			"WHERE id=? AND status='completed'", fid).Scan(&backendName, &bucket, &key, &ctype)
	if err != nil {
		writeErr(w, http.StatusNotFound, "file not found")
		return
	}
	b, err := backendByName(db, backendName)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	ak, sk := backendCreds(backendName)
	if ak == "" {
		writeErr(w, http.StatusInternalServerError, "no credentials for "+backendName)
		return
	}
	url := presignURL(ak, sk, "GET", b.Endpoint, s3URI(bucket, key), b.Region, DownloadExpires, "", nil)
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
	if name == "" || size <= 0 {
		writeErr(w, http.StatusBadRequest, "name and size required")
		return
	}
	if size > MaxSinglePut {
		writeErr(w, http.StatusBadRequest, "over 5 GiB single-PUT limit; use multipart")
		return
	}
	// Dedup by content hash: same bytes already stored -> reference it
	// instead of uploading (and charging) a second copy.
	if sha != "" {
		var id, backendName, bucket, key string
		err := db.QueryRow(
			"SELECT id,backend,bucket,obj_key FROM files "+
				"WHERE sha256=? AND size=? AND status='completed' AND deleted_at IS NULL LIMIT 1",
			sha, size).Scan(&id, &backendName, &bucket, &key)
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]any{
				"file_id": id, "backend": backendName, "bucket": bucket, "key": key,
				"dedup": true, "howto": "already stored; no upload needed"})
			return
		}
	}
	b, err := pickBackend(db, size)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if b == nil {
		writeErr(w, 507, "no backend has room (85% write-stop)")
		return
	}
	ak, sk := backendCreds(b.Name)
	if ak == "" {
		writeErr(w, http.StatusInternalServerError, "no credentials for "+b.Name)
		return
	}
	fid := randomID()
	key := fid + "/" + encodeName(name)
	url := presignURL(ak, sk, "PUT", b.Endpoint, s3URI(b.Bucket, key), b.Region, UploadExpires, ctype, nil)
	now := time.Now().Unix()
	if _, err := db.Exec(
		"INSERT INTO files VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)",
		fid, name, size, sha, ctype, b.Name, b.Bucket, key, "initiated", now, 1, now+UploadExpires, nil); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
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
	var backendName, bucket, key string
	var size int64
	var expiresAt sql.NullInt64
	var status string
	err = db.QueryRow(
		"SELECT backend,bucket,obj_key,size,expires_at,status FROM files WHERE id=?",
		fid).Scan(&backendName, &bucket, &key, &size, &expiresAt, &status)
	if err != nil {
		writeErr(w, http.StatusNotFound, "file not found")
		return
	}
	if status == "completed" {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "file_id": fid, "already_completed": true})
		return
	}
	if expiresAt.Valid && expiresAt.Int64 < time.Now().Unix() {
		db.Exec("UPDATE files SET status='expired' WHERE id=?", fid)
		writeErr(w, http.StatusGone, "intent expired; request a new upload-intent")
		return
	}
	if verifyOnComplete {
		b, err := backendByName(db, backendName)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		ak, sk := backendCreds(backendName)
		code, headers, _, err := signedRequest(ak, sk, "HEAD", b.Endpoint, s3URI(bucket, key), "", b.Region, nil, "")
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		if code != 200 {
			writeErr(w, http.StatusBadGateway, fmt.Sprintf("object not found on %s (HEAD %d); upload may have failed or not finished", backendName, code))
			return
		}
		// Size must match the intent; a partial upload must not publish.
		if cl := headers.Get("Content-Length"); cl != "" {
			if n, _ := strconv.ParseInt(cl, 10, 64); n != size {
				writeErr(w, http.StatusBadGateway, fmt.Sprintf("size mismatch: intent %d bytes, remote %d bytes", size, n))
				return
			}
		}
	}
	if _, err := db.Exec("UPDATE files SET status='completed', expires_at=NULL WHERE id=?", fid); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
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
	if name == "" || size <= 0 || parts < 2 {
		writeErr(w, http.StatusBadRequest, "name, size, parts>=2 required")
		return
	}
	b, err := pickBackend(db, size)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if b == nil {
		writeErr(w, 507, "no backend has room (85% write-stop)")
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
		urls = append(urls, presignURL(ak, sk, "PUT", b.Endpoint, uri, b.Region, UploadExpires, ctype,
			map[string]string{"partNumber": strconv.FormatInt(i, 10), "uploadId": result.UploadID}))
	}
	// Multipart rows get a much longer lease than single-PUT intents:
	// a 9 GiB multipart takes ~17 min on these disks (~10 min uploading
	// parts + ~7 min server-side concatenation), which already exceeds
	// the 15-min intent lease — observed 2026-12-17, /api/complete then
	// 410s even though the object exists. The per-part presigned URLs
	// stay at 15 min; only the DB lease is longer.
	now := time.Now().Unix()
	if _, err := db.Exec(
		"INSERT INTO files VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)",
		fid, name, size, sha, ctype, b.Name, b.Bucket, key, "multipart", now, 1, now+MultipartLeaseSeconds, nil); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"file_id": fid, "upload_id": result.UploadID, "part_urls": urls,
		"howto": "PUT each part to its URL, collect ETags, then complete via the S3 CompleteMultipartUpload call (client-side; see MVP-DESIGN.md)"})
}

func handleReconcile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !requireAuth(w, r) {
		return
	}
	// Daily job: expire stale intents, list trash candidates past 7 days.
	// It never deletes remote objects itself; physical deletion is a
	// separate, confirmed step.
	now := time.Now().Unix()
	res, err := db.Exec(
		"UPDATE files SET status='expired' WHERE status IN ('initiated','multipart') "+
			"AND expires_at IS NOT NULL AND expires_at < ?", now)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	expired, _ := res.RowsAffected()
	rows, err := db.Query(
		"SELECT id,name,size,backend,bucket,obj_key,deleted_at FROM files "+
			"WHERE status='deleted' AND deleted_at IS NOT NULL AND deleted_at < ?",
		now-TrashRetentionSeconds)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	defer rows.Close()
	type trash struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Size      int64  `json:"size"`
		Backend   string `json:"backend"`
		Bucket    string `json:"bucket"`
		Key       string `json:"key"`
		DeletedAt int64  `json:"deleted_at"`
	}
	var trashList []trash
	for rows.Next() {
		var t trash
		if err := rows.Scan(&t.ID, &t.Name, &t.Size, &t.Backend, &t.Bucket, &t.Key, &t.DeletedAt); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		trashList = append(trashList, t)
	}
	if trashList == nil {
		trashList = []trash{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"expired_intents":                 expired,
		"trash_ready_for_physical_delete": trashList,
		"note":                            "orphan objects (in bucket, not in DB) are not auto-deleted; list the bucket and confirm first"})
}

// handleFileByID serves /api/files/<id> (DELETE = soft-delete) and
// /api/files/<id>/restore (POST).
func handleFileByID(w http.ResponseWriter, r *http.Request) {
	if !requireAuth(w, r) {
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/files/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 1 && r.Method == http.MethodDelete {
		fid := parts[0]
		var status string
		err := db.QueryRow("SELECT status FROM files WHERE id=?", fid).Scan(&status)
		if err != nil {
			writeErr(w, http.StatusNotFound, "file not found")
			return
		}
		if status == "deleted" {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "already_deleted": true})
			return
		}
		if _, err := db.Exec("UPDATE files SET status='deleted', deleted_at=? WHERE id=?", time.Now().Unix(), fid); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "file_id": fid, "trashed": true,
			"note": "remote object kept for 7 days; restore via POST /api/files/<id>/restore"})
		return
	}
	if len(parts) == 2 && parts[1] == "restore" && r.Method == http.MethodPost {
		fid := parts[0]
		var status string
		err := db.QueryRow("SELECT status FROM files WHERE id=?", fid).Scan(&status)
		if err != nil {
			writeErr(w, http.StatusNotFound, "file not found")
			return
		}
		if status != "deleted" {
			writeErr(w, http.StatusBadRequest, "file is not in trash")
			return
		}
		if _, err := db.Exec("UPDATE files SET status='completed', deleted_at=NULL WHERE id=?", fid); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "file_id": fid})
		return
	}
	writeErr(w, http.StatusNotFound, "not found")
}
