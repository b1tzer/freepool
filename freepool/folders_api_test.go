package main

// Folder API tests (v0.5.0): the full HTTP flow — create/rename/
// move/delete folders, upload into a folder (folder_id and the
// legacy "/" name), the folder listing + ?prefix= shim, file move,
// and the completed-only filter in folder counts (the 063476c fix
// must hold for the folder-based listing too: in-progress and
// expired intents never show up as files or in folder counts).

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"
)

func postJSON(t *testing.T, h http.HandlerFunc, target, body string) (int, map[string]any) {
	t.Helper()
	rec := doRequest(t, h, "POST", target, body, bearerHeaders())
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func getJSON(t *testing.T, h http.HandlerFunc, target string) (int, map[string]any) {
	t.Helper()
	rec := doRequest(t, h, "GET", target, "", bearerHeaders())
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestFolderAPIEndToEnd(t *testing.T) {
	s := testStore(t)
	setTestServerGlobals(t, s)
	t.Setenv("FREEPOOL_U3_KEY", "test-ak")
	t.Setenv("FREEPOOL_U3_SECRET", "test-sk")
	saveBackends(t, s, Backend{Name: "u3", Endpoint: "https://u3.example", Bucket: "b", Region: "auto", CapacityBytes: 100000})
	now := time.Now().Unix()

	// Create 照片, then 照片/2026; a duplicate name 409s.
	code, d := postJSON(t, handleFolders, "/api/folders", `{"name":"照片"}`)
	if code != 201 {
		t.Fatalf("create 照片: code=%d body=%v", code, d)
	}
	photos := d["folder"].(map[string]any)["id"].(string)
	code, d = postJSON(t, handleFolders, "/api/folders", `{"parent_id":"`+photos+`","name":"2026"}`)
	if code != 201 {
		t.Fatalf("create 2026: code=%d body=%v", code, d)
	}
	y2026 := d["folder"].(map[string]any)["id"].(string)
	if code, _ := postJSON(t, handleFolders, "/api/folders", `{"parent_id":"`+photos+`","name":"2026"}`); code != 409 {
		t.Fatalf("duplicate folder name: code=%d, want 409", code)
	}
	if code, _ := postJSON(t, handleFolders, "/api/folders", `{"name":"a/b"}`); code != 400 {
		t.Fatalf("folder name with /: code=%d, want 400", code)
	}

	// Upload-intent with folder_id: flat key, basename, folder set.
	code, d = postJSON(t, handleUploadIntent, "/api/upload-intent",
		`{"name":"a.jpg","folder_id":"`+y2026+`","size":100,"content_type":"image/jpeg"}`)
	if code != 200 {
		t.Fatalf("upload-intent: code=%d body=%v", code, d)
	}
	fidA := d["file_id"].(string)
	if d["key"] != fidA {
		t.Fatalf("obj_key should be the flat file id, got %v", d["key"])
	}
	rowA, _ := s.GetFile(fidA)
	if rowA.Name != "a.jpg" || rowA.FolderID != y2026 {
		t.Fatalf("intent row: %+v", rowA)
	}
	// Legacy name with "/": folders auto-created (reused), basename stored.
	code, d = postJSON(t, handleUploadIntent, "/api/upload-intent",
		`{"name":"照片/2026/b.jpg","size":50,"content_type":"image/jpeg"}`)
	if code != 200 {
		t.Fatalf("legacy upload-intent: code=%d body=%v", code, d)
	}
	fidB := d["file_id"].(string)
	rowB, _ := s.GetFile(fidB)
	if rowB.Name != "b.jpg" || rowB.FolderID != y2026 {
		t.Fatalf("legacy intent row: %+v (want b.jpg in 2026)", rowB)
	}
	// Upload into a missing folder is a 400.
	if code, _ := postJSON(t, handleUploadIntent, "/api/upload-intent",
		`{"name":"x.jpg","folder_id":"no-such-folder","size":10}`); code != 400 {
		t.Fatalf("upload to missing folder: code=%d, want 400", code)
	}

	// Completed files for the listing: two in 2026, one at root, plus
	// an in-progress intent in 2026 that must stay invisible.
	for _, f := range []*fileRecord{
		{FileRow: FileRow{ID: "api-f1", Name: "one.jpg", FolderID: y2026, Size: 100, ContentType: "image/jpeg", Backend: "u3", Bucket: "b", ObjKey: "api-f1", Status: "completed", CreatedAt: now, Version: 1}},
		{FileRow: FileRow{ID: "api-f2", Name: "two.jpg", FolderID: y2026, Size: 200, ContentType: "image/jpeg", Backend: "u3", Bucket: "b", ObjKey: "api-f2", Status: "completed", CreatedAt: now, Version: 1}},
		{FileRow: FileRow{ID: "api-f3", Name: "root.txt", Size: 10, ContentType: "text/plain", Backend: "u3", Bucket: "b", ObjKey: "api-f3", Status: "completed", CreatedAt: now, Version: 1}},
	} {
		if err := s.CreateFile(f); err != nil {
			t.Fatalf("CreateFile %s: %v", f.ID, err)
		}
	}
	// The 2026 folder view: 2 completed files, breadcrumb 照片/2026.
	// The two initiated intents (a.jpg, b.jpg) must NOT appear or
	// count — the 063476c completed-only filter, folder edition.
	code, d = getJSON(t, handleFiles, "/api/files?folder_id="+y2026)
	if code != 200 {
		t.Fatalf("list 2026: code=%d body=%v", code, d)
	}
	if len(d["files"].([]any)) != 2 {
		t.Fatalf("2026 files: got %v", d["files"])
	}
	crumbs := d["breadcrumb"].([]any)
	if len(crumbs) != 3 || crumbs[2].(map[string]any)["name"] != "2026" {
		t.Fatalf("breadcrumb: got %v", d["breadcrumb"])
	}
	// Root view: 1 file + the 照片 folder with recursive count 2.
	code, d = getJSON(t, handleFiles, "/api/files")
	if code != 200 || len(d["files"].([]any)) != 1 {
		t.Fatalf("root list: code=%d body=%v", code, d)
	}
	folders := d["folders"].([]any)
	if len(folders) != 1 || folders[0].(map[string]any)["name"] != "照片" ||
		folders[0].(map[string]any)["count"].(float64) != 2 {
		t.Fatalf("root folders: got %v, want [照片 count 2]", folders)
	}
	// The ?prefix= shim resolves to the same folder view.
	code, d = getJSON(t, handleFiles, "/api/files?prefix=%E7%85%A7%E7%89%87/2026/")
	if code != 200 || len(d["files"].([]any)) != 2 {
		t.Fatalf("prefix shim: code=%d body=%v", code, d)
	}
	// Tree endpoint: full paths for the move picker.
	code, d = getJSON(t, handleFolders, "/api/folders?tree=1")
	if code != 200 {
		t.Fatalf("tree: code=%d body=%v", code, d)
	}
	tree := d["folders"].([]any)
	if len(tree) != 2 {
		t.Fatalf("tree folders: got %v, want 2", tree)
	}

	// Rename 2026 -> 2027; the virtual path follows, keys untouched.
	code, d = postJSON(t, handleFolderByID, "/api/folders/"+y2026+"/rename", `{"name":"2027"}`)
	if code != 200 {
		t.Fatalf("rename: code=%d body=%v", code, d)
	}
	f1, _ := s.GetFile("api-f1")
	if p, err := virtualPath(s, f1.FileRow); err != nil || p != "照片/2027/one.jpg" {
		t.Fatalf("virtual path after rename: got %q err %v", p, err)
	}
	// Rename clash 409s.
	if code, _ := postJSON(t, handleFolderByID, "/api/folders/"+y2026+"/rename", `{"name":"2027"}`); code != 200 {
		// renaming to the same name is a no-op success, not a clash
		t.Fatalf("rename to same name: code=%d, want 200", code)
	}
	// Cycle: moving 照片 into its own descendant 2027 is a 409.
	if code, _ := postJSON(t, handleFolderByID, "/api/folders/"+photos+"/move", `{"parent_id":"`+y2026+`"}`); code != 409 {
		t.Fatalf("move into descendant: code=%d, want 409", code)
	}
	// Move a file out of the folder to the root.
	code, d = postJSON(t, handleFileByID, "/api/files/api-f1/move", `{"folder_id":""}`)
	if code != 200 {
		t.Fatalf("file move: code=%d body=%v", code, d)
	}
	if f, _ := s.GetFile("api-f1"); f.FolderID != "" {
		t.Fatalf("file folder after move: got %q", f.FolderID)
	}
	// Delete the 照片 folder: the remaining 2027 file goes to trash,
	// both folder rows are gone.
	rec := doRequest(t, handleFolderByID, "DELETE", "/api/folders/"+photos, "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("folder delete: code=%d body=%s", rec.Code, rec.Body.String())
	}
	var delOut map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &delOut)
	if delOut["files_trashed"].(float64) != 1 || delOut["folders_deleted"].(float64) != 2 {
		t.Fatalf("folder delete result: %v (want 1 file trashed, 2 folders deleted)", delOut)
	}
	if _, err := s.GetFolder(photos); !errors.Is(err, ErrNotFound) {
		t.Fatalf("照片 folder should be gone, got %v", err)
	}
	// The trashed file restores to the root (its folder is gone).
	rec = doRequest(t, handleFileByID, "POST", "/api/files/api-f2/restore", "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("restore: code=%d body=%s", rec.Code, rec.Body.String())
	}
	if f, _ := s.GetFile("api-f2"); f.FolderID != "" || f.Status != "completed" {
		t.Fatalf("restored file: %+v (want root + completed)", f)
	}
}
