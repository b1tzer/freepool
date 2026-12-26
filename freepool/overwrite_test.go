package main

// Overwrite-by-path regression tests (v0.14.6): a PUT / upload to
// a path that already holds a live file reuses the row (same file
// id, version bumped) instead of a second live row; restores never
// manufacture a second live file; rename/move to a taken name is
// a 409.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// setupOverwriteTest installs a SQLite store, one fake backend and
// the Bearer <redacted> as the process globals, like
// TestUploadRelayEndpoint does.
func setupOverwriteTest(t *testing.T) (Store, *fakeS3) {
	t.Helper()
	testSecretKey(t)
	testTokenAuth(t)
	s := testStore(t)
	old := store
	store = s
	t.Cleanup(func() { store = old })
	fake, srv := newFakeS3(t)
	saveBackends(t, s,
		Backend{Name: "alpha", Endpoint: srv.URL, Bucket: "b", Region: "auto", CapacityBytes: 100 << 20},
		Backend{Name: "beta", Endpoint: srv.URL, Bucket: "b", Region: "auto", CapacityBytes: 100 << 20})
	t.Setenv("FREEPOOL_ALPHA_KEY", "ak")
	t.Setenv("FREEPOOL_ALPHA_SECRET", "sk")
	t.Setenv("FREEPOOL_BETA_KEY", "ak")
	t.Setenv("FREEPOOL_BETA_SECRET", "sk")
	return s, fake
}

