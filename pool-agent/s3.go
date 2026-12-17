package main

// S3 object handlers for the pool agent: PUT/GET/HEAD/DELETE object
// plus the multipart upload flow (CreateMultipartUpload, UploadPart,
// CompleteMultipartUpload, AbortMultipartUpload) and ListObjectsV2
// (added 2026-12-17 so FreePool's /api/reconcile can enumerate a
// backend and find orphan objects; FreePool's file list still comes
// from its metadata store, never from a backend).
//
// Every object is one complete file on disk: the object key maps to
// exactly one file under the pool directory (ETag and Content-Type in
// xattrs). Multipart parts are staged under .uploads/<id>/ and only
// become an object when CompleteMultipartUpload concatenates them
// into one whole file.

import (
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

func writeS3Error(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>`)
	b.WriteString("<Error><Code>")
	xml.EscapeText(&b, []byte(code))
	b.WriteString("</Code><Message>")
	xml.EscapeText(&b, []byte(message))
	b.WriteString("</Message></Error>")
	w.Write([]byte(b.String()))
}

func xmlEscape(s string) string {
	var b strings.Builder
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

// objectPath resolves a decoded object key to its on-disk path.
// Keys are fid/name; traversal, empty segments and the reserved
// .uploads namespace are rejected.
func (s *server) objectPath(bucket, key string) (string, error) {
	if bucket != s.cfg.bucket {
		return "", fmt.Errorf("no such bucket")
	}
	if key == "" {
		return "", fmt.Errorf("empty key")
	}
	if strings.ContainsRune(key, 0) {
		return "", fmt.Errorf("invalid key")
	}
	segs := strings.Split(key, "/")
	for i, seg := range segs {
		if seg == "" || seg == ".." {
			return "", fmt.Errorf("invalid key")
		}
		if i == 0 && seg == ".uploads" {
			return "", fmt.Errorf("reserved key")
		}
	}
	return filepath.Join(s.cfg.dir, filepath.FromSlash(key)), nil
}

// decodedKey returns the object key as Go decoded it from the request
// path (bucket prefix removed). FreePool double-encodes key segments
// when signing, so the decoded form is exactly the key FreePool
// recorded in its metadata.
func decodedKey(r *http.Request, bucket string) (string, error) {
	prefix := "/" + bucket + "/"
	p := r.URL.Path
	if !strings.HasPrefix(p, prefix) {
		return "", fmt.Errorf("bad path")
	}
	return strings.TrimPrefix(p, prefix), nil
}

// bodyHashCheck compares a streamed body's sha256 against the claimed
// x-amz-content-sha256 header when the claim is a hex digest.
// "UNSIGNED-PAYLOAD" and absent values skip the check.
func bodyHashCheck(r *http.Request, actualHex string) error {
	claimed := r.Header.Get("X-Amz-Content-Sha256")
	if claimed == "" || claimed == "UNSIGNED-PAYLOAD" {
		return nil
	}
	if len(claimed) != 64 {
		return fmt.Errorf("malformed X-Amz-Content-Sha256")
	}
	if !strings.EqualFold(claimed, actualHex) {
		return fmt.Errorf("payload hash mismatch")
	}
	return nil
}

func (s *server) handleS3(w http.ResponseWriter, r *http.Request) {
	p := strings.TrimPrefix(r.URL.EscapedPath(), "/")
	if p == "" {
		writeS3Error(w, http.StatusNotFound, "NoSuchBucket", "no bucket in path")
		return
	}
	parts := strings.SplitN(p, "/", 2)
	bucket := parts[0]
	if bucket != s.cfg.bucket {
		writeS3Error(w, http.StatusNotFound, "NoSuchBucket", "unknown bucket")
		return
	}
	// The key for the filesystem is the decoded path (FreePool
	// double-encodes key segments when signing, so the decoded form
	// is exactly the key recorded in its metadata).
	var key string
	if len(parts) == 2 {
		dk, err := decodedKey(r, bucket)
		if err != nil {
			writeS3Error(w, http.StatusBadRequest, "InvalidKey", err.Error())
			return
		}
		key = dk
	}
	q := r.URL.Query()
	_, hasUploads := q["uploads"]
	_, hasUploadID := q["uploadId"]
	_, hasPart := q["partNumber"]

	switch {
	case r.Method == http.MethodPost && hasUploads && !hasUploadID:
		s.handleCreateMultipart(w, r, bucket, key)
	case r.Method == http.MethodPost && hasUploadID:
		s.handleCompleteMultipart(w, r, bucket, key)
	case r.Method == http.MethodPut && hasPart && hasUploadID:
		s.handleUploadPart(w, r, bucket, key)
	case r.Method == http.MethodDelete && hasUploadID:
		s.handleAbortMultipart(w, r, bucket, key)
	case r.Method == http.MethodPut:
		s.handlePutObject(w, r, bucket, key)
	case r.Method == http.MethodGet && key == "":
		s.handleListObjects(w, r, bucket)
	case r.Method == http.MethodGet && key != "":
		s.handleGetObject(w, r, bucket, key, false)
	case r.Method == http.MethodHead && key != "":
		s.handleGetObject(w, r, bucket, key, true)
	case r.Method == http.MethodDelete:
		s.handleDeleteObject(w, r, bucket, key)
	default:
		writeS3Error(w, http.StatusNotImplemented, "NotImplemented", "operation not supported by this store")
	}
}

// --- single-part object operations ---

func (s *server) handlePutObject(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if err := s.verifyAuth(r); err != nil {
		writeS3Error(w, http.StatusForbidden, "AccessDenied", err.Error())
		return
	}
	path, err := s.objectPath(bucket, key)
	if err != nil {
		writeS3Error(w, http.StatusBadRequest, "InvalidKey", err.Error())
		return
	}
	ctype := r.Header.Get("Content-Type")
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	size := r.ContentLength
	if !s.admit(size) {
		writeS3Error(w, http.StatusForbidden, "QuotaExceeded", "pool quota or disk reserve exceeded")
		return
	}
	admitted := size
	if admitted < 0 {
		admitted = 0
	}
	fail := func() {
		s.releaseReserved(admitted)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		fail()
		writeS3Error(w, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	tmp := filepath.Join(filepath.Dir(path), ".tmp-"+randomHex(8))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0644)
	if err != nil {
		fail()
		writeS3Error(w, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	md5h, sha256h := md5.New(), sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(f, md5h, sha256h), r.Body)
	if copyErr == nil {
		if size >= 0 && written != size {
			copyErr = fmt.Errorf("short read: got %d, expected %d", written, size)
		}
	}
	if copyErr == nil {
		copyErr = bodyHashCheck(r, hex.EncodeToString(sha256h.Sum(nil)))
	}
	if copyErr == nil && size < 0 && s.cfg.capacity > 0 &&
		s.used.Load()+written > s.cfg.capacity {
		copyErr = fmt.Errorf("pool quota exceeded")
	}
	if copyErr != nil {
		f.Close()
		os.Remove(tmp)
		fail()
		if strings.Contains(copyErr.Error(), "quota") {
			writeS3Error(w, http.StatusForbidden, "QuotaExceeded", copyErr.Error())
		} else {
			writeS3Error(w, http.StatusBadRequest, "BadDigest", copyErr.Error())
		}
		return
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		fail()
		writeS3Error(w, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	f.Close()
	etag := hex.EncodeToString(md5h.Sum(nil))
	if err := setXattr(tmp, xattrETag, etag); err != nil {
		os.Remove(tmp)
		fail()
		writeS3Error(w, http.StatusInternalServerError, "InternalError", "xattr: "+err.Error())
		return
	}
	if err := setXattr(tmp, xattrCT, ctype); err != nil {
		os.Remove(tmp)
		fail()
		writeS3Error(w, http.StatusInternalServerError, "InternalError", "xattr: "+err.Error())
		return
	}
	var oldSize int64
	if fi, err := os.Stat(path); err == nil {
		oldSize = fi.Size()
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		fail()
		writeS3Error(w, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	s.commitReserved(admitted, written, oldSize)
	w.Header().Set("ETag", `"`+etag+`"`)
	w.WriteHeader(http.StatusOK)
}

// parseRange parses a single "bytes=start-end" or "bytes=start-"
// range. Suffix ranges are not supported.
func parseRange(h string, size int64) (start, end int64, ok bool) {
	if !strings.HasPrefix(h, "bytes=") {
		return 0, 0, false
	}
	spec := strings.TrimPrefix(h, "bytes=")
	parts := strings.SplitN(spec, "-", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	if parts[0] == "" {
		return 0, 0, false
	}
	start, err := strconv.ParseInt(strings.TrimSpace(parts[0]), 10, 64)
	if err != nil || start < 0 {
		return 0, 0, false
	}
	if strings.TrimSpace(parts[1]) == "" {
		end = size - 1
	} else {
		end, err = strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
		if err != nil || end < start {
			return 0, 0, false
		}
	}
	if start >= size {
		return 0, 0, false
	}
	if end >= size {
		end = size - 1
	}
	return start, end, true
}

func (s *server) handleGetObject(w http.ResponseWriter, r *http.Request, bucket, key string, headOnly bool) {
	if err := s.verifyAuth(r); err != nil {
		writeS3Error(w, http.StatusForbidden, "AccessDenied", err.Error())
		return
	}
	path, err := s.objectPath(bucket, key)
	if err != nil {
		writeS3Error(w, http.StatusBadRequest, "InvalidKey", err.Error())
		return
	}
	f, err := os.Open(path)
	if err != nil {
		writeS3Error(w, http.StatusNotFound, "NoSuchKey", "object not found")
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		writeS3Error(w, http.StatusNotFound, "NoSuchKey", "object not found")
		return
	}
	etag, _ := getXattr(path, xattrETag)
	ctype, _ := getXattr(path, xattrCT)
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Accept-Ranges", "bytes")
	if etag != "" {
		w.Header().Set("ETag", `"`+etag+`"`)
	}
	size := fi.Size()
	if !headOnly {
		if rh := r.Header.Get("Range"); rh != "" {
			start, end, ok := parseRange(rh, size)
			if !ok {
				writeS3Error(w, http.StatusRequestedRangeNotSatisfiable, "InvalidRange", "range not satisfiable")
				return
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
			w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
			w.WriteHeader(http.StatusPartialContent)
			f.Seek(start, io.SeekStart)
			io.CopyN(w, f, end-start+1)
			return
		}
	}
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)
	if !headOnly {
		io.Copy(w, f)
	}
}

func (s *server) handleDeleteObject(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if err := s.verifyAuth(r); err != nil {
		writeS3Error(w, http.StatusForbidden, "AccessDenied", err.Error())
		return
	}
	path, err := s.objectPath(bucket, key)
	if err != nil {
		writeS3Error(w, http.StatusBadRequest, "InvalidKey", err.Error())
		return
	}
	var oldSize int64
	if fi, err := os.Stat(path); err == nil {
		oldSize = fi.Size()
	}
	// S3 DELETE is idempotent: removing a missing object still
	// returns 204.
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		writeS3Error(w, http.StatusInternalServerError, "InternalError", err.Error())
		return
	} else if err == nil {
		s.used.Add(-oldSize)
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- multipart upload ---

type uploadMeta struct {
	Bucket      string `json:"bucket"`
	Key         string `json:"key"`
	ContentType string `json:"content_type"`
}

func (s *server) uploadDir(id string) string {
	return filepath.Join(s.cfg.dir, ".uploads", id)
}

// readSmallBody reads a request body that must be small (complete /
// create calls), verifying it against the claimed payload hash when
// the claim is a hex digest.
func readSmallBody(r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if err := bodyHashCheck(r, sha256Hex(body)); err != nil {
		return nil, err
	}
	return body, nil
}

func (s *server) handleCreateMultipart(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if err := s.verifyAuth(r); err != nil {
		writeS3Error(w, http.StatusForbidden, "AccessDenied", err.Error())
		return
	}
	if _, err := readSmallBody(r); err != nil {
		writeS3Error(w, http.StatusBadRequest, "BadDigest", err.Error())
		return
	}
	if _, err := s.objectPath(bucket, key); err != nil {
		writeS3Error(w, http.StatusBadRequest, "InvalidKey", err.Error())
		return
	}
	ctype := r.Header.Get("Content-Type")
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	id := randomHex(16)
	dir := s.uploadDir(id)
	if err := os.MkdirAll(dir, 0755); err != nil {
		writeS3Error(w, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	meta, _ := json.Marshal(uploadMeta{Bucket: bucket, Key: key, ContentType: ctype})
	if err := os.WriteFile(filepath.Join(dir, "meta.json"), meta, 0644); err != nil {
		os.RemoveAll(dir)
		writeS3Error(w, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><InitiateMultipartUploadResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Bucket>%s</Bucket><Key>%s</Key><UploadId>%s</UploadId></InitiateMultipartUploadResult>`,
		xmlEscape(bucket), xmlEscape(key), id)
}

