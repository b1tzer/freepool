package main

// Resumable multipart relay tests (v0.11.0): relay part upload
// through FreePool to the fake S3 backend, server-side complete /
// abort, wrong-ETag failure, and the pending-uploads listing.

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func startMultipart(t *testing.T, name string, size int64, parts int) (fileID, uploadID string) {
	t.Helper()
	rec := doAPI(t, handleMultipartStart, "POST", "/api/multipart/start",
		fmt.Sprintf(`{"name":%q,"size":%d,"parts":%d,"content_type":"application/octet-stream"}`, name, size, parts))
	if rec.Code != 200 {
		t.Fatalf("multipart start: %d %s", rec.Code, rec.Body.String())
	}
	var res struct {
		FileID   string `json:"file_id"`
		UploadID string `json:"upload_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode start response: %v", err)
	}
	if res.FileID == "" || res.UploadID == "" {
		t.Fatalf("start response missing file_id/upload_id: %s", rec.Body.String())
	}
	return res.FileID, res.UploadID
}

func putPart(t *testing.T, fileID, uploadID string, num int, body string) (int, string) {
	t.Helper()
	path := fmt.Sprintf("/api/multipart/part?file_id=%s&part_number=%d&upload_id=%s", fileID, num, uploadID)
	rec := doAPI(t, handleMultipartPart, "POST", path, body)
	return rec.Code, rec.Body.String()
}

func TestMultipartRelayPartComplete(t *testing.T) {
	testSecretKey(t)
	_, fake := setupDavTest(t)
	testTokenAuth(t)
	fid, upID := startMultipart(t, "big.bin", 12, 2)
	// Part 1 + part 2 land and return ETags.
	code, body := putPart(t, fid, upID, 1, "hello ")
	if code != 200 {
		t.Fatalf("part 1: %d %s", code, body)
	}
	var p1 struct {
		ETag string `json:"etag"`
	}
	if err := json.Unmarshal([]byte(body), &p1); err != nil || p1.ETag == "" {
		t.Fatalf("part 1 response has no etag: %s", body)
	}
	code, body = putPart(t, fid, upID, 2, "world!")
	if code != 200 {
		t.Fatalf("part 2: %d %s", code, body)
	}
	var p2 struct {
		ETag string `json:"etag"`
	}
	if err := json.Unmarshal([]byte(body), &p2); err != nil || p2.ETag == "" {
		t.Fatalf("part 2 response has no etag: %s", body)
	}
	// Complete publishes; the object is byte-identical.
	rec := doAPI(t, handleMultipartComplete, "POST", "/api/multipart/complete",
		fmt.Sprintf(`{"file_id":%q,"upload_id":%q,"parts":[{"part_number":1,"etag":%q},{"part_number":2,"etag":%q}]}`,
			fid, upID, p1.ETag, p2.ETag))
	if rec.Code != 200 {
		t.Fatalf("complete: %d %s", rec.Code, rec.Body.String())
	}
	got, ok := fake.get(fid)
	if !ok || string(got) != "hello world!" {
		t.Fatalf("completed object = %q (present=%v), want \"hello world!\"", got, ok)
	}
	// Row is completed.
	f, err := store.GetFile(fid)
	if err != nil || f.Status != "completed" {
		t.Fatalf("row status = %v (err %v), want completed", f, err)
	}
}

func TestMultipartCompleteWrongETagFails(t *testing.T) {
	testSecretKey(t)
	_, fake := setupDavTest(t)
	testTokenAuth(t)
	fid, upID := startMultipart(t, "bad.bin", 12, 2)
	if code, body := putPart(t, fid, upID, 1, "hello "); code != 200 {
		t.Fatalf("part 1: %d %s", code, body)
	}
	var p1 struct {
		ETag string `json:"etag"`
	}
	code, body := putPart(t, fid, upID, 2, "world!")
	if code != 200 {
		t.Fatalf("part 2: %d %s", code, body)
	}
	var p2 struct {
		ETag string `json:"etag"`
	}
	if err := json.Unmarshal([]byte(body), &p2); err != nil {
		t.Fatalf("decode part 2: %v", err)
	}
	// Wrong ETag for part 1: the backend rejects the complete and
	// nothing is published; the row stays multipart for a retry.
	rec := doAPI(t, handleMultipartComplete, "POST", "/api/multipart/complete",
		fmt.Sprintf(`{"file_id":%q,"upload_id":%q,"parts":[{"part_number":1,"etag":"\"deadbeef\""},{"part_number":2,"etag":%q}]}`,
			fid, upID, p2.ETag))
	if rec.Code != 502 {
		t.Fatalf("wrong-etag complete: %d %s, want 502", rec.Code, rec.Body.String())
	}
	if _, ok := fake.get(fid); ok {
		t.Fatalf("wrong-etag complete published the object")
	}
	f, err := store.GetFile(fid)
	if err != nil || f.Status != "multipart" {
		t.Fatalf("row status = %v (err %v), want multipart", f, err)
	}
	_ = p1
}

func TestMultipartAbort(t *testing.T) {
	testSecretKey(t)
	_, fake := setupDavTest(t)
	testTokenAuth(t)
	fid, upID := startMultipart(t, "abort.bin", 12, 2)
	if code, body := putPart(t, fid, upID, 1, "hello "); code != 200 {
		t.Fatalf("part 1: %d %s", code, body)
	}
	if len(fake.uploads) != 1 {
		t.Fatalf("backend uploads = %d, want 1", len(fake.uploads))
	}
	rec := doAPI(t, handleMultipartAbort, "POST", "/api/multipart/abort",
		fmt.Sprintf(`{"file_id":%q,"upload_id":%q}`, fid, upID))
	if rec.Code != 200 {
		t.Fatalf("abort: %d %s", rec.Code, rec.Body.String())
	}
	if len(fake.uploads) != 0 {
		t.Fatalf("backend uploads = %d after abort, want 0", len(fake.uploads))
	}
	f, err := store.GetFile(fid)
	if err != nil || f.Status != "expired" {
		t.Fatalf("row status = %v (err %v), want expired", f, err)
	}
	// A further part on the aborted upload fails.
	if code, body := putPart(t, fid, upID, 2, "world!"); code != 409 {
		t.Fatalf("part after abort: %d %s, want 409", code, body)
	}
}

func TestMultipartPartValidation(t *testing.T) {
	testSecretKey(t)
	setupDavTest(t)
	testTokenAuth(t)
	fid, upID := startMultipart(t, "v.bin", 12, 2)
	// Part number out of range.
	if code, _ := putPart(t, fid, upID, 0, "x"); code != 400 {
		t.Fatalf("part 0: %d, want 400", code)
	}
	// Unknown upload id: the backend reports NoSuchUpload.
	if code, body := putPart(t, fid, "up-nope", 1, "x"); code != 502 {
		t.Fatalf("unknown upload id: %d %s, want 502", code, body)
	}
	// Part on an initiated (single-PUT) row, not a multipart row.
	intent, ierr := createUploadIntent(uploadIntentRequest{Name: "single.bin", Size: 10, ContentType: "application/octet-stream"})
	if ierr != nil {
		t.Fatalf("createUploadIntent: %v", ierr)
	}
	if code, _ := putPart(t, intent.FileID, upID, 1, "x"); code != 409 {
		t.Fatalf("part on initiated row: %d, want 409", code)
	}
	// Unauthenticated part upload.
	req := httptest.NewRequest("POST",
		fmt.Sprintf("/api/multipart/part?file_id=%s&part_number=1&upload_id=%s", fid, upID), strings.NewReader("x"))
	rec2 := httptest.NewRecorder()
	handleMultipartPart(rec2, req)
	if rec2.Code != 401 {
		t.Fatalf("unauthenticated part: %d, want 401", rec2.Code)
	}
}

func TestUploadsPendingAndDiscard(t *testing.T) {
	testSecretKey(t)
	s, _ := setupDavTest(t)
	testTokenAuth(t)
	now := time.Now().Unix()
	// One unexpired initiated row (the stuck 1.7 GB ISO case, small).
	intent, ierr := createUploadIntent(uploadIntentRequest{Name: "stuck.iso", Size: 100, ContentType: "application/octet-stream"})
	if ierr != nil {
		t.Fatalf("createUploadIntent: %v", ierr)
	}
	// One multipart row.
	mfid, _ := startMultipart(t, "multi.bin", 12, 2)
	// One expired initiated row: listed nowhere.
	expired := now - 60
	if err := s.CreateFile(&fileRecord{FileRow: FileRow{
		ID: "expired-1", Name: "old.bin", Size: 50, ContentType: "application/octet-stream",
		Backend: "fake", Bucket: "b", ObjKey: "expired-1", Status: "initiated",
		CreatedAt: now - 3600, Version: 1,
	}, ExpiresAt: &expired}); err != nil {
		t.Fatalf("create expired row: %v", err)
	}
	rec := doAPI(t, handleUploadsPending, "GET", "/api/uploads/pending", "")
	if rec.Code != 200 {
		t.Fatalf("pending: %d %s", rec.Code, rec.Body.String())
	}
	var res struct {
		Uploads []struct {
			ID     string `json:"id"`
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"uploads"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode pending: %v", err)
	}
	seen := map[string]string{}
	for _, u := range res.Uploads {
		seen[u.ID] = u.Status
	}
	if seen[intent.FileID] != "initiated" {
		t.Fatalf("pending missing initiated row: %v", seen)
	}
	if seen[mfid] != "multipart" {
		t.Fatalf("pending missing multipart row: %v", seen)
	}
	if _, ok := seen["expired-1"]; ok {
		t.Fatalf("pending lists an expired row: %v", seen)
	}
	// Discard the initiated row: reservation released, row expired.
	rec = doAPI(t, handleUploadDiscard, "POST", "/api/uploads/discard",
		fmt.Sprintf(`{"file_id":%q}`, intent.FileID))
	if rec.Code != 200 {
		t.Fatalf("discard: %d %s", rec.Code, rec.Body.String())
	}
	f, err := store.GetFile(intent.FileID)
	if err != nil || f.Status != "expired" {
		t.Fatalf("discarded row status = %v (err %v), want expired", f, err)
	}
	// Discarding a multipart row through the single-upload endpoint
	// is refused — it must go through abort.
	rec = doAPI(t, handleUploadDiscard, "POST", "/api/uploads/discard",
		fmt.Sprintf(`{"file_id":%q}`, mfid))
	if rec.Code != 409 {
		t.Fatalf("discard multipart via single endpoint: %d, want 409", rec.Code)
	}
	// Discarding a completed row is refused.
	rec = doAPI(t, handleUploadDiscard, "POST", "/api/uploads/discard",
		fmt.Sprintf(`{"file_id":%q}`, "no-such-id"))
	if rec.Code != 404 {
		t.Fatalf("discard missing row: %d, want 404", rec.Code)
	}
}
