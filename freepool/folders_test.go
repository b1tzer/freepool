package main

// Metadata-only folders (v0.5.0): unit tests for the path helpers,
// the cycle check, the recursive delete and the legacy migration.
// The store-level folder behavior runs in the conformance suite
// (store_conformance_test.go) against every Store implementation;
// the HTTP surface is covered in folders_api_test.go.

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// oldSchemaDB creates a database with the PRE-v0.5 schema (no
// folders table, no files.folder_id) and inserts the given legacy
// rows — the same shape the live freepool.db had before the upgrade.
// Opening it with openSQLStore must add the column + table (the
// probe-then-ALTER path), and migrateFolders must then convert it.
func oldSchemaDB(t *testing.T, rows ...*fileRecord) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`CREATE TABLE backends(
			name TEXT PRIMARY KEY, endpoint TEXT, bucket TEXT, region TEXT,
			capacity_bytes INTEGER, public_endpoint TEXT)`,
		`CREATE TABLE files(
			id TEXT PRIMARY KEY, name TEXT, size INTEGER, sha256 TEXT,
			content_type TEXT, backend TEXT, bucket TEXT, obj_key TEXT,
			status TEXT, created_at INTEGER, version INTEGER DEFAULT 1,
			expires_at INTEGER, deleted_at INTEGER)`,
		`CREATE TABLE settings(key_name TEXT PRIMARY KEY, value TEXT)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if _, err := db.Exec(`INSERT INTO backends VALUES ('u3','https://u3.example','b','auto',1000,NULL)`); err != nil {
		t.Fatalf("insert backend: %v", err)
	}
	for _, f := range rows {
		if _, err := db.Exec(
			`INSERT INTO files VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			f.ID, f.Name, f.Size, f.SHA256, f.ContentType, f.Backend,
			f.Bucket, f.ObjKey, f.Status, f.CreatedAt, f.Version,
			nullableInt(f.ExpiresAt), nullableInt(f.DeletedAt)); err != nil {
			t.Fatalf("insert file %s: %v", f.ID, err)
		}
	}
	return path
}