func (s *server) handleUploadPart(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if err := s.verifyAuth(r); err != nil {
		writeS3Error(w, http.StatusForbidden, "AccessDenied", err.Error())
		return
	}
	q := r.URL.Query()
	uploadID := q.Get("uploadId")
	partNo, err := strconv.Atoi(q.Get("partNumber"))
	if err != nil || partNo < 1 || partNo > 10000 || uploadID == "" {
		writeS3Error(w, http.StatusBadRequest, "InvalidPart", "bad partNumber or uploadId")
		return
	}
	dir := s.uploadDir(uploadID)
	if _, err := os.Stat(filepath.Join(dir, "meta.json")); err != nil {
		writeS3Error(w, http.StatusNotFound, "NoSuchUpload", "upload not found")
		return
	}
	// Parts only need disk room (FreePool's control plane already
	// accounts multipart reservations); the capacity check happens
	// at CompleteMultipartUpload.
	if _, avail, err := diskStats(s.cfg.dir); err == nil && avail-r.ContentLength < s.cfg.minFree {
		writeS3Error(w, http.StatusForbidden, "QuotaExceeded", "disk reserve exceeded")
		return
	}
	partPath := filepath.Join(dir, strconv.Itoa(partNo))
	tmp := partPath + ".tmp-" + randomHex(8)
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0644)
	if err != nil {
		writeS3Error(w, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	md5h, sha256h := md5.New(), sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(f, md5h, sha256h), r.Body)
	if copyErr == nil {
		copyErr = bodyHashCheck(r, hex.EncodeToString(sha256h.Sum(nil)))
	}
	if copyErr != nil {
		f.Close()
		os.Remove(tmp)
		writeS3Error(w, http.StatusBadRequest, "BadDigest", copyErr.Error())
		return
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		writeS3Error(w, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	f.Close()
	etag := hex.EncodeToString(md5h.Sum(nil))
	if err := setXattr(tmp, xattrETag, etag); err != nil {
		os.Remove(tmp)
		writeS3Error(w, http.StatusInternalServerError, "InternalError", "xattr: "+err.Error())
		return
	}
	if err := os.Rename(tmp, partPath); err != nil {
		os.Remove(tmp)
		writeS3Error(w, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	w.Header().Set("ETag", `"`+etag+`"`)
	w.WriteHeader(http.StatusOK)
}

type completePart struct {
	PartNumber int    `xml:"PartNumber"`
	ETag       string `xml:"ETag"`
}

type completeRequest struct {
	XMLName xml.Name       `xml:"CompleteMultipartUpload"`
	Parts   []completePart `xml:"Part"`
}

func (s *server) handleCompleteMultipart(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if err := s.verifyAuth(r); err != nil {
		writeS3Error(w, http.StatusForbidden, "AccessDenied", err.Error())
		return
	}
	// Serialize completes/aborts per upload id (see lockUpload).
	uploadID := r.URL.Query().Get("uploadId")
	unlock := s.lockUpload(uploadID)
	defer unlock()
	body, err := readSmallBody(r)
	if err != nil {
		writeS3Error(w, http.StatusBadRequest, "BadDigest", err.Error())
		return
	}
	dir := s.uploadDir(uploadID)
	metaBytes, err := os.ReadFile(filepath.Join(dir, "meta.json"))
	if err != nil {
		writeS3Error(w, http.StatusNotFound, "NoSuchUpload", "upload not found")
		return
	}
	var meta uploadMeta
	if err := json.Unmarshal(metaBytes, &meta); err != nil {
		writeS3Error(w, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	if meta.Bucket != bucket {
		writeS3Error(w, http.StatusBadRequest, "InvalidRequest", "upload bucket mismatch")
		return
	}
	var req completeRequest
	if err := xml.Unmarshal(body, &req); err != nil {
		writeS3Error(w, http.StatusBadRequest, "MalformedXML", err.Error())
		return
	}
	if len(req.Parts) == 0 {
		writeS3Error(w, http.StatusBadRequest, "MalformedXML", "no parts given")
		return
	}
	// Parts must be assembled in ascending part-number order.
	for i := 1; i < len(req.Parts); i++ {
		if req.Parts[i].PartNumber < req.Parts[i-1].PartNumber {
			writeS3Error(w, http.StatusBadRequest, "InvalidPartOrder", "parts out of order")
			return
		}
	}
	path, err := s.objectPath(bucket, meta.Key)
	if err != nil {
		writeS3Error(w, http.StatusBadRequest, "InvalidKey", err.Error())
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		writeS3Error(w, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	tmp := filepath.Join(filepath.Dir(path), ".tmp-"+randomHex(8))
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0644)
	if err != nil {
		writeS3Error(w, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	// Final ETag = md5 of the concatenated raw part md5s, plus "-N".
	combined := md5.New()
	var total int64
	cleanup := func() {
		out.Close()
		os.Remove(tmp)
	}
	for _, p := range req.Parts {
		partPath := filepath.Join(dir, strconv.Itoa(p.PartNumber))
		partETag, err := getXattr(partPath, xattrETag)
		if err != nil {
			cleanup()
			writeS3Error(w, http.StatusBadRequest, "InvalidPart", fmt.Sprintf("part %d missing", p.PartNumber))
			return
		}
		want := strings.Trim(p.ETag, `"`)
		if !strings.EqualFold(partETag, want) {
			cleanup()
			writeS3Error(w, http.StatusBadRequest, "InvalidPart", fmt.Sprintf("part %d etag mismatch", p.PartNumber))
			return
		}
		raw, err := hex.DecodeString(partETag)
		if err != nil {
			cleanup()
			writeS3Error(w, http.StatusInternalServerError, "InternalError", err.Error())
			return
		}
		combined.Write(raw)
		pf, err := os.Open(partPath)
		if err != nil {
			cleanup()
			writeS3Error(w, http.StatusBadRequest, "InvalidPart", fmt.Sprintf("part %d missing", p.PartNumber))
			return
		}
		n, err := io.Copy(out, pf)
		pf.Close()
		if err != nil {
			cleanup()
			writeS3Error(w, http.StatusInternalServerError, "InternalError", err.Error())
			return
		}
		total += n
	}
	finalETag := hex.EncodeToString(combined.Sum(nil)) + "-" + strconv.Itoa(len(req.Parts))
	if s.cfg.capacity > 0 && s.used.Load()+total > s.cfg.capacity {
		cleanup()
		writeS3Error(w, http.StatusForbidden, "QuotaExceeded", "pool quota exceeded")
		return
	}
	if err := out.Sync(); err != nil {
		cleanup()
		writeS3Error(w, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	out.Close()
	if err := setXattr(tmp, xattrETag, finalETag); err != nil {
		os.Remove(tmp)
		writeS3Error(w, http.StatusInternalServerError, "InternalError", "xattr: "+err.Error())
		return
	}
	if err := setXattr(tmp, xattrCT, meta.ContentType); err != nil {
		os.Remove(tmp)
		writeS3Error(w, http.StatusInternalServerError, "InternalError", "xattr: "+err.Error())
		return
	}
	var oldSize int64
	if fi, err := os.Stat(path); err == nil {
		oldSize = fi.Size()
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		writeS3Error(w, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	os.RemoveAll(dir)
	s.used.Add(total - oldSize)
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><CompleteMultipartUploadResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Location>%s</Location><Bucket>%s</Bucket><Key>%s</Key><ETag>"%s"</ETag></CompleteMultipartUploadResult>`,
		xmlEscape("/"+bucket+"/"+meta.Key), xmlEscape(bucket), xmlEscape(meta.Key), finalETag)
}

func (s *server) handleAbortMultipart(w http.ResponseWriter, r *http.Request, bucket, key string) {
	if err := s.verifyAuth(r); err != nil {
		writeS3Error(w, http.StatusForbidden, "AccessDenied", err.Error())
		return
	}
	uploadID := r.URL.Query().Get("uploadId")
	unlock := s.lockUpload(uploadID)
	defer unlock()
	dir := s.uploadDir(uploadID)
	if _, err := os.Stat(filepath.Join(dir, "meta.json")); err != nil {
		writeS3Error(w, http.StatusNotFound, "NoSuchUpload", "upload not found")
		return
	}
	// The body of an abort is empty; verify its hash if claimed.
	if _, err := readSmallBody(r); err != nil {
		writeS3Error(w, http.StatusBadRequest, "BadDigest", err.Error())
		return
	}
	os.RemoveAll(dir)
	w.WriteHeader(http.StatusNoContent)
}

// --- ListObjectsV2 ---

type listObject struct {
	Key          string `xml:"Key"`
	Size         int64  `xml:"Size"`
	LastModified string `xml:"LastModified"`
}

type listBucketResult struct {
	XMLName               xml.Name     `xml:"ListBucketResult"`
	XMLNS                 string       `xml:"xmlns,attr"`
	Name                  string       `xml:"Name"`
	Prefix                string       `xml:"Prefix"`
	KeyCount              int          `xml:"KeyCount"`
	MaxKeys               int          `xml:"MaxKeys"`
	IsTruncated           bool         `xml:"IsTruncated"`
	NextContinuationToken string       `xml:"NextContinuationToken,omitempty"`
	Contents              []listObject `xml:"Contents"`
}

// handleListObjects serves GET /<bucket>?list-type=2 (ListObjectsV2).
// It walks the pool directory and returns the object keys as stored
// (relative paths with "/" separators, exactly the form FreePool
// records in its metadata). The multipart staging dir (.uploads),
// temp files (.tmp-*) and hidden files are excluded, same rule as
// initUsed. Continuation-token is the last key of the previous page;
// pagination is lexicographic by key.
func (s *server) handleListObjects(w http.ResponseWriter, r *http.Request, bucket string) {
	if err := s.verifyAuth(r); err != nil {
		writeS3Error(w, http.StatusForbidden, "AccessDenied", err.Error())
		return
	}
	q := r.URL.Query()
	if lt := q.Get("list-type"); lt != "" && lt != "2" {
		writeS3Error(w, http.StatusBadRequest, "InvalidArgument", "only list-type=2 is supported")
		return
	}
	prefix := q.Get("prefix")
	maxKeys := 1000
	if v := q.Get("max-keys"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeS3Error(w, http.StatusBadRequest, "InvalidArgument", "bad max-keys")
			return
		}
		if n > 1000 {
			n = 1000
		}
		maxKeys = n
	}
	token := q.Get("continuation-token")

	type entry struct {
		key string
		size int64
		mod  time.Time
	}
	var entries []entry
	err := filepath.WalkDir(s.cfg.dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".uploads" {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".tmp-") || strings.HasPrefix(name, ".") {
			return nil
		}
		rel, err := filepath.Rel(s.cfg.dir, path)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if prefix != "" && !strings.HasPrefix(key, prefix) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		entries = append(entries, entry{key: key, size: info.Size(), mod: info.ModTime()})
		return nil
	})
	if err != nil {
		writeS3Error(w, http.StatusInternalServerError, "InternalError", err.Error())
		return
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].key < entries[j].key })
	start := 0
	if token != "" {
		// First key strictly greater than the token.
		start = sort.Search(len(entries), func(i int) bool { return entries[i].key > token })
	}
	end := start + maxKeys
	truncated := false
	var nextToken string
	if end < len(entries) {
		truncated = true
		nextToken = entries[end-1].key
	} else {
		end = len(entries)
	}
	page := entries[start:end]
	contents := make([]listObject, 0, len(page))
	for _, e := range page {
		contents = append(contents, listObject{
			Key: e.key, Size: e.size,
			LastModified: e.mod.UTC().Format(time.RFC3339),
		})
	}
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(http.StatusOK)
	out, _ := xml.Marshal(listBucketResult{
		XMLNS: "http://s3.amazonaws.com/doc/2006-03-01/",
		Name: bucket, Prefix: prefix, KeyCount: len(contents),
		MaxKeys: maxKeys, IsTruncated: truncated,
		NextContinuationToken: nextToken, Contents: contents,
	})
	w.Write([]byte(xml.Header))
	w.Write(out)
}
