package main

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := openDB(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func insertBackend(t *testing.T, db *sql.DB, name, endpoint string, capacity int64) {
	t.Helper()
	if _, err := db.Exec("INSERT INTO backends VALUES (?,?,?,?,?)",
		name, endpoint, "b", "auto", capacity); err != nil {
		t.Fatalf("insert backend: %v", err)
	}
}

func insertFile(t *testing.T, db *sql.DB, id, backend string, size int64, status string) {
	t.Helper()
	if _, err := db.Exec(
		"INSERT INTO files VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)",
		id, "f", size, nil, "text/plain", backend, "b", "k", status, 1, 1, nil, nil); err != nil {
		t.Fatalf("insert file: %v", err)
	}
}

// 3. Placement (best-fit, decided 2026-12-16): among backends whose
// effective free space fits the file, pick the SMALLEST effective
// free space; a backend with no effective room is skipped; nothing
// fits -> nil.
func TestPlacementBestFit(t *testing.T) {
	db := testDB(t)
	insertBackend(t, db, "r2", "https://r2.example", 1000)
	insertBackend(t, db, "b2", "https://b2.example", 2000)
	insertBackend(t, db, "u3", "https://u3.example", 100)
	// Effective free: r2 850, b2 1700, u3 85. A 100-byte file does not
	// fit u3 (85); best-fit picks r2 (850), the smaller of r2/b2.
	b, err := pickBackend(db, 100)
	if err != nil || b == nil || b.Name != "r2" {
		t.Fatalf("expected r2, got %+v err %v", b, err)
	}
	// A 50-byte file fits u3 (85) and u3 is the smallest -> u3 wins.
	b, err = pickBackend(db, 50)
	if err != nil || b == nil || b.Name != "u3" {
		t.Fatalf("expected u3, got %+v err %v", b, err)
	}
	// Fill r2 with a completed 800-byte file -> r2 free is 50, too
	// small for 100 bytes; b2 (1700) wins.
	insertFile(t, db, "x", "r2", 800, "completed")
	b, err = pickBackend(db, 100)
	if err != nil || b == nil || b.Name != "b2" {
		t.Fatalf("expected b2, got %+v err %v", b, err)
	}
	// Nothing fits a 2000-byte file.
	b, err = pickBackend(db, 2000)
	if err != nil || b != nil {
		t.Fatalf("expected nil, got %+v err %v", b, err)
	}
}

// 4. Best-fit on the real backends: small files fill the small U3 pool
// first; a file bigger than U3's remaining effective space overflows
// to Garage. 85% write-stop still applies.
func TestPlacementBestFitRealBackendsAndWriteStop(t *testing.T) {
	db := testDB(t)
	insertBackend(t, db, "u3", "https://u3.altare.global", 10*1024*1024*1024)
	insertBackend(t, db, "garage", "http://127.0.0.1:3900", 100*1024*1024*1024)
	// 1 MiB fits U3 (effective ~8.5 GiB) and U3 is smaller -> u3.
	b, err := pickBackend(db, 1*1024*1024)
	if err != nil || b == nil || b.Name != "u3" {
		t.Fatalf("small file should go to u3, got %+v err %v", b, err)
	}
	// 9 GiB exceeds U3's effective free (~8.5 GiB) -> garage.
	b, err = pickBackend(db, 9*1024*1024*1024)
	if err != nil || b == nil || b.Name != "garage" {
		t.Fatalf("9 GiB file should overflow to garage, got %+v err %v", b, err)
	}

	// 85% write-stop: 800 of 1000 nominal used -> a 100-byte file does
	// not fit (effective free is 850-800=50).
	db3 := testDB(t)
	insertBackend(t, db3, "r2", "https://r2.example", 1000)
	insertFile(t, db3, "x", "r2", 800, "completed")
	b, err = pickBackend(db3, 100)
	if err != nil || b != nil {
		t.Fatalf("85%% cap should block at 800/1000 used, got %+v err %v", b, err)
	}
	b, err = pickBackend(db3, 50)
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