func TestMigrateFoldersOldSchema(t *testing.T) {
	now := time.Now().Unix()
	path := oldSchemaDB(t,
		&fileRecord{FileRow: FileRow{ID: "m1", Name: "照片/2026/a.jpg", Size: 100, ContentType: "image/jpeg", Backend: "u3", Bucket: "b", ObjKey: "m1/照片%2F2026%2Fa.jpg", Status: "completed", CreatedAt: now, Version: 1}},
		&fileRecord{FileRow: FileRow{ID: "m2", Name: "照片/2026/b.jpg", Size: 200, ContentType: "image/jpeg", Backend: "u3", Bucket: "b", ObjKey: "m2/照片%2F2026%2Fb.jpg", Status: "completed", CreatedAt: now, Version: 1}},
		&fileRecord{FileRow: FileRow{ID: "m3", Name: "照片/cover.png", Size: 50, ContentType: "image/png", Backend: "u3", Bucket: "b", ObjKey: "m3/cover.png", Status: "completed", CreatedAt: now, Version: 1}},
		&fileRecord{FileRow: FileRow{ID: "m4", Name: "root.txt", Size: 10, ContentType: "text/plain", Backend: "u3", Bucket: "b", ObjKey: "m4/root.txt", Status: "completed", CreatedAt: now, Version: 1}},
		// The live DB's 2 expired test rows migrate like any other file.
		&fileRecord{FileRow: FileRow{ID: "m5", Name: "verify/komodo-migration.bin", Size: 65536, ContentType: "application/octet-stream", Backend: "u3", Bucket: "b", ObjKey: "m5/verify/komodo-migration.bin", Status: "expired", CreatedAt: now, Version: 1}, ExpiresAt: ptrInt64(now - 10)},
	)
	s, err := openSQLStore(dialectSQLite, path)
	if err != nil {
		t.Fatalf("openSQLStore on old schema: %v", err)
	}
	defer s.Close()
	n, err := migrateFolders(s)
	if err != nil {
		t.Fatalf("migrateFolders: %v", err)
	}
	if n != 4 { // m1, m2, m3, m5 (m4 has no "/")
		t.Fatalf("migrated %d files, want 4", n)
	}
	// Second run is a no-op (idempotent): no "/" names remain.
	if n, err := migrateFolders(s); err != nil || n != 0 {
		t.Fatalf("second migrateFolders: n=%d err=%v (want 0, nil)", n, err)
	}
	// Folders materialised: 照片 > 2026, 照片, verify.
	photos, err := s.GetFolderByParentAndName("", "照片")
	if err != nil {
		t.Fatalf("照片 folder: %v", err)
	}
	y2026, err := s.GetFolderByParentAndName(photos.ID, "2026")
	if err != nil {
		t.Fatalf("2026 folder: %v", err)
	}
	verify, err := s.GetFolderByParentAndName("", "verify")
	if err != nil {
		t.Fatalf("verify folder: %v", err)
	}
	// Names are basenames, folder_ids point at the right folders,
	// object keys are untouched (never re-keyed).
	checks := []struct {
		id, name, folder, key string
	}{
		{"m1", "a.jpg", y2026.ID, "m1/照片%2F2026%2Fa.jpg"},
		{"m2", "b.jpg", y2026.ID, "m2/照片%2F2026%2Fb.jpg"},
		{"m3", "cover.png", photos.ID, "m3/cover.png"},
		{"m4", "root.txt", "", "m4/root.txt"},
		{"m5", "komodo-migration.bin", verify.ID, "m5/verify/komodo-migration.bin"},
	}
	for _, c := range checks {
		f, err := s.GetFile(c.id)
		if err != nil {
			t.Fatalf("GetFile %s: %v", c.id, err)
		}
		if f.Name != c.name || f.FolderID != c.folder || f.ObjKey != c.key {
			t.Fatalf("file %s: got name=%q folder=%q key=%q, want %q %q %q",
				c.id, f.Name, f.FolderID, f.ObjKey, c.name, c.folder, c.key)
		}
	}
	// Virtual paths round-trip to the original names.
	for _, c := range []struct{ id, want string }{
		{"m1", "照片/2026/a.jpg"}, {"m3", "照片/cover.png"},
		{"m4", "root.txt"}, {"m5", "verify/komodo-migration.bin"},
	} {
		f, _ := s.GetFile(c.id)
		p, err := virtualPath(s, f.FileRow)
		if err != nil || p != c.want {
			t.Fatalf("virtualPath %s: got %q err %v, want %q", c.id, p, err, c.want)
		}
	}
	// Regression (live v0.5.0 catch): creating a NEW file on this
	// ALTER-migrated database must land every column in the right
	// place. The old positional INSERT assumed the fresh-DDL order
	// (folder_id third), but ALTER appends folder_id last, so the
	// values shifted by one and folder_id got NULL (NOT NULL failed).
	// The explicit column list in CreateFile fixes it; this asserts
	// the write + read-back on the migrated schema.
	newFile := &fileRecord{FileRow: FileRow{
		ID: "m6", Name: "new.bin", FolderID: y2026.ID, Size: 1234,
		SHA256: "aabbcc", ContentType: "application/octet-stream",
		Backend: "u3", Bucket: "b", ObjKey: "m6", Status: "completed",
		CreatedAt: now, Version: 1,
	}}
	if err := s.CreateFile(newFile); err != nil {
		t.Fatalf("CreateFile on migrated schema: %v", err)
	}
	got, err := s.GetFile("m6")
	if err != nil {
		t.Fatalf("GetFile m6: %v", err)
	}
	if got.Name != "new.bin" || got.FolderID != y2026.ID || got.Size != 1234 ||
		got.SHA256 != "aabbcc" || got.ObjKey != "m6" || got.Status != "completed" {
		t.Fatalf("m6 read back wrong: %+v", got.FileRow)
	}
}

