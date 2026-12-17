package main

// Pluggable metadata store. Only file metadata and the file -> backend
// mapping live here; file bytes never touch this server.
//
// The Store interface is the seam every storage backend implements:
// SQLite (default, embedded), MySQL / PostgreSQL (via database/sql),
// and Redis (KV). Placement (best-fit), the 85% write-stop and the
// lease rules are shared code over the interface, so all backends
// behave the same. Backend credentials are never stored here — they
// stay in environment variables (see backendCreds in main.go).

import (
	"encoding/json"
	"errors"
	"os"
)

// ErrNotFound is returned by GetFile/FileByHash/BackendByName when the
// row does not exist. SQL implementations map sql.ErrNoRows to it.
var ErrNotFound = errors.New("freepool: not found")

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

// fileRecord is the full metadata row as stored, including the intent
// lease (expires_at), which the list API deliberately does not expose.
// Handlers that need the lease (e.g. /api/complete) use GetFile.
type fileRecord struct {
	FileRow
	ExpiresAt *int64 `json:"expires_at,omitempty"`
}

// TrashEntry is one row of the 7-day trash, as /api/reconcile reports it.
type TrashEntry struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Backend   string `json:"backend"`
	Bucket    string `json:"bucket"`
	Key       string `json:"key"`
	DeletedAt int64  `json:"deleted_at"`
}

// Store is the metadata backend. ListBackends returns backends in
// backends.json order; BackendUsage reports used (completed, live)
// and reserved (unexpired initiated/multipart intents) bytes.
// RecountUsage re-derives usage counters from the stored rows; SQL
// stores compute usage on the fly and treat it as a no-op, Redis
// recounts its counters to self-heal drift.
type Store interface {
	Close() error
	ListBackends() ([]Backend, error)
	DiskBackends() ([]Backend, error)
	BackendByName(name string) (*Backend, error)
	SaveBackends(backends []Backend) error
	BackendUsage(name string) (used, reserved int64, err error)
	GetFile(id string) (*fileRecord, error)
	FileByHash(sha256 string, size int64) (*fileRecord, error)
	ListFiles(trash bool) ([]FileRow, error)
	CreateFile(f *fileRecord) error
	CompleteFile(id string) error
	ExpireFile(id string) error
	ExpireIntents(now int64) (int64, error)
	SoftDelete(id string, now int64) error
	Restore(id string) error
	TrashCandidates(olderThan int64) ([]TrashEntry, error)
	RecountUsage() error
}

// readBackendsConfig parses backends.json. Saving is the store's job
// (SaveBackends), so the config order is preserved by the store.
func readBackendsConfig(configPath string) ([]Backend, error) {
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
	return cfg.Backends, nil
}

func effectiveCapacity(capacity int64) int64 {
	return int64(float64(capacity) * WriteStopFraction)
}

func effectiveFree(store Store, b Backend) (int64, error) {
	used, reserved, err := store.BackendUsage(b.Name)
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
func pickBackend(store Store, size int64) (*Backend, error) {
	all, err := store.ListBackends()
	if err != nil {
		return nil, err
	}
	type candidate struct {
		b    Backend
		free int64
	}
	var candidates []candidate
	for _, b := range all {
		free, err := effectiveFree(store, b)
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
