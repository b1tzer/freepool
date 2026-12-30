package main

// Phase-1 trash fixes: the single-restore name conflict when the
// original folder was deleted, the 200-file batch cap on purge-all
// / restore-all / TrashCandidates, and reclaiming rows stranded in
// 'purging' by a crashed purge.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSingleRestoreDanglingFolderConflict(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	now := time.Now().Unix()
	saveBackends(t, s, Backend{Name: "sr", Endpoint: "https://sr.example", Bucket: "b", Region: "auto", CapacityBytes: 10000})
	// A folder that will be deleted while its file sits in trash.
	if err := s.CreateFolder(&Folder{ID: "sr-folder", ParentID: "", Name: "docs", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	trashed := newFile("sr-f1", "sr", 100, "completed", now, nil)
	trashed.Name = "a.txt"
	trashed.FolderID = "sr-folder"
	if err := s.CreateFile(trashed); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if err := s.SoftDelete("sr-f1", now); err != nil {
		t.Fatalf("SoftDelete: %v", err)
	}
	if err := s.DeleteFolderRow("sr-folder"); err != nil {
		t.Fatalf("DeleteFolderRow: %v", err)
	}
	// A live file with the same name already sits in root.
	live := newFile("sr-f2", "sr", 100, "completed", now, nil)
	live.Name = "a.txt"
	if err := s.CreateFile(live); err != nil {
		t.Fatalf("CreateFile live: %v", err)
	}

	// Restoring without overwrite must be a 409, not a second live
	// "a.txt" in root.
	rec := doRequest(t, handleFileByID, "POST", "/api/files/sr-f1/restore", "", bearerHeaders())
	if rec.Code != http.StatusConflict {
		t.Fatalf("POST restore: %d, want 409: %s", rec.Code, rec.Body.String())
	}
	f1, _ := s.GetFile("sr-f1")
	if f1.Status != "deleted" {
		t.Fatalf("trashed file status=%q, want deleted", f1.Status)
	}
	if l, err := s.LiveFileByPath("", "a.txt"); err != nil || l.ID != "sr-f2" {
		t.Fatalf("LiveFileByPath root a.txt: id=%v err=%v, want sr-f2", l.ID, err)
	}

	// With overwrite the trashed file comes back to root and the
	// old live file is displaced to trash.
	rec = doRequest(t, handleFileByID, "POST", "/api/files/sr-f1/restore", `{"overwrite": true}`, bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("POST restore overwrite: %d: %s", rec.Code, rec.Body.String())
	}
	f1, _ = s.GetFile("sr-f1")
	if f1.Status != "completed" || f1.FolderID != "" {
		t.Fatalf("restored file: status=%q folder=%q, want completed in root", f1.Status, f1.FolderID)
	}
	f2, _ := s.GetFile("sr-f2")
	if f2.Status != "deleted" {
		t.Fatalf("displaced live file status=%q, want deleted", f2.Status)
	}
}

func TestRestoreAllCap(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	now := time.Now().Unix()
	saveBackends(t, s, Backend{Name: "rc", Endpoint: "https://rc.example", Bucket: "b", Region: "auto", CapacityBytes: 10000000})
	const n = 205
	for i := 0; i < n; i++ {
		f := newFile(fmt.Sprintf("rc-f%d", i), "rc", 100, "completed", now, nil)
		if err := s.CreateFile(f); err != nil {
			t.Fatalf("CreateFile %d: %v", i, err)
		}
		if err := s.SoftDelete(f.ID, now); err != nil {
			t.Fatalf("SoftDelete %d: %v", i, err)
		}
	}
	// First call restores at most 200 and reports the remainder.
	rec := doRequest(t, handleFileByID, "POST", "/api/files/restore-all", "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("POST restore-all: %d: %s", rec.Code, rec.Body.String())
	}
	out := decodeJSON(t, rec)
	restored, _ := out["restored"].([]any)
	remaining, _ := out["remaining"].(float64)
	hasMore, _ := out["has_more"].(bool)
	if len(restored) != 200 || int(remaining) != 5 || !hasMore {
		t.Fatalf("first call: restored=%d remaining=%v has_more=%v, want 200, 5, true", len(restored), remaining, hasMore)
	}
	// Second call drains the rest.
	rec = doRequest(t, handleFileByID, "POST", "/api/files/restore-all", "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("POST restore-all (2nd): %d: %s", rec.Code, rec.Body.String())
	}
	out = decodeJSON(t, rec)
	restored, _ = out["restored"].([]any)
	remaining, _ = out["remaining"].(float64)
	hasMore, _ = out["has_more"].(bool)
	if len(restored) != 5 || int(remaining) != 0 || hasMore {
		t.Fatalf("second call: restored=%d remaining=%v has_more=%v, want 5, 0, false", len(restored), remaining, hasMore)
	}
	if c, _ := s.TrashCount(); c != 0 {
		t.Fatalf("TrashCount=%d, want 0", c)
	}
}

func TestPurgeAllCap(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	t.Setenv("FREEPOOL_PURGE_KEY", "testkey")
	t.Setenv("FREEPOOL_PURGE_SECRET", "testsecret")
	// The backend answers 404 to every DELETE/HEAD, so purgeOne
	// treats every object as gone.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	saveBackends(t, s, Backend{Name: "purge", Endpoint: srv.URL, Bucket: "b", Region: "auto", CapacityBytes: 10000000})
	now := time.Now().Unix()
	const n = 205
	for i := 0; i < n; i++ {
		f := newFile(fmt.Sprintf("pg-f%d", i), "purge", 100, "completed", now, nil)
		if err := s.CreateFile(f); err != nil {
			t.Fatalf("CreateFile %d: %v", i, err)
		}
		if err := s.SoftDelete(f.ID, now); err != nil {
			t.Fatalf("SoftDelete %d: %v", i, err)
		}
	}
	// First call purges at most 200 and reports the remainder.
	rec := doRequest(t, handleFileByID, "POST", "/api/files/purge-all", "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("POST purge-all: %d: %s", rec.Code, rec.Body.String())
	}
	out := decodeJSON(t, rec)
	purged, _ := out["purged"].([]any)
	remaining, _ := out["remaining"].(float64)
	hasMore, _ := out["has_more"].(bool)
	if len(purged) != 200 || int(remaining) != 5 || !hasMore {
		t.Fatalf("first call: purged=%d remaining=%v has_more=%v, want 200, 5, true", len(purged), remaining, hasMore)
	}
	// Second call drains the rest.
	rec = doRequest(t, handleFileByID, "POST", "/api/files/purge-all", "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("POST purge-all (2nd): %d: %s", rec.Code, rec.Body.String())
	}
	out = decodeJSON(t, rec)
	purged, _ = out["purged"].([]any)
	remaining, _ = out["remaining"].(float64)
	hasMore, _ = out["has_more"].(bool)
	if len(purged) != 5 || int(remaining) != 0 || hasMore {
		t.Fatalf("second call: purged=%d remaining=%v has_more=%v, want 5, 0, false", len(purged), remaining, hasMore)
	}
	if c, _ := s.TrashCount(); c != 0 {
		t.Fatalf("TrashCount=%d, want 0", c)
	}
}

func TestReclaimStalePurging(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	now := time.Now().Unix()
	saveBackends(t, s, Backend{Name: "rp", Endpoint: "https://rp.example", Bucket: "b", Region: "auto", CapacityBytes: 10000})
	f := newFile("rp-f1", "rp", 100, "completed", now, nil)
	if err := s.CreateFile(f); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if err := s.SoftDelete("rp-f1", now); err != nil {
		t.Fatalf("SoftDelete: %v", err)
	}
	// Simulate a purge that started and never finished (the
	// process died after the claim).
	if _, err := s.ClaimForPurge("rp-f1"); err != nil {
		t.Fatalf("ClaimForPurge: %v", err)
	}
	// The row is now invisible: not in trash, not live, and no
	// API would touch it again.
	if got, _ := s.GetFile("rp-f1"); got.Status != "purging" {
		t.Fatalf("status=%q, want purging", got.Status)
	}
	if c, _ := s.TrashCount(); c != 0 {
		t.Fatalf("TrashCount=%d, want 0 (a purging row is not counted)", c)
	}
	purging, err := s.ListPurging()
	if err != nil || len(purging) != 1 || purging[0].ID != "rp-f1" {
		t.Fatalf("ListPurging=%v err=%v, want [rp-f1]", purging, err)
	}
	// Startup reclaim rolls it back to trash.
	reclaimStalePurging()
	if got, _ := s.GetFile("rp-f1"); got.Status != "deleted" {
		t.Fatalf("after reclaim status=%q, want deleted", got.Status)
	}
	if purging, _ := s.ListPurging(); len(purging) != 0 {
		t.Fatalf("ListPurging after reclaim=%d, want 0", len(purging))
	}
	if c, _ := s.TrashCount(); c != 1 {
		t.Fatalf("TrashCount after reclaim=%d, want 1", c)
	}
	// And the file is recoverable again: it restores.
	rec := doRequest(t, handleFileByID, "POST", "/api/files/rp-f1/restore", "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("POST restore after reclaim: %d: %s", rec.Code, rec.Body.String())
	}
}

func TestTrashCandidatesCap(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	now := time.Now().Unix()
	saveBackends(t, s, Backend{Name: "tc", Endpoint: "https://tc.example", Bucket: "b", Region: "auto", CapacityBytes: 10000000})
	// 205 files trashed 8 days ago, one second apart, so the
	// oldest 200 are unambiguous.
	base := now - 8*24*3600
	const n = 205
	for i := 0; i < n; i++ {
		f := newFile(fmt.Sprintf("tc-f%d", i), "tc", 100, "completed", base, nil)
		if err := s.CreateFile(f); err != nil {
			t.Fatalf("CreateFile %d: %v", i, err)
		}
		// deleted_at = base - i: tc-f0 is the newest, tc-f204
		// the oldest.
		if err := s.SoftDelete(f.ID, base-int64(i)); err != nil {
			t.Fatalf("SoftDelete %d: %v", i, err)
		}
	}
	cands, err := s.TrashCandidates(now - 7*24*3600)
	if err != nil {
		t.Fatalf("TrashCandidates: %v", err)
	}
	if len(cands) != 200 {
		t.Fatalf("TrashCandidates=%d, want 200", len(cands))
	}
	// The 5 newest (tc-f0..tc-f4) must be the ones left behind.
	seen := map[string]bool{}
	for _, c := range cands {
		seen[c.ID] = true
	}
	for i := 0; i < 5; i++ {
		if seen[fmt.Sprintf("tc-f%d", i)] {
			t.Fatalf("TrashCandidates includes tc-f%d, one of the 5 newest", i)
		}
	}
}