func TestFolderPathHelpers(t *testing.T) {
	s := testStore(t)
	now := time.Now().Unix()
	photos := &Folder{ID: "f-photos", ParentID: "", Name: "照片", CreatedAt: now, UpdatedAt: now}
	y2026 := &Folder{ID: "f-2026", ParentID: "f-photos", Name: "2026", CreatedAt: now, UpdatedAt: now}
	for _, f := range []*Folder{photos, y2026} {
		if err := s.CreateFolder(f); err != nil {
			t.Fatalf("CreateFolder %s: %v", f.Name, err)
		}
	}
	// resolveFolderPath: "" is the root, segments resolve one by one.
	if id, err := resolveFolderPath(s, ""); err != nil || id != "" {
		t.Fatalf("resolve root: id=%q err=%v", id, err)
	}
	if id, err := resolveFolderPath(s, "照片/2026/"); err != nil || id != "f-2026" {
		t.Fatalf("resolve 照片/2026: id=%q err=%v", id, err)
	}
	if _, err := resolveFolderPath(s, "照片/2030"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("resolve missing segment: got %v, want ErrNotFound", err)
	}
	// folderPath is the breadcrumb, root first.
	chain, err := folderPath(s, "f-2026")
	if err != nil {
		t.Fatalf("folderPath: %v", err)
	}
	if len(chain) != 3 || chain[0].ID != "" || chain[1].ID != "f-photos" || chain[2].ID != "f-2026" {
		t.Fatalf("breadcrumb wrong: %+v", chain)
	}
	// virtualPath joins the chain + basename.
	p, err := virtualPath(s, FileRow{ID: "x", Name: "a.jpg", FolderID: "f-2026"})
	if err != nil || p != "照片/2026/a.jpg" {
		t.Fatalf("virtualPath: got %q err %v", p, err)
	}
	if p, err := virtualPath(s, FileRow{ID: "y", Name: "root.txt"}); err != nil || p != "root.txt" {
		t.Fatalf("virtualPath root: got %q err %v", p, err)
	}
	// ensureFolderPath creates missing segments and reuses existing ones.
	id, err := ensureFolderPath(s, []string{"照片", "2026", "01"})
	if err != nil {
		t.Fatalf("ensureFolderPath: %v", err)
	}
	if _, err := s.GetFolder(id); err != nil {
		t.Fatalf("created folder missing: %v", err)
	}
	if id2, err := ensureFolderPath(s, []string{"照片", "2026"}); err != nil || id2 != "f-2026" {
		t.Fatalf("ensureFolderPath existing: id=%q err=%v", id2, err)
	}
}

func TestFolderNameValidation(t *testing.T) {
	for _, bad := range []string{"", "a/b", "..", ".", "a\x00b"} {
		if err := validateFolderName(bad); err == nil {
			t.Fatalf("validateFolderName(%q) should fail", bad)
		}
	}
	for _, ok := range []string{"照片", "2026", "my folder", "a-b_c"} {
		if err := validateFolderName(ok); err != nil {
			t.Fatalf("validateFolderName(%q): %v", ok, err)
		}
	}
	if _, _, err := splitLegacyName("a//b"); err == nil {
		t.Fatalf("splitLegacyName should reject //")
	}
	if _, _, err := splitLegacyName("/lead"); err == nil {
		t.Fatalf("splitLegacyName should reject leading /")
	}
	segs, base, err := splitLegacyName("照片/2026/a.jpg")
	if err != nil || base != "a.jpg" || len(segs) != 2 || segs[0] != "照片" || segs[1] != "2026" {
		t.Fatalf("splitLegacyName: segs=%v base=%q err=%v", segs, base, err)
	}
}

func TestFolderCyclePrevention(t *testing.T) {
	s := testStore(t)
	now := time.Now().Unix()
	a := &Folder{ID: "c-a", ParentID: "", Name: "a", CreatedAt: now, UpdatedAt: now}
	b := &Folder{ID: "c-b", ParentID: "c-a", Name: "b", CreatedAt: now, UpdatedAt: now}
	c := &Folder{ID: "c-c", ParentID: "c-b", Name: "c", CreatedAt: now, UpdatedAt: now}
	for _, f := range []*Folder{a, b, c} {
		if err := s.CreateFolder(f); err != nil {
			t.Fatalf("CreateFolder: %v", err)
		}
	}
	// c is below a: moving a into c (or into itself) would cycle.
	if ok, err := isDescendantOf(s, "c-c", "c-a"); err != nil || !ok {
		t.Fatalf("isDescendantOf(c, a): ok=%v err=%v (want true)", ok, err)
	}
	if ok, err := isDescendantOf(s, "c-a", "c-a"); err != nil || !ok {
		t.Fatalf("isDescendantOf(a, a): ok=%v err=%v (want true)", ok, err)
	}
	if ok, err := isDescendantOf(s, "c-a", "c-c"); err != nil || ok {
		t.Fatalf("isDescendantOf(a, c): ok=%v err=%v (want false)", ok, err)
	}
	if ok, err := isDescendantOf(s, "", "c-a"); err != nil || ok {
		t.Fatalf("isDescendantOf(root, a): ok=%v err=%v (want false)", ok, err)
	}
}