// putIntentBytes PUTs body to the intent's presigned URL (the fake
// backend ignores signatures) and completes the upload.
func putIntentBytes(t *testing.T, intent *uploadIntent, body string) {
	t.Helper()
	req, err := http.NewRequest("PUT", intent.UploadURL, strings.NewReader(body))
	if err != nil {
		t.Fatalf("PUT request: %v", err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PUT bytes: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("PUT bytes: status %d, want 200", resp.StatusCode)
	}
	if _, ierr := completeUpload(nil, "", intent.FileID); ierr != nil {
		t.Fatalf("complete: %v", ierr)
	}
}

func liveRowsAt(t *testing.T, s Store, folderID, name string) []FileRow {
	t.Helper()
	all, err := s.ListAllFiles()
	if err != nil {
		t.Fatalf("ListAllFiles: %v", err)
	}
	var out []FileRow
	for _, f := range all {
		if f.FolderID == folderID && f.Name == name && f.Status == "completed" && f.DeletedAt == nil {
			out = append(out, f)
		}
	}
	return out
}

func TestUploadIntentOverwriteReusesRow(t *testing.T) {
	s, fake := setupOverwriteTest(t)
	// First upload: fresh row, version 1.
	intent, ierr := createUploadIntent(uploadIntentRequest{
		Name: "a.txt", Size: 5, ContentType: "text/plain",
	})
	if ierr != nil {
		t.Fatalf("first intent: %v", ierr)
	}
	if intent.Reused {
		t.Fatalf("first intent must not be a reuse")
	}
	putIntentBytes(t, intent, "hello")
	firstID := intent.FileID
	f, err := s.GetFile(firstID)
	if err != nil || f.Status != "completed" || f.Version != 1 || f.Size != 5 {
		t.Fatalf("first file: %+v err %v", f, err)
	}
	if got, ok := fake.get(firstID); !ok || string(got) != "hello" {
		t.Fatalf("backend object %q (ok=%v), want \"hello\"", got, ok)
	}
	// Second upload to the same path: same file id, version 2,
	// same object key, new bytes win.
	intent2, ierr := createUploadIntent(uploadIntentRequest{
		Name: "a.txt", Size: 6, ContentType: "text/plain",
	})
	if ierr != nil {
		t.Fatalf("second intent: %v", ierr)
	}
	if !intent2.Reused || intent2.FileID != firstID || intent2.Key != firstID {
		t.Fatalf("second intent must reuse the row: %+v", intent2)
	}
	// A third intent while the overwrite is in flight is a 409.
	if _, ierr := createUploadIntent(uploadIntentRequest{
		Name: "a.txt", Size: 6, ContentType: "text/plain",
	}); ierr == nil || ierr.status != http.StatusConflict {
		t.Fatalf("in-flight overwrite must be 409, got %+v", ierr)
	}
	putIntentBytes(t, intent2, "hello!")
	f, err = s.GetFile(firstID)
	if err != nil || f.Status != "completed" || f.Version != 2 || f.Size != 6 {
		t.Fatalf("overwritten file: %+v err %v", f, err)
	}
	if got, ok := fake.get(firstID); !ok || string(got) != "hello!" {
		t.Fatalf("backend object %q (ok=%v), want \"hello!\"", got, ok)
	}
	// Exactly one live row at the path, and no trash row from the
	// overwrite.
	if live := liveRowsAt(t, s, "", "a.txt"); len(live) != 1 {
		t.Fatalf("live rows at a.txt: %d, want 1", len(live))
	}
	if trash, _ := s.ListFiles(true); len(trash) != 0 {
		t.Fatalf("overwrite must not trash the old row, trash has %d", len(trash))
	}
	// A trashed file does not block: deleting then re-creating is
	// a new file, and the trash keeps the old one.
	if err := s.SoftDelete(firstID, time.Now().Unix()); err != nil {
		t.Fatalf("SoftDelete: %v", err)
	}
	intent3, ierr := createUploadIntent(uploadIntentRequest{
		Name: "a.txt", Size: 3, ContentType: "text/plain",
	})
	if ierr != nil {
		t.Fatalf("intent after delete: %v", ierr)
	}
	if intent3.Reused || intent3.FileID == firstID {
		t.Fatalf("re-create after delete must be a fresh row: %+v", intent3)
	}
	putIntentBytes(t, intent3, "new")
	if live := liveRowsAt(t, s, "", "a.txt"); len(live) != 1 || live[0].ID != intent3.FileID {
		t.Fatalf("live rows after re-create: %+v", live)
	}
	if trash, _ := s.ListFiles(true); len(trash) != 1 || trash[0].ID != firstID {
		t.Fatalf("trash should still hold the old row, got %+v", trash)
	}
}

func TestUploadIntentDedupShortCircuitsOverwrite(t *testing.T) {
	s, _ := setupOverwriteTest(t)
	intent, ierr := createUploadIntent(uploadIntentRequest{
		Name: "a.txt", Size: 5, ContentType: "text/plain", SHA256: "samesha",
	})
	if ierr != nil {
		t.Fatalf("first intent: %v", ierr)
	}
	putIntentBytes(t, intent, "hello")
	// Same content, same path: dedup answers the existing file,
	// no new version, no new row.
	dup, ierr := createUploadIntent(uploadIntentRequest{
		Name: "a.txt", Size: 5, ContentType: "text/plain", SHA256: "samesha",
	})
	if ierr != nil {
		t.Fatalf("dedup intent: %v", ierr)
	}
	if !dup.Dedup || dup.FileID != intent.FileID {
		t.Fatalf("dedup must reference the live file: %+v", dup)
	}
	f, _ := s.GetFile(intent.FileID)
	if f.Version != 1 {
		t.Fatalf("dedup must not bump the version, got %d", f.Version)
	}
}

func TestUploadRelayOverwriteReusesRow(t *testing.T) {
	s, fake := setupOverwriteTest(t)
	relay := func(backend, name, body string) *httptest.ResponseRecorder {
		t.Helper()
		return doAPI(t, handleUploadRelay, "POST", "/api/upload-relay?backend="+backend+"&name="+name, body)
	}
	rec := relay("alpha", "r.txt", "v1")
	if rec.Code != http.StatusOK {
		t.Fatalf("relay v1: %d: %s", rec.Code, rec.Body.String())
	}
	var d struct {
		FileID  string `json:"file_id"`
		Backend string `json:"backend"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatalf("relay JSON: %v", err)
	}
	// Second relay to the same path reuses the row — and stays on
	// alpha even when the request pins beta: an overwrite never
	// moves the file.
	rec = relay("beta", "r.txt", "v2-longer")
	if rec.Code != http.StatusOK {
		t.Fatalf("relay v2: %d: %s", rec.Code, rec.Body.String())
	}
	var d2 struct {
		FileID  string `json:"file_id"`
		Backend string `json:"backend"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &d2); err != nil {
		t.Fatalf("relay v2 JSON: %v", err)
	}
	if d2.FileID != d.FileID || d2.Backend != "alpha" {
		t.Fatalf("relay overwrite must reuse the row on alpha: %+v", d2)
	}
	f, err := s.GetFile(d.FileID)
	if err != nil || f.Status != "completed" || f.Version != 2 {
		t.Fatalf("relay file: %+v err %v", f, err)
	}
	if got, ok := fake.get(d.FileID); !ok || string(got) != "v2-longer" {
		t.Fatalf("backend object %q (ok=%v), want \"v2-longer\"", got, ok)
	}
	if live := liveRowsAt(t, s, "", "r.txt"); len(live) != 1 {
		t.Fatalf("live rows at r.txt: %d, want 1", len(live))
	}
}

func TestMultipartStartOverwriteReusesRow(t *testing.T) {
	s, fake := setupOverwriteTest(t)
	// First multipart upload, fresh row.
	fid1, upID := startMultipart(t, "big.bin", 12, 2)
	code, body := putPart(t, fid1, upID, 1, "hello ")
	if code != 200 {
		t.Fatalf("part 1: %d %s", code, body)
	}
	var p1 struct {
		ETag string `json:"etag"`
	}
	if err := json.Unmarshal([]byte(body), &p1); err != nil {
		t.Fatalf("part 1 etag: %v", err)
	}
	code, body = putPart(t, fid1, upID, 2, "world!")
	if code != 200 {
		t.Fatalf("part 2: %d %s", code, body)
	}
	var p2 struct {
		ETag string `json:"etag"`
	}
	if err := json.Unmarshal([]byte(body), &p2); err != nil {
		t.Fatalf("part 2 etag: %v", err)
	}
	rec := doAPI(t, handleMultipartComplete, "POST", "/api/multipart/complete",
		fmt.Sprintf(`{"file_id":%q,"upload_id":%q,"parts":[{"part_number":1,"etag":%q},{"part_number":2,"etag":%q}]}`,
			fid1, upID, p1.ETag, p2.ETag))
	if rec.Code != 200 {
		t.Fatalf("complete: %d %s", rec.Code, rec.Body.String())
	}
	// Second multipart start to the same path reuses the row.
	fid2, upID2 := startMultipart(t, "big.bin", 12, 2)
	if fid2 != fid1 {
		t.Fatalf("multipart overwrite must reuse the row: %s vs %s", fid2, fid1)
	}
	f, err := s.GetFile(fid1)
	if err != nil || f.Status != "multipart" || f.Version != 2 {
		t.Fatalf("multipart row after re-start: %+v err %v", f, err)
	}
	code, body = putPart(t, fid2, upID2, 1, "HELLO ")
	if code != 200 {
		t.Fatalf("overwrite part 1: %d %s", code, body)
	}
	if err := json.Unmarshal([]byte(body), &p1); err != nil {
		t.Fatalf("overwrite part 1 etag: %v", err)
	}
	code, body = putPart(t, fid2, upID2, 2, "WORLD!")
	if code != 200 {
		t.Fatalf("overwrite part 2: %d %s", code, body)
	}
	if err := json.Unmarshal([]byte(body), &p2); err != nil {
		t.Fatalf("overwrite part 2 etag: %v", err)
	}
	rec = doAPI(t, handleMultipartComplete, "POST", "/api/multipart/complete",
		fmt.Sprintf(`{"file_id":%q,"upload_id":%q,"parts":[{"part_number":1,"etag":%q},{"part_number":2,"etag":%q}]}`,
			fid2, upID2, p1.ETag, p2.ETag))
	if rec.Code != 200 {
		t.Fatalf("overwrite complete: %d %s", rec.Code, rec.Body.String())
	}
	f, err = s.GetFile(fid1)
	if err != nil || f.Status != "completed" || f.Version != 2 || f.Size != 12 {
		t.Fatalf("multipart file after overwrite: %+v err %v", f, err)
	}
	if got, ok := fake.get(fid1); !ok || string(got) != "HELLO WORLD!" {
		t.Fatalf("backend object %q (ok=%v), want \"HELLO WORLD!\"", got, ok)
	}
	if live := liveRowsAt(t, s, "", "big.bin"); len(live) != 1 {
		t.Fatalf("live rows at big.bin: %d, want 1", len(live))
	}
}

// setupRestoreTest installs a store + settings for the restore
// handler tests (same shape as TestRestoreAllHTTP).
func setupRestoreTest(t *testing.T) Store {
	t.Helper()
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	saveBackends(t, s, Backend{Name: "ra1", Endpoint: "https://ra1.example", Bucket: "b", Region: "auto", CapacityBytes: 10000})
	return s
}

func mkFile(t *testing.T, s Store, id, folderID, name string, size int64, now int64) {
	t.Helper()
	f := newFile(id, "ra1", size, "completed", now, nil)
	f.Name = name
	f.FolderID = folderID
	if err := s.CreateFile(f); err != nil {
		t.Fatalf("CreateFile %s: %v", id, err)
	}
}

func TestRestoreConflictAndOverwrite(t *testing.T) {
	s := setupRestoreTest(t)
	now := time.Now().Unix()
	mkFile(t, s, "rc-live", "", "b.txt", 10, now)
	mkFile(t, s, "rc-trash", "", "b.txt", 20, now)
	if err := s.SoftDelete("rc-trash", now); err != nil {
		t.Fatalf("SoftDelete: %v", err)
	}
	// Plain restore is a 409 with the conflict, and nothing moves.
	rec := doRequest(t, handleFileByID, "POST", "/api/files/rc-trash/restore", "", bearerHeaders())
	if rec.Code != http.StatusConflict {
		t.Fatalf("restore onto live file: got %d, want 409: %s", rec.Code, rec.Body.String())
	}
	var conflictBody struct {
		Conflict struct {
			FileID string `json:"file_id"`
			Name   string `json:"name"`
			Size   int64  `json:"size"`
		} `json:"conflict"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &conflictBody); err != nil {
		t.Fatalf("conflict JSON: %v", err)
	}
	if conflictBody.Conflict.FileID != "rc-live" || conflictBody.Conflict.Size != 10 {
		t.Fatalf("conflict must name the live file: %+v", conflictBody)
	}
	if f, _ := s.GetFile("rc-trash"); f.Status != "deleted" {
		t.Fatalf("trashed file must stay in trash after 409, got %s", f.Status)
	}
	// With overwrite=true the live file is displaced to trash and
	// the trashed file comes back — never two live files.
	rec = doRequest(t, handleFileByID, "POST", "/api/files/rc-trash/restore", `{"overwrite":true}`, bearerHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("overwrite restore: got %d: %s", rec.Code, rec.Body.String())
	}
	var okBody struct {
		Overwrote string `json:"overwrote"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &okBody); err != nil {
		t.Fatalf("restore JSON: %v", err)
	}
	if okBody.Overwrote != "rc-live" {
		t.Fatalf("restore must report the displaced file, got %+v", okBody)
	}
	if f, _ := s.GetFile("rc-trash"); f.Status != "completed" {
		t.Fatalf("restored file must be completed, got %s", f.Status)
	}
	if f, _ := s.GetFile("rc-live"); f.Status != "deleted" {
		t.Fatalf("displaced live file must be in trash, got %s", f.Status)
	}
	if live := liveRowsAt(t, s, "", "b.txt"); len(live) != 1 || live[0].ID != "rc-trash" {
		t.Fatalf("live rows at b.txt: %+v", live)
	}
}

func TestRestoreAllNewestOnlyAndConflicts(t *testing.T) {
	s := setupRestoreTest(t)
	now := time.Now().Unix()
	if err := s.CreateFolder(&Folder{ID: "ow-docs", ParentID: "", Name: "docs", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	// Two trashed copies of docs/a.txt: the newer one wins.
	mkFile(t, s, "ra-a1", "ow-docs", "a.txt", 10, now)
	mkFile(t, s, "ra-a2", "ow-docs", "a.txt", 20, now)
	// A trashed b.txt conflicting with a live b.txt at the root.
	mkFile(t, s, "ra-b-trash", "", "b.txt", 30, now)
	mkFile(t, s, "ra-b-live", "", "b.txt", 40, now)
	// A plain trash item with no conflict.
	mkFile(t, s, "ra-d", "", "d.txt", 50, now)
	// Delete in an order that makes a2 the newest trash row:
	// distinct deleted_at values, a2 deleted last.
	for i, id := range []string{"ra-a1", "ra-b-trash", "ra-d", "ra-a2"} {
		if err := s.SoftDelete(id, now+int64(i)+1); err != nil {
			t.Fatalf("SoftDelete %s: %v", id, err)
		}
	}
	// Without overwrite: 409 with the b.txt conflict, and nothing
	// is restored at all.
	rec := doRequest(t, handleFileByID, "POST", "/api/files/restore-all", "", bearerHeaders())
	if rec.Code != http.StatusConflict {
		t.Fatalf("restore-all with conflict: got %d, want 409: %s", rec.Code, rec.Body.String())
	}
	var conflictBody struct {
		Conflicts []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"conflicts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &conflictBody); err != nil {
		t.Fatalf("conflict JSON: %v", err)
	}
	if len(conflictBody.Conflicts) != 1 || conflictBody.Conflicts[0].ID != "ra-b-trash" {
		t.Fatalf("conflicts must list only b.txt: %+v", conflictBody)
	}
	if f, _ := s.GetFile("ra-a2"); f.Status != "deleted" {
		t.Fatalf("nothing must be restored on 409, a2 is %s", f.Status)
	}
	// With overwrite: newest a.txt, b.txt (displacing the live
	// one) and d.txt come back; the older a.txt stays in trash.
	rec = doRequest(t, handleFileByID, "POST", "/api/files/restore-all", `{"overwrite":true}`, bearerHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("overwrite restore-all: got %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Restored []struct {
			ID        string `json:"id"`
			Overwrote string `json:"overwrote"`
		} `json:"restored"`
		Skipped []struct {
			ID     string `json:"id"`
			Reason string `json:"reason"`
		} `json:"skipped"`
		Failed []struct {
			ID string `json:"id"`
		} `json:"failed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("restore-all JSON: %v", err)
	}
	if len(out.Restored) != 3 || len(out.Failed) != 0 {
		t.Fatalf("restored=%d failed=%d, want 3, 0: %+v", len(out.Restored), len(out.Failed), out)
	}
	restoredIDs := map[string]string{}
	for _, r := range out.Restored {
		restoredIDs[r.ID] = r.Overwrote
	}
	if _, ok := restoredIDs["ra-a2"]; !ok {
		t.Fatalf("newest a.txt must be restored: %+v", out.Restored)
	}
	if restoredIDs["ra-b-trash"] != "ra-b-live" {
		t.Fatalf("b.txt must report overwriting the live file: %+v", out.Restored)
	}
	if len(out.Skipped) != 1 || out.Skipped[0].ID != "ra-a1" || out.Skipped[0].Reason != "duplicate" {
		t.Fatalf("older a.txt must be skipped as duplicate: %+v", out.Skipped)
	}
	// Final state: one live file per path, the displaced live
	// b.txt in trash, the older a.txt still in trash.
	if live := liveRowsAt(t, s, "ow-docs", "a.txt"); len(live) != 1 || live[0].ID != "ra-a2" {
		t.Fatalf("live a.txt: %+v", live)
	}
	if live := liveRowsAt(t, s, "", "b.txt"); len(live) != 1 || live[0].ID != "ra-b-trash" {
		t.Fatalf("live b.txt: %+v", live)
	}
	if f, _ := s.GetFile("ra-b-live"); f.Status != "deleted" {
		t.Fatalf("displaced b.txt must be in trash, got %s", f.Status)
	}
	if f, _ := s.GetFile("ra-a1"); f.Status != "deleted" {
		t.Fatalf("older a.txt must stay in trash, got %s", f.Status)
	}
}

func TestCheckConflictsEndpoint(t *testing.T) {
	s := setupRestoreTest(t)
	now := time.Now().Unix()
	if err := s.CreateFolder(&Folder{ID: "cc-docs", ParentID: "", Name: "docs", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	mkFile(t, s, "cc-x", "", "x.txt", 10, now)
	mkFile(t, s, "cc-y", "cc-docs", "y.txt", 20, now)
	mkFile(t, s, "cc-t", "", "t.txt", 30, now)
	if err := s.SoftDelete("cc-t", now); err != nil {
		t.Fatalf("SoftDelete: %v", err)
	}
	rec := doRequest(t, handleFileByID, "POST", "/api/files/check-conflicts",
		`{"files":[{"folder_id":"","name":"x.txt"},{"folder_id":"","name":"nope.txt"},{"folder_id":"cc-docs","name":"y.txt"},{"folder_id":"","name":"t.txt"}]}`,
		bearerHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("check-conflicts: got %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Conflicts []struct {
			FolderID string `json:"folder_id"`
			Name     string `json:"name"`
			Path     string `json:"path"`
			Existing struct {
				ID   string `json:"id"`
				Size int64  `json:"size"`
			} `json:"existing"`
		} `json:"conflicts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("check-conflicts JSON: %v", err)
	}
	if len(out.Conflicts) != 2 {
		t.Fatalf("conflicts=%d, want 2 (x.txt + docs/y.txt; a trashed file does not count): %+v", len(out.Conflicts), out)
	}
	byName := map[string]string{}
	for _, c := range out.Conflicts {
		byName[c.Name] = c.Path
	}
	if byName["x.txt"] != "x.txt" || byName["y.txt"] != "docs/y.txt" {
		t.Fatalf("conflict paths wrong: %+v", out.Conflicts)
	}
	// Bad names are a 400.
	rec = doRequest(t, handleFileByID, "POST", "/api/files/check-conflicts",
		`{"files":[{"folder_id":"","name":"a/b"}]}`, bearerHeaders())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad name: got %d, want 400", rec.Code)
	}
}

// assertOldFileRestored checks that an abandoned overwrite left
// the previous file intact: same id, completed, old size / sha /
// content type / version, listed as live, and the backend object
// still the old bytes (the PUT never replaced it).
func assertOldFileRestored(t *testing.T, s Store, fake *fakeS3, id, name string, size int64, sha, ctype, body string, version int) {
	t.Helper()
	f, err := s.GetFile(id)
	if err != nil || f.Status != "completed" || f.Size != size || f.SHA256 != sha ||
		f.ContentType != ctype || f.Version != version || f.ExpiresAt != nil {
		t.Fatalf("abandoned overwrite must restore the old file: %+v err %v", f, err)
	}
	if live := liveRowsAt(t, s, "", name); len(live) != 1 || live[0].ID != id {
		t.Fatalf("old file must be the live row at %s: %+v", name, live)
	}
	if got, ok := fake.get(id); !ok || string(got) != body {
		t.Fatalf("backend object %q (ok=%v), want old bytes %q", got, ok, body)
	}
}

// Abandoning a single-PUT overwrite (POST /api/uploads/discard)
// must restore the previous file, not expire the row: before
// v0.14.6 discarding an upload was harmless, and the overwrite
// must not turn it into data loss.
func TestDiscardOverwriteRestoresOldFile(t *testing.T) {
	s, fake := setupOverwriteTest(t)
	intent, ierr := createUploadIntent(uploadIntentRequest{
		Name: "a.txt", Size: 5, ContentType: "text/plain", SHA256: "oldsha",
	})
	if ierr != nil {
		t.Fatalf("first intent: %v", ierr)
	}
	putIntentBytes(t, intent, "hello")
	// Overwrite intent, new metadata, never PUT or completed.
	intent2, ierr := createUploadIntent(uploadIntentRequest{
		Name: "a.txt", Size: 6, ContentType: "text/html", SHA256: "newsha",
	})
	if ierr != nil || !intent2.Reused || intent2.FileID != intent.FileID {
		t.Fatalf("overwrite intent: %+v ierr %v", intent2, ierr)
	}
	f, _ := s.GetFile(intent.FileID)
	if f.Status != "initiated" || f.Size != 6 || f.Version != 2 {
		t.Fatalf("overwrite row: %+v", f)
	}
	rec := doAPI(t, handleUploadDiscard, "POST", "/api/uploads/discard",
		fmt.Sprintf(`{"file_id":%q}`, intent.FileID))
	if rec.Code != http.StatusOK {
		t.Fatalf("discard: %d %s", rec.Code, rec.Body.String())
	}
	assertOldFileRestored(t, s, fake, intent.FileID, "a.txt", 5, "oldsha", "text/plain", "hello", 1)
}

// Aborting a multipart overwrite (POST /api/multipart/abort)
// must restore the previous file, including its object.
func TestMultipartAbortOverwriteRestoresOldFile(t *testing.T) {
	s, fake := setupOverwriteTest(t)
	fid, upID := startMultipart(t, "big.bin", 12, 2)
	code, body := putPart(t, fid, upID, 1, "hello ")
	if code != 200 {
		t.Fatalf("part 1: %d %s", code, body)
	}
	var p1 struct {
		ETag string `json:"etag"`
	}
	if err := json.Unmarshal([]byte(body), &p1); err != nil {
		t.Fatalf("part 1 etag: %v", err)
	}
	code, body = putPart(t, fid, upID, 2, "world!")
	if code != 200 {
		t.Fatalf("part 2: %d %s", code, body)
	}
	var p2 struct {
		ETag string `json:"etag"`
	}
	if err := json.Unmarshal([]byte(body), &p2); err != nil {
		t.Fatalf("part 2 etag: %v", err)
	}
	rec := doAPI(t, handleMultipartComplete, "POST", "/api/multipart/complete",
		fmt.Sprintf(`{"file_id":%q,"upload_id":%q,"parts":[{"part_number":1,"etag":%q},{"part_number":2,"etag":%q}]}`,
			fid, upID, p1.ETag, p2.ETag))
	if rec.Code != 200 {
		t.Fatalf("complete: %d %s", rec.Code, rec.Body.String())
	}
	// Overwrite multipart start reuses the row; abort it.
	fid2, upID2 := startMultipart(t, "big.bin", 12, 2)
	if fid2 != fid {
		t.Fatalf("multipart overwrite must reuse the row: %s vs %s", fid2, fid)
	}
	rec = doAPI(t, handleMultipartAbort, "POST", "/api/multipart/abort",
		fmt.Sprintf(`{"file_id":%q,"upload_id":%q}`, fid2, upID2))
	if rec.Code != http.StatusOK {
		t.Fatalf("abort: %d %s", rec.Code, rec.Body.String())
	}
	assertOldFileRestored(t, s, fake, fid, "big.bin", 12, "", "application/octet-stream", "hello world!", 1)
}

// A lapsed overwrite lease must restore the previous file, never
// expire it — via the background sweep (ExpireIntents) and via
// /api/complete's own expiry branch (410).
func TestOverwriteLeaseExpiryRestoresOldFile(t *testing.T) {
	s, fake := setupOverwriteTest(t)
	intent, ierr := createUploadIntent(uploadIntentRequest{
		Name: "a.txt", Size: 5, ContentType: "text/plain", SHA256: "oldsha",
	})
	if ierr != nil {
		t.Fatalf("first intent: %v", ierr)
	}
	putIntentBytes(t, intent, "hello")
	// Sweep route: overwrite intent, then ExpireIntents past its
	// lease. The row comes back completed; the sweep counts it.
	intent2, ierr := createUploadIntent(uploadIntentRequest{
		Name: "a.txt", Size: 6, ContentType: "text/html", SHA256: "newsha",
	})
	if ierr != nil || !intent2.Reused {
		t.Fatalf("overwrite intent: %+v ierr %v", intent2, ierr)
	}
	if n, err := s.ExpireIntents(time.Now().Unix() + UploadExpires + 1); err != nil || n != 1 {
		t.Fatalf("ExpireIntents: n=%d err=%v (want 1)", n, err)
	}
	assertOldFileRestored(t, s, fake, intent.FileID, "a.txt", 5, "oldsha", "text/plain", "hello", 1)
	// Complete route: a second overwrite whose lease already
	// lapsed before /api/complete runs. Complete reports 410,
	// and the row is the old file again — not expired.
	if err := s.BeginOverwrite(intent.FileID, "initiated", 6, "newsha", "text/html", time.Now().Unix()-1); err != nil {
		t.Fatalf("BeginOverwrite lapsed: %v", err)
	}
	rec := doAPI(t, handleComplete, "POST", "/api/complete",
		fmt.Sprintf(`{"file_id":%q}`, intent.FileID))
	if rec.Code != http.StatusGone {
		t.Fatalf("complete of a lapsed overwrite: %d, want 410: %s", rec.Code, rec.Body.String())
	}
	assertOldFileRestored(t, s, fake, intent.FileID, "a.txt", 5, "oldsha", "text/plain", "hello", 1)
}

// A database created before v0.14.6 has no overwrite_snapshot
// column: opening it must add the column (probe-then-ALTER), the
// old rows must still read, and an overwrite begun after the
// upgrade must persist its snapshot and roll back on discard.
func TestOverwriteSnapshotMigrationOnOldDB(t *testing.T) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	// Old files DDL: exactly the pre-v0.14.6 shape, no
	// overwrite_snapshot column.
	_, err = db.Exec(`CREATE TABLE files(
		id TEXT PRIMARY KEY, name TEXT, folder_id TEXT NOT NULL DEFAULT '',
		size INTEGER, sha256 TEXT,
		content_type TEXT, backend TEXT, bucket TEXT, obj_key TEXT,
		status TEXT, starred INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER, version INTEGER DEFAULT 1,
		expires_at INTEGER, deleted_at INTEGER)`)
	if err != nil {
		t.Fatalf("old DDL: %v", err)
	}
	_, err = db.Exec(`INSERT INTO files (id, name, folder_id, size, sha256, content_type,
		backend, bucket, obj_key, status, starred, created_at, version, expires_at, deleted_at)
		VALUES ('old-f1', 'a.txt', '', 100, 'oldsha', 'text/plain',
		'c16', 'b', 'old-f1', 'completed', 0, 1, 1, NULL, NULL)`)
	if err != nil {
		t.Fatalf("old insert: %v", err)
	}
	db.Close()
	// Opening migrates the schema; a second open proves the
	// migration is idempotent.
	s, err := openSQLStore(dialectSQLite, path)
	if err != nil {
		t.Fatalf("openSQLStore on old DB: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	f, err := s.GetFile("old-f1")
	if err != nil || f.Status != "completed" || f.Size != 100 || f.SHA256 != "oldsha" {
		t.Fatalf("old row after open: %+v err %v", f, err)
	}
	if err := s.BeginOverwrite("old-f1", "initiated", 150, "newsha", "text/html", time.Now().Unix()+900); err != nil {
		t.Fatalf("BeginOverwrite after migration: %v", err)
	}
	if got, _ := s.GetFile("old-f1"); got.OverwriteSnapshot == nil || got.OverwriteSnapshot.Size != 100 {
		t.Fatalf("snapshot must persist after migration: %+v", got)
	}
	if err := s.ExpireFile("old-f1"); err != nil {
		t.Fatalf("ExpireFile after migration: %v", err)
	}
	f, err = s.GetFile("old-f1")
	if err != nil || f.Status != "completed" || f.Size != 100 || f.SHA256 != "oldsha" || f.Version != 1 {
		t.Fatalf("old file must be restored after migration: %+v err %v", f, err)
	}
	s.Close()
	s2, err := openSQLStore(dialectSQLite, path)
	if err != nil {
		t.Fatalf("second openSQLStore: %v", err)
	}
	s2.Close()
}

func TestRenameMoveConflict(t *testing.T) {
	s := setupRestoreTest(t)
	now := time.Now().Unix()
	if err := s.CreateFolder(&Folder{ID: "rm-sub", ParentID: "", Name: "sub", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	if err := s.CreateFolder(&Folder{ID: "rm-sub2", ParentID: "", Name: "sub2", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	mkFile(t, s, "rm-a", "", "a.txt", 10, now)
	mkFile(t, s, "rm-b", "", "b.txt", 20, now)
	mkFile(t, s, "rm-m1", "", "m.txt", 30, now)
	mkFile(t, s, "rm-m2", "rm-sub", "m.txt", 40, now)
	// Rename onto a live file is a 409; renaming elsewhere works.
	rec := doRequest(t, handleFileByID, "POST", "/api/files/rm-a/rename", `{"name":"b.txt"}`, bearerHeaders())
	if rec.Code != http.StatusConflict {
		t.Fatalf("rename onto live file: got %d, want 409: %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, handleFileByID, "POST", "/api/files/rm-a/rename", `{"name":"c.txt"}`, bearerHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("rename to a free name: got %d: %s", rec.Code, rec.Body.String())
	}
	// Moving a live file onto a live file is a 409; moving to a
	// folder without that name works.
	rec = doRequest(t, handleFileByID, "POST", "/api/files/rm-m2/move", `{"folder_id":""}`, bearerHeaders())
	if rec.Code != http.StatusConflict {
		t.Fatalf("move onto live file: got %d, want 409: %s", rec.Code, rec.Body.String())
	}
	if f, _ := s.GetFile("rm-m2"); f.FolderID != "rm-sub" {
		t.Fatalf("failed move must not move the file, folder is %q", f.FolderID)
	}
	rec = doRequest(t, handleFileByID, "POST", "/api/files/rm-m2/move", `{"folder_id":"rm-sub2"}`, bearerHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("move to a free folder: got %d: %s", rec.Code, rec.Body.String())
	}
}
