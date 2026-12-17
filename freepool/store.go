package main

// SQLite metadata store. Only file metadata and the file -> backend
// mapping live here; file bytes never touch this server.
//
// Schema mirrors freepool.py v2 (2026-12-14): files carry a version,
// an intent-lease expiry (expires_at) and a soft-delete timestamp
// (deleted_at). Older databases are migrated on open.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"time"

	_ "modernc.org/sqlite"
)

type Backend struct {
	Name          string `json:"name"`
	Endpoint      string `json:"endpoint"`
	Bucket        string `json:"bucket"`
	Region        string `json:"region"`
	CapacityBytes int64  `json:"capacity_bytes"`
}

type FileRow struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256,omitempty"`
	ContentType string `json:"content_type"`
	Backend     string `json:"backend"`
	Bucket      string `json:"bucket"`
	ObjKey      string `json:"key"`
	Status      string `json:"status"`
	CreatedAt   int64  `json:"created_at"`
	Version     int    `json:"version"`
	DeletedAt   *int64 `json:"deleted_at,omitempty"`
}

func openDB(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	// One connection: SQLite + a single writer avoids locking surprises,
	// and this service is personal-use scale.
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`
		CREATE TABLE IF NOT EXISTS backends(
			name TEXT PRIMARY KEY, endpoint TEXT, bucket TEXT, region TEXT,
			capacity_bytes INTEGER);
		CREATE TABLE IF NOT EXISTS files(
			id TEXT PRIMARY KEY, name TEXT, size INTEGER, sha256 TEXT,
			content_type TEXT, backend TEXT, bucket TEXT, obj_key TEXT,
			status TEXT, created_at INTEGER, version INTEGER DEFAULT 1,
			expires_at INTEGER, deleted_at INTEGER,
			FOREIGN KEY(backend) REFERENCES backends(name));
	`)
	if err != nil {
		return nil, err
	}
	// Migrate pre-2026-12-14 databases that lack the new columns.
	rows, err := db.Query("PRAGMA table_info(files)")
	if err != nil {
		return nil, err
	}
	cols := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return nil, err
		}
		cols[name] = true
	}
	rows.Close()
	for col, ddl := range map[string]string{
		"version":    "INTEGER DEFAULT 1",
		"expires_at": "INTEGER",
		"deleted_at": "INTEGER",
	} {
		if !cols[col] {
			if _, err := db.Exec(fmt.Sprintf("ALTER TABLE files ADD COLUMN %s %s", col, ddl)); err != nil {
				return nil, err
			}
		}
	}
	return db, nil
}

func loadBackends(db *sql.DB, configPath string) ([]Backend, error) {
	data, err := os.ReadFile(configPath)
	if err != nil {
		return nil, err
	}
	var cfg struct {
		Backends []Backend `json:"backends"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, err
	}
	for _, b := range cfg.Backends {
		if _, err := db.Exec(
			"INSERT OR REPLACE INTO backends VALUES (?,?,?,?,?)",
			b.Name, b.Endpoint, b.Bucket, b.Region, b.CapacityBytes); err != nil {
			return nil, err
		}
	}
	return cfg.Backends, nil
}

func backendUsage(db *sql.DB, name string) (int64, error) {
	var used sql.NullInt64
	err := db.QueryRow(
		"SELECT COALESCE(SUM(size),0) FROM files WHERE backend=? "+
			"AND status='completed' AND deleted_at IS NULL", name).Scan(&used)
	if err != nil {
		return 0, err
	}
	return used.Int64, nil
}

func backendReserved(db *sql.DB, name string) (int64, error) {
	var reserved sql.NullInt64
	err := db.QueryRow(
		"SELECT COALESCE(SUM(size),0) FROM files WHERE backend=? "+
			"AND status IN ('initiated','multipart') "+
			"AND expires_at IS NOT NULL AND expires_at > ?",
		name, time.Now().Unix()).Scan(&reserved)
	if err != nil {
		return 0, err
	}
	return reserved.Int64, nil
}

func effectiveCapacity(capacity int64) int64 {
	return int64(float64(capacity) * WriteStopFraction)
}

func effectiveFree(db *sql.DB, b Backend) (int64, error) {
	used, err := backendUsage(db, b.Name)
	if err != nil {
		return 0, err
	}
	reserved, err := backendReserved(db, b.Name)
	if err != nil {
		return 0, err
	}
	return effectiveCapacity(b.CapacityBytes) - used - reserved, nil
}

// pickBackend implements best-fit placement (decided 2026-12-16,
// superseding the 2026-12-14 tiered rule that preferred Oracle for
// large files): among backends whose effective free space (85% cap
// minus used minus reserved) fits the file, pick the one with the
// SMALLEST effective free space, so small pools fill first and large
// pools stay available for files only they can hold. A backend only
// qualifies if its effective free space fits the file; nothing fits
// -> nil, nil.
func pickBackend(db *sql.DB, size int64) (*Backend, error) {
	rows, err := db.Query("SELECT name, endpoint, bucket, region, capacity_bytes FROM backends")
	if err != nil {
		return nil, err
	}
	var all []Backend
	for rows.Next() {
		var b Backend
		if err := rows.Scan(&b.Name, &b.Endpoint, &b.Bucket, &b.Region, &b.CapacityBytes); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Materialize the rows first: with MaxOpenConns(1), calling
	// effectiveFree (another query) while the rows cursor is still
	// open deadlocks waiting for the one connection.
	type candidate struct {
		b    Backend
		free int64
	}
	var candidates []candidate
	for _, b := range all {
		free, err := effectiveFree(db, b)
		if err != nil {
			return nil, err
		}
		if free >= size {
			candidates = append(candidates, candidate{b, free})
		}
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	best := candidates[0]
	for _, c := range candidates[1:] {
		if c.free < best.free {
			best = c
		}
	}
	return &best.b, nil
}

func backendByName(db *sql.DB, name string) (*Backend, error) {
	var b Backend
	err := db.QueryRow(
		"SELECT name, endpoint, bucket, region, capacity_bytes FROM backends WHERE name=?",
		name).Scan(&b.Name, &b.Endpoint, &b.Bucket, &b.Region, &b.CapacityBytes)
	if err != nil {
		return nil, err
	}
	return &b, nil
}