func TestDeleteFolderTree(t *testing.T) {
	s := testStore(t)
	saveBackends(t, s, Backend{Name: "d1", Endpoint: "https://d1.example", Bucket: "b", Region: "auto", CapacityBytes: 10000})
	now := time.Now().Unix()
	root := &Folder{ID: "d-root", ParentID: "", Name: "docs", CreatedAt: now, UpdatedAt: now}
	sub := &Folder{ID: "d-sub", ParentID: "d-root", Name: "sub", CreatedAt: now, UpdatedAt: now}
	empty := &Folder{ID: "d-empty", ParentID: "", Name: "empty", CreatedAt: now, UpdatedAt: now}
	for _, f := range []*Folder{root, sub, empty} {
		if err := s.CreateFolder(f); err != nil {
			t.Fatalf("CreateFolder: %v", err)
		}
	}
	// One live file in docs, one in docs/sub, one at root.
	for _, f := range []*fileRecord{
		newFile("d-f1", "d1", 100, "completed", now, nil),
		newFile("d-f2", "d1", 200, "completed", now, nil),
		newFile("d-f3", "d1", 300, "completed", now, nil),
	} {
		if err := s.CreateFile(f); err != nil {
			t.Fatalf("CreateFile: %v", err)
		}
	}
	if _, err := s.MoveFile("d-f1", "d-root"); err != nil {
		t.Fatalf("MoveFile f1: %v", err)
	}
	if _, err := s.MoveFile("d-f2", "d-sub"); err != nil {
		t.Fatalf("MoveFile f2: %v", err)
	}
	// Empty folder deletes immediately: no files trashed.
	trashed, deleted, err := deleteFolderTree(s, "d-empty", now)
	if err != nil || trashed != 0 || deleted != 1 {
		t.Fatalf("delete empty: trashed=%d deleted=%d err=%v (want 0, 1)", trashed, deleted, err)
	}
	if _, err := s.GetFolder("d-empty"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty folder should be gone, got %v", err)
	}
	// Non-empty folder: both files to trash, both folder rows gone.
	trashed, deleted, err = deleteFolderTree(s, "d-root", now)
	if err != nil || trashed != 2 || deleted != 2 {
		t.Fatalf("delete docs: trashed=%d deleted=%d err=%v (want 2, 2)", trashed, deleted, err)
	}
	for _, id := range []string{"d-f1", "d-f2"} {
		f, err := s.GetFile(id)
		if err != nil || f.Status != "deleted" {
			t.Fatalf("file %s after folder delete: %+v err %v", id, f, err)
		}
	}
	// Root file untouched.
	if f, err := s.GetFile("d-f3"); err != nil || f.Status != "completed" {
		t.Fatalf("root file changed: %+v err %v", f, err)
	}
	// Restoring a file whose folder is gone re-parents it to root:
	// that rule lives in the handler, but the store move it relies
	// on is covered here.
	if applied, err := s.MoveFile("d-f1", ""); err != nil || !applied {
		t.Fatalf("MoveFile to root: applied=%v err=%v", applied, err)
	}
	if err := s.Restore("d-f1"); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if f, _ := s.GetFile("d-f1"); f.FolderID != "" || f.Status != "completed" {
		t.Fatalf("restored file: %+v", f)
	}
}

func TestMoveFileConcurrency(t *testing.T) {
	s := testStore(t)
	saveBackends(t, s, Backend{Name: "m1", Endpoint: "https://m1.example", Bucket: "b", Region: "auto", CapacityBytes: 10000})
	now := time.Now().Unix()
	for _, f := range []*Folder{
		{ID: "mv-a", ParentID: "", Name: "a", CreatedAt: now, UpdatedAt: now},
		{ID: "mv-b", ParentID: "", Name: "b", CreatedAt: now, UpdatedAt: now},
	} {
		if err := s.CreateFolder(f); err != nil {
			t.Fatalf("CreateFolder: %v", err)
		}
	}
	if err := s.CreateFile(newFile("mv-f1", "m1", 100, "completed", now, nil)); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	// Two concurrent moves from the same read folder (""): the
	// conditional write lets exactly one win; the loser reports
	// applied=false and the handler returns 409. Same pattern as
	// the purge-claim race in concurrency_test.go.
	start := make(chan struct{})
	results := make(chan bool, 2)
	for _, target := range []string{"mv-a", "mv-b"} {
		go func(target string) {
			<-start
			applied, err := s.MoveFile("mv-f1", target)
			if err != nil {
				t.Errorf("MoveFile %s: %v", target, err)
				results <- false
				return
			}
			results <- applied
		}(target)
	}
	close(start)
	wins := 0
	for i := 0; i < 2; i++ {
		if <-results {
			wins++
		}
	}
	if wins != 1 {
		t.Fatalf("concurrent moves: %d winners, want exactly 1", wins)
	}
	// Moving a missing file is ErrNotFound; moving to a missing
	// folder is the handler's 400 (the store does not resolve
	// folders — MoveFile only guards the file row).
	if _, err := s.MoveFile("mv-missing", "mv-a"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("MoveFile missing: got %v, want ErrNotFound", err)
	}
}
