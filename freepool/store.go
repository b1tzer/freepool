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

// ErrWrongState is returned by a conditional status transition when
// the row exists but is not in the state the transition requires
// (e.g. soft-deleting an initiated file, purging a live file,
// restoring a file that is not in trash). Handlers map it to 409.
var ErrWrongState = errors.New("freepool: wrong state for this operation")

// AuditEntry is one row of the append-only audit log. Detail is a
// free-form JSON string (counts, backend names); it never carries
// secrets — only key names / object keys, never credential values.
type AuditEntry struct {
	ID      int64  `json:"id"`
	Ts      int64  `json:"ts"`
	Action  string `json:"action"`
	FileID  string `json:"file_id,omitempty"`
	Name    string `json:"name,omitempty"`
	Backend string `json:"backend,omitempty"`
	ObjKey  string `json:"key,omitempty"`
	Detail  string `json:"detail,omitempty"`
	Result  string `json:"result"` // ok | failed
	Error   string `json:"error,omitempty"`
}

type Backend struct {
	Name          string `json:"name"`
	Endpoint      string `json:"endpoint"`
	Bucket        string `json:"bucket"`
	Region        string `json:"region"`
	CapacityBytes int64  `json:"capacity_bytes"`
	// PublicEndpoint is the address clients (browsers, phones) use
	// for presigned upload/download URLs. When empty, Endpoint is
	// used. It exists because the address FreePool itself reaches a
	// backend at is often not the address a client can reach — e.g.
	// in docker-compose the freepool container talks to
	// http://pool-agent:3900 while the browser must use
	// http://localhost:3900. Server-side calls (HEAD verify, DELETE,
	// ListObjects, /health) always use Endpoint.
	PublicEndpoint string `json:"public_endpoint,omitempty"`
}

// clientEndpoint returns the endpoint presigned (client-facing) URLs
// are built with: PublicEndpoint when set, else Endpoint.
func (b Backend) clientEndpoint() string {
	if b.PublicEndpoint != "" {
		return b.PublicEndpoint
	}
	return b.Endpoint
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
	// ListBackendFiles returns every row for one backend that may
	// have an object on it (completed, deleted, initiated,
	// multipart), with no 200-row cap — reconcile uses it to check
	// object existence and to build the known-key set for orphan
	// detection. Expired rows are deliberately excluded: their
	// objects, if any, are orphans by definition.
	ListBackendFiles(backend string) ([]FileRow, error)
	CreateFile(f *fileRecord) error
	// CompleteFile moves initiated/multipart -> completed and
	// reports whether it applied. applied=false with err=nil means
	// the row exists but is already in a terminal state (the
	// handler re-reads it: completed -> idempotent success, anything
	// else -> 409). Missing rows still return ErrNotFound.
	CompleteFile(id string) (applied bool, err error)
	ExpireFile(id string) error
	ExpireIntents(now int64) (int64, error)
	// SoftDelete moves completed -> deleted only; any other state
	// (including initiated/multipart) returns ErrWrongState.
	SoftDelete(id string, now int64) error
	// Restore moves deleted -> completed only; otherwise
	// ErrWrongState.
	Restore(id string) error
	// ClaimForPurge atomically moves deleted -> purging and returns
	// the row. A missing row returns ErrNotFound; any other state
	// returns ErrWrongState. Exactly one concurrent claimer wins.
	ClaimForPurge(id string) (*fileRecord, error)
	// FinishPurge deletes the purging row and writes the audit
	// entry in one atomic step. The row must be in 'purging'.
	FinishPurge(id string, e AuditEntry) error
	// UnclaimPurge moves purging -> deleted (rollback after a
	// failed backend delete), so the file stays in trash and the
	// purge can be retried.
	UnclaimPurge(id string) error
	TrashCandidates(olderThan int64) ([]TrashEntry, error)
	RecountUsage() error
	// AppendAudit writes one audit entry (ID assigned by the
	// store). ListAudit returns newest first, optionally filtered
	// by action; limit is clamped by the caller to 1..500.
	AppendAudit(e AuditEntry) error
	ListAudit(limit int, action string) ([]AuditEntry, error)
	// GetSetting reads one settings key. A missing key returns
	// ErrNotFound; settings are small strings (OAuth client IDs,
	// encrypted secrets, allowlists, numeric parameters).
	GetSetting(key string) (string, error)
	SetSetting(key, value string) error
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
	return int64(float64(capacity) * writeStopFraction())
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
