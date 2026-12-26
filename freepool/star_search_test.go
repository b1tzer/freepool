package main

// Starred flag, global search, folder sizes and audit filters
// (v0.14.0), exercised over HTTP.

import (
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// seedLibrary builds a small library: folders photos/2026, files
// on two backends. Returns the ids.
func seedLibrary(t *testing.T, s Store) (photos, y2026, fRoot, fPhotos, fDeep string) {
	t.Helper()
	saveBackends(t, s,
		Backend{Name: "b1", Endpoint: "https://b1.example", Bucket: "b", Region: "auto", CapacityBytes: 100000},
		Backend{Name: "b2", Endpoint: "https://b2.example", Bucket: "b", Region: "auto", CapacityBytes: 100000},
	)
	now := time.Now().Unix()
	photos, y2026 = "seed-photos", "seed-2026"
	if err := s.CreateFolder(&Folder{ID: photos, ParentID: "", Name: "photos", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("CreateFolder photos: %v", err)
	}
	if err := s.CreateFolder(&Folder{ID: y2026, ParentID: photos, Name: "2026", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("CreateFolder 2026: %v", err)
	}
	mkfile := func(id, name, folder, backend string, size int64) {
		if err := s.CreateFile(&fileRecord{FileRow: FileRow{
			ID: id, Name: name, FolderID: folder, Size: size,
			ContentType: "text/plain", Backend: backend, Bucket: "b",
			ObjKey: "k/" + id, Status: "completed", CreatedAt: now, Version: 1,
		}}); err != nil {
			t.Fatalf("CreateFile %s: %v", id, err)
		}
	}
	fRoot, fPhotos, fDeep = "seed-f-root", "seed-f-photos", "seed-f-deep"
	mkfile(fRoot, "cat.jpg", "", "b1", 10)
	mkfile(fPhotos, "dog.jpg", photos, "b1", 20)
	mkfile(fDeep, "CATALOG.pdf", y2026, "b2", 30)
	return photos, y2026, fRoot, fPhotos, fDeep
}

func decodeJSON(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return out
}

func TestStarToggleHTTP(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	photos, _, fRoot, _, _ := seedLibrary(t, s)

	// Star a file via /api/files/<id>/star.
	rec := doRequest(t, handleFileByID, "POST", "/api/files/"+fRoot+"/star", `{"starred":true}`, bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("star file: %d: %s", rec.Code, rec.Body.String())
	}
	out := decodeJSON(t, rec)
	if out["type"] != "file" || out["starred"] != true {
		t.Fatalf("star file response wrong: %+v", out)
	}
	// The flag shows in GET /api/files (files list).
	rec = doRequest(t, handleFiles, "GET", "/api/files", "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("GET files: %d", rec.Code)
	}
	filesOut := decodeJSON(t, rec)
	files, _ := filesOut["files"].([]any)
	if len(files) != 1 {
		t.Fatalf("root files: %+v", files)
	}
	if files[0].(map[string]any)["starred"] != true {
		t.Fatalf("starred missing from file list entry: %+v", files[0])
	}
	// Star a folder via /api/folders/<id>/star.
	rec = doRequest(t, handleFolderByID, "POST", "/api/folders/"+photos+"/star", `{"starred":true}`, bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("star folder: %d: %s", rec.Code, rec.Body.String())
	}
	out = decodeJSON(t, rec)
	if out["type"] != "folder" || out["starred"] != true {
		t.Fatalf("star folder response wrong: %+v", out)
	}
	// The flag shows in the folder list of GET /api/files.
	rec = doRequest(t, handleFiles, "GET", "/api/files", "", bearerHeaders())
	filesOut = decodeJSON(t, rec)
	folders, _ := filesOut["folders"].([]any)
	if len(folders) != 1 || folders[0].(map[string]any)["starred"] != true {
		t.Fatalf("starred missing from folder list entry: %+v", folders)
	}
	// The file route also resolves a folder id.
	rec = doRequest(t, handleFileByID, "POST", "/api/files/"+photos+"/star", `{"starred":false}`, bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("unstar folder via file route: %d: %s", rec.Code, rec.Body.String())
	}
	out = decodeJSON(t, rec)
	if out["type"] != "folder" || out["starred"] != false {
		t.Fatalf("unstar folder response wrong: %+v", out)
	}
	// Errors: missing id 404, missing field 400.
	rec = doRequest(t, handleFileByID, "POST", "/api/files/nope/star", `{"starred":true}`, bearerHeaders())
	if rec.Code != 404 {
		t.Fatalf("star missing id: %d, want 404", rec.Code)
	}
	rec = doRequest(t, handleFileByID, "POST", "/api/files/"+fRoot+"/star", `{}`, bearerHeaders())
	if rec.Code != 400 {
		t.Fatalf("star without field: %d, want 400", rec.Code)
	}
	// Trash listing carries the flag: soft-delete the starred file.
	rec = doRequest(t, handleFileByID, "DELETE", "/api/files/"+fRoot, "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("soft-delete: %d: %s", rec.Code, rec.Body.String())
	}
	rec = doRequest(t, handleFiles, "GET", "/api/files?trash=1", "", bearerHeaders())
	trashOut := decodeJSON(t, rec)
	trash, _ := trashOut["files"].([]any)
	if len(trash) != 1 || trash[0].(map[string]any)["starred"] != true {
		t.Fatalf("trash entry should stay starred: %+v", trash)
	}
	// Device files listing carries the flag (b1 still holds dog.jpg).
	b, _ := s.BackendByName("b1")
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest("GET", "/api/backends/b1/files", nil)
	for k, v := range bearerHeaders() {
		req2.Header.Set(k, v)
	}
	handleBackendFiles(rec2, req2, *b)
	if rec2.Code != 200 {
		t.Fatalf("backend files: %d: %s", rec2.Code, rec2.Body.String())
	}
	devOut := decodeJSON(t, rec2)
	devFiles, _ := devOut["files"].([]any)
	if len(devFiles) != 1 {
		t.Fatalf("b1 device files: %+v", devFiles)
	}
	if _, ok := devFiles[0].(map[string]any)["starred"]; !ok {
		t.Fatalf("starred missing from device file entry: %+v", devFiles[0])
	}
}

func TestStarredSurvivesReopenSQLite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "star.db")
	s, err := openSQLStore(dialectSQLite, path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	now := time.Now().Unix()
	if err := s.CreateFile(&fileRecord{FileRow: FileRow{
		ID: "r-f1", Name: "a.txt", Size: 5, ContentType: "text/plain",
		Backend: "b", Bucket: "b", ObjKey: "k", Status: "completed",
		CreatedAt: now, Version: 1,
	}}); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	if err := s.CreateFolder(&Folder{ID: "r-d1", ParentID: "", Name: "d", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	if err := s.SetFileStarred("r-f1", true); err != nil {
		t.Fatalf("SetFileStarred: %v", err)
	}
	if err := s.SetFolderStarred("r-d1", true); err != nil {
		t.Fatalf("SetFolderStarred: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	s2, err := openSQLStore(dialectSQLite, path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	if f, _ := s2.GetFile("r-f1"); !f.Starred {
		t.Fatalf("file star lost across reopen: %+v", f)
	}
	if f, _ := s2.GetFolder("r-d1"); !f.Starred {
		t.Fatalf("folder star lost across reopen: %+v", f)
	}
}

// TestStarredMigrationOldDB builds a pre-v0.14 database (no starred
// column at all) and opens it: the probe-then-ALTER migration must
// add the column and old rows must read back unstarred.
func TestStarredMigrationOldDB(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	// Old schema, verbatim minus the starred columns.
	for _, stmt := range []string{
		`CREATE TABLE backends(name TEXT PRIMARY KEY, endpoint TEXT, bucket TEXT, region TEXT, capacity_bytes INTEGER, public_endpoint TEXT)`,
		`CREATE TABLE files(id TEXT PRIMARY KEY, name TEXT, folder_id TEXT NOT NULL DEFAULT '', size INTEGER, sha256 TEXT, content_type TEXT, backend TEXT, bucket TEXT, obj_key TEXT, status TEXT, created_at INTEGER, version INTEGER DEFAULT 1, expires_at INTEGER, deleted_at INTEGER)`,
		`CREATE TABLE folders(id TEXT PRIMARY KEY, parent_id TEXT NOT NULL DEFAULT '', name TEXT NOT NULL, created_at INTEGER, updated_at INTEGER, UNIQUE(parent_id, name))`,
		`CREATE TABLE audit_log(id INTEGER PRIMARY KEY AUTOINCREMENT, ts INTEGER, action TEXT, file_id TEXT, name TEXT, backend TEXT, obj_key TEXT, detail TEXT, result TEXT, err TEXT)`,
		`CREATE TABLE settings(key_name TEXT PRIMARY KEY, value TEXT)`,
		`CREATE TABLE dav_props(owner_type TEXT, owner_id TEXT, name TEXT, value TEXT, PRIMARY KEY (owner_type, owner_id, name))`,
		`INSERT INTO files (id, name, folder_id, size, content_type, backend, bucket, obj_key, status, created_at, version) VALUES ('old-f1','legacy.txt','',42,'text/plain','b','b','k','completed',1,1)`,
		`INSERT INTO folders (id, parent_id, name, created_at, updated_at) VALUES ('old-d1','','legacy',1,1)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			db.Close()
			t.Fatalf("old DDL %q: %v", stmt, err)
		}
	}
	db.Close()
	s, err := openSQLStore(dialectSQLite, path)
	if err != nil {
		t.Fatalf("open old DB: %v", err)
	}
	defer s.Close()
	f, err := s.GetFile("old-f1")
	if err != nil || f.Starred {
		t.Fatalf("old file should read back unstarred: %+v err %v", f, err)
	}
	d, err := s.GetFolder("old-d1")
	if err != nil || d.Starred {
		t.Fatalf("old folder should read back unstarred: %+v err %v", d, err)
	}
	if err := s.SetFileStarred("old-f1", true); err != nil {
		t.Fatalf("star old file after migration: %v", err)
	}
	if f, _ := s.GetFile("old-f1"); !f.Starred {
		t.Fatalf("star did not stick on migrated DB")
	}
}

func TestSearchHTTP(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	photos, y2026, fRoot, fPhotos, fDeep := seedLibrary(t, s)
	// One more folder named after a file, to prove folders match.
	now := time.Now().Unix()
	if err := s.CreateFolder(&Folder{ID: "seed-cats", ParentID: "", Name: "cats", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("CreateFolder cats: %v", err)
	}
	_ = photos
	_ = y2026
	_ = fPhotos
	_ = fDeep

	search := func(q string) (int, map[string]any) {
		rec := doRequest(t, handleFileByID, "GET", "/api/files/search?q="+q, "", bearerHeaders())
		if rec.Code != 200 {
			return rec.Code, nil
		}
		return rec.Code, decodeJSON(t, rec)
	}
	// Case-insensitive substring across files and folders.
	code, out := search("cat")
	if code != 200 {
		t.Fatalf("search cat: %d", code)
	}
	results, _ := out["results"].([]any)
	names := map[string]string{}
	for _, r := range results {
		m := r.(map[string]any)
		names[m["name"].(string)] = m["type"].(string)
	}
	if names["cat.jpg"] != "file" || names["CATALOG.pdf"] != "file" || names["cats"] != "folder" {
		t.Fatalf("search cat results wrong: %v", names)
	}
	// Uppercase query matches the same rows.
	code, out = search("CAT")
	if code != 200 {
		t.Fatalf("search CAT: %d", code)
	}
	if results, _ := out["results"].([]any); len(results) != len(names) {
		t.Fatalf("search CAT: %d results, want %d", len(results), len(names))
	}
	// Backend filter: files only, folders excluded.
	rec := doRequest(t, handleFileByID, "GET", "/api/files/search?q=dog&backend=b1", "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("search dog backend=b1: %d", rec.Code)
	}
	out = decodeJSON(t, rec)
	results, _ = out["results"].([]any)
	if len(results) != 1 || results[0].(map[string]any)["name"] != "dog.jpg" {
		t.Fatalf("backend-filtered search wrong: %+v", results)
	}
	rec = doRequest(t, handleFileByID, "GET", "/api/files/search?q=dog&backend=b2", "", bearerHeaders())
	out = decodeJSON(t, rec)
	results, _ = out["results"].([]any)
	if len(results) != 0 {
		t.Fatalf("dog on b2 should be empty: %+v", results)
	}
	// Result shape: enough to open the folder and select the item.
	code, out = search("CATALOG")
	results, _ = out["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("CATALOG: %d results", len(results))
	}
	hit := results[0].(map[string]any)
	if hit["id"] != fDeep || hit["type"] != "file" || hit["backend"] != "b2" ||
		hit["size"] != float64(30) || hit["folder_id"] != y2026 ||
		hit["path"] != "photos/2026/CATALOG.pdf" || hit["starred"] != false {
		t.Fatalf("CATALOG hit shape wrong: %+v", hit)
	}
	// Folder hits carry the recursive size and parent folder.
	code, out = search("cats")
	results, _ = out["results"].([]any)
	if len(results) != 1 || results[0].(map[string]any)["type"] != "folder" {
		t.Fatalf("cats folder hit wrong: %+v", results)
	}
	// Empty query is NOT an error: recent-first, all live items.
	rec = doRequest(t, handleFileByID, "GET", "/api/files/search?q=", "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("empty q: %d, want 200", rec.Code)
	}
	out = decodeJSON(t, rec)
	results, _ = out["results"].([]any)
	if len(results) != 6 {
		t.Fatalf("empty q: %d results, want 6 (3 files + 3 folders)", len(results))
	}
	// Missing q behaves the same.
	rec = doRequest(t, handleFileByID, "GET", "/api/files/search", "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("missing q: %d, want 200", rec.Code)
	}
	// Starred filter: star one file, then only it matches starred=true.
	rec = doRequest(t, handleFileByID, "POST", "/api/files/"+fRoot+"/star", `{"starred":true}`, bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("star for filter test: %d", rec.Code)
	}
	rec = doRequest(t, handleFileByID, "GET", "/api/files/search?q=&starred=true", "", bearerHeaders())
	out = decodeJSON(t, rec)
	results, _ = out["results"].([]any)
	if len(results) != 1 || results[0].(map[string]any)["name"] != "cat.jpg" {
		t.Fatalf("starred=true: %+v", results)
	}
	rec = doRequest(t, handleFileByID, "GET", "/api/files/search?q=&starred=false", "", bearerHeaders())
	out = decodeJSON(t, rec)
	results, _ = out["results"].([]any)
	if len(results) != 5 {
		t.Fatalf("starred=false: %d results, want 5", len(results))
	}
	// No match is an empty list.
	code, out = search("zzz-no-such-thing")
	results, _ = out["results"].([]any)
	if len(results) != 0 {
		t.Fatalf("no-match search should be empty: %+v", results)
	}
	// Limit clamps the result count.
	rec = doRequest(t, handleFileByID, "GET", "/api/files/search?q=a&limit=1", "", bearerHeaders())
	out = decodeJSON(t, rec)
	results, _ = out["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("limit=1: %d results", len(results))
	}
	// Unauthenticated search is a 401.
	rec = doRequest(t, handleFileByID, "GET", "/api/files/search?q=cat", "", nil)
	if rec.Code != 401 {
		t.Fatalf("unauthenticated search: %d, want 401", rec.Code)
	}
	_ = fRoot
}

func TestFolderSizeRecursive(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	photos, y2026, _, _, _ := seedLibrary(t, s)
	// Root: photos holds dog.jpg (20) + 2026/CATALOG.pdf (30) = 50.
	rec := doRequest(t, handleFiles, "GET", "/api/files", "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("GET files: %d", rec.Code)
	}
	out := decodeJSON(t, rec)
	folders, _ := out["folders"].([]any)
	if len(folders) != 1 {
		t.Fatalf("root folders: %+v", folders)
	}
	if folders[0].(map[string]any)["size"] != float64(50) || folders[0].(map[string]any)["count"] != float64(2) {
		t.Fatalf("photos size/count wrong: %+v", folders[0])
	}
	// Inside photos: 2026 holds 30.
	rec = doRequest(t, handleFiles, "GET", "/api/files?folder_id="+photos, "", bearerHeaders())
	out = decodeJSON(t, rec)
	folders, _ = out["folders"].([]any)
	if len(folders) != 1 || folders[0].(map[string]any)["size"] != float64(30) {
		t.Fatalf("2026 size wrong: %+v", folders)
	}
	// The tree endpoint carries sizes too.
	rec = doRequest(t, handleFolders, "GET", "/api/folders?tree=1", "", bearerHeaders())
	if rec.Code != 200 {
		t.Fatalf("tree: %d", rec.Code)
	}
	out = decodeJSON(t, rec)
	tree, _ := out["folders"].([]any)
	byID := map[string]map[string]any{}
	for _, f := range tree {
		m := f.(map[string]any)
		byID[m["id"].(string)] = m
	}
	if byID[photos]["size"] != float64(50) || byID[y2026]["size"] != float64(30) {
		t.Fatalf("tree sizes wrong: photos=%v 2026=%v", byID[photos]["size"], byID[y2026]["size"])
	}
	if byID[photos]["path"] != "photos" || byID[y2026]["path"] != "photos/2026" {
		t.Fatalf("tree paths wrong: %+v", byID)
	}
}

func TestAuditFiltersHTTP(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	now := time.Now().Unix()
	seed := []AuditEntry{
		{Ts: now, Action: "upload-intent", FileID: "a1", Name: "photos/cat.jpg", Backend: "b1", Result: "ok"},
		{Ts: now, Action: "purge", FileID: "a2", Name: "photos/dog.jpg", Backend: "b1", Result: "ok"},
		{Ts: now, Action: "purge", FileID: "a3", Name: "docs/report.pdf", Backend: "b2", Result: "failed", Error: "object still present"},
		{Ts: now, Action: "login", Result: "failed", Error: "invalid username or password"},
	}
	for _, e := range seed {
		if err := s.AppendAudit(e); err != nil {
			t.Fatalf("AppendAudit: %v", err)
		}
	}
	audit := func(query string) []any {
		rec := doRequest(t, handleAudit, "GET", "/api/audit?"+query, "", bearerHeaders())
		if rec.Code != 200 {
			t.Fatalf("GET audit %q: %d: %s", query, rec.Code, rec.Body.String())
		}
		out := decodeJSON(t, rec)
		entries, _ := out["entries"].([]any)
		return entries
	}
	if got := audit("q=photos"); len(got) != 2 {
		t.Fatalf("q=photos: %d entries", len(got))
	}
	if got := audit("q=PHOTOS"); len(got) != 2 {
		t.Fatalf("q=PHOTOS (case-insensitive): %d entries", len(got))
	}
	if got := audit("q=still+present"); len(got) != 1 {
		t.Fatalf("q over error message: %d entries", len(got))
	}
	if got := audit("backend=b2&result=failed"); len(got) != 1 {
		t.Fatalf("backend+result: %d entries", len(got))
	}
	if got := audit("result=failed"); len(got) != 2 {
		t.Fatalf("result=failed: %d entries", len(got))
	}
	if got := audit("action=purge&q=dog"); len(got) != 1 {
		t.Fatalf("action+q: %d entries", len(got))
	}
	if got := audit(""); len(got) != 4 {
		t.Fatalf("unfiltered: %d entries, want 4", len(got))
	}
	if got := audit("q=zzz-no-such-thing"); len(got) != 0 {
		t.Fatalf("no-match filter: %d entries", len(got))
	}
	// The existing response shape is unchanged.
	rec := doRequest(t, handleAudit, "GET", "/api/audit?limit=2", "", bearerHeaders())
	out := decodeJSON(t, rec)
	if out["limit"] != float64(2) {
		t.Fatalf("limit echo wrong: %+v", out)
	}
	if entries, _ := out["entries"].([]any); len(entries) != 2 {
		t.Fatalf("limit=2: %d entries", len(entries))
	}
}

func TestAuditTotalHTTP(t *testing.T) {
	testSecretKey(t)
	resetSettingsCache(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	now := time.Now().Unix()
	seed := []AuditEntry{
		{Ts: now, Action: "upload-intent", FileID: "a1", Name: "photos/cat.jpg", Backend: "b1", Result: "ok"},
		{Ts: now, Action: "purge", FileID: "a2", Name: "photos/dog.jpg", Backend: "b1", Result: "ok"},
		{Ts: now, Action: "purge", FileID: "a3", Name: "docs/report.pdf", Backend: "b2", Result: "failed", Error: "object still present"},
		{Ts: now, Action: "login", Result: "failed", Error: "invalid username or password"},
	}
	for _, e := range seed {
		if err := s.AppendAudit(e); err != nil {
			t.Fatalf("AppendAudit: %v", err)
		}
	}
	total := func(query string) (float64, int) {
		rec := doRequest(t, handleAudit, "GET", "/api/audit?"+query, "", bearerHeaders())
		if rec.Code != 200 {
			t.Fatalf("GET audit %q: %d: %s", query, rec.Code, rec.Body.String())
		}
		out := decodeJSON(t, rec)
		entries, _ := out["entries"].([]any)
		total, _ := out["total"].(float64)
		return total, len(entries)
	}
	// Unfiltered: total is the whole log.
	if got, _ := total(""); got != 4 {
		t.Fatalf("unfiltered total: %v, want 4", got)
	}
	// Action filter: total counts only the matching rows.
	if got, _ := total("action=purge"); got != 2 {
		t.Fatalf("action=purge total: %v, want 2", got)
	}
	if got, _ := total("result=failed"); got != 2 {
		t.Fatalf("result=failed total: %v, want 2", got)
	}
	if got, _ := total("q=zzz-no-such-thing"); got != 0 {
		t.Fatalf("no-match total: %v, want 0", got)
	}
	// total ignores the page limit: limit=2 still reports all 4.
	if got, n := total("limit=2"); got != 4 || n != 2 {
		t.Fatalf("limit=2: total=%v entries=%d, want 4, 2", got, n)
	}
}
