package main

// POST /api/files/restore-all: bulk-restore the trash.

import (
	"testing"
	"time"
)

func TestRestoreAllHTTP(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	now := time.Now().Unix()
	saveBackends(t, s, Backend{Name: "ra1", Endpoint: "https://ra1.example", Bucket: "b", Region: "auto", CapacityBytes: 10000})
	// A folder that will be deleted while its file sits in trash.
	if err := s.CreateFolder(&Folder{ID: "ra1-folder", ParentID: "", Name: "docs", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	dangling := newFile("ra1-f1", "ra1", 100, "completed", now, nil)
	dangling.FolderID = "ra1-folder"
	if err := s.CreateFile(dangling); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if err := s.CreateFile(newFile("ra1-f2", "ra1", 100, "completed", now, nil)); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	for _, id := range []string{"ra1-f1", "ra1-f2"} {
		if err := s.SoftDelete(id, now); err != nil {
			t.Fatalf("SoftDelete %s: %v", id, err)
		}
	}
	// Delete the folder: ra1-f1's folder_id now dangles.
	if err := s.DeleteFolderRow("ra1-folder"); err != nil {
		t.Fatalf("DeleteFolderRow: %v", err)
	}

	rec := doRequest(t, handleFileByID, "POST", "/api/files/restore-all", "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("POST restore-all: %d: %s", rec.Code, rec.Body.String())
	}
	out := decodeJSON(t, rec)
	restored, _ := out["restored"].([]any)
	failed, _ := out["failed"].([]any)
	if len(restored) != 2 || len(failed) != 0 {
		t.Fatalf("restored=%d failed=%d, want 2, 0: %+v", len(restored), len(failed), out)
	}
	for _, id := range []string{"ra1-f1", "ra1-f2"} {
		f, err := s.GetFile(id)
		if err != nil || f.Status != "completed" {
			t.Fatalf("GetFile %s after restore-all: status=%v err=%v", id, f.Status, err)
		}
	}
	f1, _ := s.GetFile("ra1-f1")
	if f1.FolderID != "" {
		t.Fatalf("dangling file restored to folder %q, want root", f1.FolderID)
	}

	// Empty trash: both arrays come back empty, not null.
	rec = doRequest(t, handleFileByID, "POST", "/api/files/restore-all", "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("POST restore-all (empty trash): %d: %s", rec.Code, rec.Body.String())
	}
	out = decodeJSON(t, rec)
	restored, _ = out["restored"].([]any)
	failed, _ = out["failed"].([]any)
	if len(restored) != 0 || len(failed) != 0 {
		t.Fatalf("empty trash: restored=%d failed=%d, want 0, 0: %+v", len(restored), len(failed), out)
	}
	// The empty arrays are really present in the JSON, not null.
	if out["restored"] == nil || out["failed"] == nil {
		t.Fatalf("empty trash: restored/failed must be [] not null: %+v", out)
	}
}
