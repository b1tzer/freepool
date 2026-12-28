package main

import (
	"path/filepath"
	"testing"
	"time"
)

func testStore(t *testing.T) Store {
	t.Helper()
	s, err := openSQLStore(dialectSQLite, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("openSQLStore: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// saveBackends saves the whole backend list in one call, preserving
// backends.json order (the store records the insertion index).
func saveBackends(t *testing.T, s Store, backends ...Backend) {
	t.Helper()
	if err := s.SaveBackends(backends); err != nil {
		t.Fatalf("SaveBackends: %v", err)
	}
}

func insertBackend(t *testing.T, s Store, name, endpoint string, capacity int64) {
	t.Helper()
	if err := s.SaveBackends([]Backend{{Name: name, Endpoint: endpoint, Bucket: "b", Region: "auto", CapacityBytes: capacity}}); err != nil {
		t.Fatalf("insert backend: %v", err)
	}
}

func insertFile(t *testing.T, s Store, id, backend string, size int64, status string) {
	t.Helper()
	if err := s.CreateFile(&fileRecord{FileRow: FileRow{
		ID: id, Name: "f", Size: size, ContentType: "text/plain",
		Backend: backend, Bucket: "b", ObjKey: "k", Status: status,
		CreatedAt: 1, Version: 1,
	}}); err != nil {
		t.Fatalf("insert file: %v", err)
	}
}

// 3. Placement (best-fit, decided 2026-12-16): among backends whose
// effective free space fits the file, pick the SMALLEST effective
// free space; a backend with no effective room is skipped; nothing
// fits -> nil.
func TestPlacementBestFit(t *testing.T) {
	// Exercise the 85% cap explicitly; the default is 100% (no reserve).
	setWriteStopFraction(t, 0.85)
	s := testStore(t)
	saveBackends(t, s,
		Backend{Name: "r2", Endpoint: "https://r2.example", Bucket: "b", Region: "auto", CapacityBytes: 1000},
		Backend{Name: "b2", Endpoint: "https://b2.example", Bucket: "b", Region: "auto", CapacityBytes: 2000},
		Backend{Name: "u3", Endpoint: "https://u3.example", Bucket: "b", Region: "auto", CapacityBytes: 100},
	)
	// Effective free: r2 850, b2 1700, u3 85. A 100-byte file does not
	// fit u3 (85); best-fit picks r2 (850), the smaller of r2/b2.
	b, err := pickBackend(s, 100)
	if err != nil || b == nil || b.Name != "r2" {
		t.Fatalf("expected r2, got %+v err %v", b, err)
	}
	// A 50-byte file fits u3 (85) and u3 is the smallest -> u3 wins.
	b, err = pickBackend(s, 50)
	if err != nil || b == nil || b.Name != "u3" {
		t.Fatalf("expected u3, got %+v err %v", b, err)
	}
	// Fill r2 with a completed 800-byte file -> r2 free is 50, too
	// small for 100 bytes; b2 (1700) wins.
	insertFile(t, s, "x", "r2", 800, "completed")
	b, err = pickBackend(s, 100)
	if err != nil || b == nil || b.Name != "b2" {
		t.Fatalf("expected b2, got %+v err %v", b, err)
	}
	// Nothing fits a 2000-byte file.
	b, err = pickBackend(s, 2000)
	if err != nil || b != nil {
		t.Fatalf("expected nil, got %+v err %v", b, err)
	}
}

// 4. Best-fit on the real backends: small files fill the small U3 pool
// first; a file bigger than U3's remaining effective space overflows
// to Garage. 85% write-stop still applies.
func TestPlacementBestFitRealBackendsAndWriteStop(t *testing.T) {
	// Exercise the 85% cap explicitly; the default is 100% (no reserve).
	setWriteStopFraction(t, 0.85)
	s := testStore(t)
	saveBackends(t, s,
		Backend{Name: "u3", Endpoint: "https://u3.altare.global", Bucket: "b", Region: "auto", CapacityBytes: 10 * 1024 * 1024 * 1024},
		Backend{Name: "garage", Endpoint: "http://127.0.0.1:3900", Bucket: "b", Region: "auto", CapacityBytes: 100 * 1024 * 1024 * 1024},
	)
	// 1 MiB fits U3 (effective ~8.5 GiB) and U3 is smaller -> u3.
	b, err := pickBackend(s, 1*1024*1024)
	if err != nil || b == nil || b.Name != "u3" {
		t.Fatalf("small file should go to u3, got %+v err %v", b, err)
	}
	// 9 GiB exceeds U3's effective free (~8.5 GiB) -> garage.
	b, err = pickBackend(s, 9*1024*1024*1024)
	if err != nil || b == nil || b.Name != "garage" {
		t.Fatalf("9 GiB file should overflow to garage, got %+v err %v", b, err)
	}

	// 85% write-stop: 800 of 1000 nominal used -> a 100-byte file does
	// not fit (effective free is 850-800=50).
	s3 := testStore(t)
	insertBackend(t, s3, "r2", "https://r2.example", 1000)
	insertFile(t, s3, "x", "r2", 800, "completed")
	b, err = pickBackend(s3, 100)
	if err != nil || b != nil {
		t.Fatalf("85%% cap should block at 800/1000 used, got %+v err %v", b, err)
	}
	b, err = pickBackend(s3, 50)
	if err != nil || b == nil || b.Name != "r2" {
		t.Fatalf("50-byte file should fit, got %+v err %v", b, err)
	}
}

// Multipart rows must outlive a slow large upload: a 9 GiB multipart
// takes ~17 min on these disks, past the 15-min single-PUT lease
// (2026-12-17: /api/complete 410d on an existing object).
func TestMultipartLeaseLongerThanSinglePut(t *testing.T) {
	if MultipartLeaseSeconds <= UploadExpires {
		t.Fatalf("MultipartLeaseSeconds=%d, want > UploadExpires=%d",
			MultipartLeaseSeconds, UploadExpires)
	}
}

// TestClientEndpoint: presigned (client-facing) URLs use
// PublicEndpoint when set, else Endpoint. Server-side calls always
// use Endpoint; this helper is only for the presign sites.
func TestClientEndpoint(t *testing.T) {
	internal := Backend{Name: "d", Endpoint: "http://pool-agent:3900", Bucket: "pool", Region: "pool"}
	if got := internal.clientEndpoint(); got != "http://pool-agent:3900" {
		t.Fatalf("no public endpoint: got %q", got)
	}
	pub := internal
	pub.PublicEndpoint = "http://localhost:3900"
	if got := pub.clientEndpoint(); got != "http://localhost:3900" {
		t.Fatalf("public endpoint: got %q", got)
	}
}

// TestEnsureUpdatedAtColumnBackfills covers the updated_at
// migration: rows whose updated_at is NULL (written before the
// column existed) get updated_at = created_at when the migration
// runs. It nulls the column on a fresh store and re-runs the
// migration, which is the same code path openSQLStore runs on an
// old database (probe, then backfill).
func TestEnsureUpdatedAtColumnBackfills(t *testing.T) {
	s := testStore(t)
	ss, ok := s.(*sqlStore)
	if !ok {
		t.Fatalf("testStore is not *sqlStore")
	}
	saveBackends(t, s, Backend{Name: "m1", Endpoint: "https://m1.example", Bucket: "b", Region: "auto", CapacityBytes: 10000})
	old := time.Now().Unix() - 3600
	f := newFile("m1-f1", "m1", 100, "completed", old, nil)
	f.Name = "a.txt"
	if err := s.CreateFile(f); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	// Simulate a pre-migration row: updated_at NULL.
	if _, err := ss.db.Exec("UPDATE files SET updated_at = NULL WHERE id = ?", "m1-f1"); err != nil {
		t.Fatalf("null out updated_at: %v", err)
	}
	// Re-run the migration (what openSQLStore does on startup).
	ensureUpdatedAtColumn(ss.db)
	got, err := s.GetFile("m1-f1")
	if err != nil || got.UpdatedAt != old || got.CreatedAt != old {
		t.Fatalf("backfill must set updated_at=created_at=%d, got %+v err %v", old, got, err)
	}
	// Idempotent: a second run leaves it alone.
	ensureUpdatedAtColumn(ss.db)
	got, err = s.GetFile("m1-f1")
	if err != nil || got.UpdatedAt != old {
		t.Fatalf("second migration run must keep updated_at=%d, got %+v err %v", old, got, err)
	}
}
