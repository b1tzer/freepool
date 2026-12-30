package main

// Pluggable metadata store. Only file metadata and the file -> backend
// mapping live here; file bytes never touch this server.
//
// The Store interface is the seam every storage backend implements:
// SQLite (default, embedded), MySQL / PostgreSQL (via database/sql),
// and Redis (KV). Placement (best-fit), the write-stop reserve and the
// lease rules are shared code over the interface, so all backends
// behave the same. Backend credentials are never stored here — they
// stay in environment variables (see backendCreds in main.go).

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
)

// ErrNotFound is returned by GetFile/FileByHash/BackendByName when the
// row does not exist. SQL implementations map sql.ErrNoRows to it.
var ErrNotFound = errors.New("freepool: not found")

// ErrConflict is returned when a folder/file name already exists in
// its parent folder (or a folder move would land on an existing name).
// Handlers map it to 409.
var ErrConflict = errors.New("freepool: name conflict")

// ErrWrongState is returned by a conditional status transition when
// the row exists but is not in the state the transition requires
// (e.g. soft-deleting an initiated file, purging a live file,
// restoring a file that is not in trash). Handlers map it to 409.
var ErrWrongState = errors.New("freepool: wrong state for this operation")

// trashBatchLimit is the most files any one trash batch call
// processes: purge-all, restore-all and the background sweep each
// handle at most this many per call (the SQL TrashCandidates query
// hard-codes the same LIMIT 200). A larger trash drains over
// repeated calls / sweeps instead of one unbounded run.
const trashBatchLimit = 200

// Folder is one metadata-only folder row. Folders live ONLY in the
// metadata store — never as real directories/objects on a backend.
// A file's storage key is independent of its folder (see ObjKey in
// FileRow): renaming or moving a folder never touches stored bytes.
// The root is virtual: files and folders with ParentID "" sit at the
// root, and there is no folder row for the root itself. (parent_id,
// name) is unique per store, enforced by a DB constraint (SQL) or a
// name index (Redis).
type Folder struct {
	ID        string `json:"id"`
	ParentID  string `json:"parent_id"` // "" = root
	Name      string `json:"name"`
	Starred   bool   `json:"starred"` // v0.14.0: user-starred folder
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}

// AuditEntry is one row of the append-only audit log. Detail is a
// free-form JSON string (counts, backend names); it never carries
// secrets — only key names / object keys, never credential values.
// v0.14.3: the source fields record WHERE a request came from —
// ClientIP / UserAgent are the raw request values, Client /
// Platform are derived from the User-Agent by substring matching
// (see audit.go), Endpoint names the capability invoked, and Actor
// is who did it. Entries written without an HTTP request (e.g. the
// background migration worker) leave the source fields empty.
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
	// --- request source (v0.14.3) ---
	ClientIP  string `json:"client_ip,omitempty"`
	UserAgent string `json:"user_agent,omitempty"` // raw UA, truncated to 512 chars
	Client    string `json:"client,omitempty"`     // derived label: Web界面 / floccus / rclone / curl / boto3 / ...
	Platform  string `json:"platform,omitempty"`   // derived OS: Windows / macOS / iOS / Android / Linux / 其他
	Endpoint  string `json:"endpoint,omitempty"`   // e.g. POST /api/upload-intent, DAV PUT
	Actor     string `json:"actor,omitempty"`      // password-session username / OAuth identity / "API 令牌" / "WebDAV:<user>"
}

// AuditFilter narrows ListAudit. All fields are optional; empty
// means unfiltered. Query is a case-insensitive substring match
// over action, name (the virtual path), detail and error message.
// Backend and Result are exact matches; Action is an exact match.
// Client (v0.14.3) is an exact match on the derived client label.
type AuditFilter struct {
	Action  string
	Query   string
	Backend string
	Result  string
	Client  string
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

// backendKind reports whether a backend is a local-disk node or an
// S3 object store. The discriminator is the name suffix, the same
// convention DiskBackends uses (SQL: name LIKE '%-disk'): a backend
// whose name ends in "-disk" is a pool-agent disk node, anything else
// is S3. Add flows enforce the suffix (disk names must end in
// "-disk", S3 names must not), so no schema change is needed.
func backendKind(name string) string {
	if strings.HasSuffix(name, "-disk") {
		return "disk"
	}
	return "s3"
}
// are built with: PublicEndpoint when set, else Endpoint.
func (b Backend) clientEndpoint() string {
	if b.PublicEndpoint != "" {
		return b.PublicEndpoint
	}
	return b.Endpoint
}

type FileRow struct {
	ID          string `json:"id"`
	Name        string `json:"name"`                // basename only (v0.5+); legacy rows are migrated on open
	FolderID    string `json:"folder_id,omitempty"` // "" = root
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256,omitempty"`
	ContentType string `json:"content_type"`
	Backend     string `json:"backend"`
	Bucket      string `json:"bucket"`
	// ObjKey is the flat storage key. Since v0.5.0 it is the file id
	// itself, independent of any folder path — renaming or moving a
	// folder never changes it. Older rows keep the key they were
	// created with (never re-keyed); reconcile matches rows to
	// objects by this key, never by name.
	ObjKey    string `json:"key"`
	Status    string `json:"status"`
	Starred   bool   `json:"starred"` // v0.14.0: user-starred file
	CreatedAt int64  `json:"created_at"`
	// UpdatedAt is the last upload time (Unix seconds). It equals
	// CreatedAt until the file is overwritten; completing an
	// overwrite refreshes it, while CreatedAt stays the first
	// upload time. The list shows UpdatedAt; the detail view shows
	// both.
	UpdatedAt int64  `json:"updated_at"`
	Version   int    `json:"version"`
	DeletedAt *int64 `json:"deleted_at,omitempty"`
}

// fileRecord is the full metadata row as stored, including the intent
// lease (expires_at), which the list API deliberately does not expose.
// Handlers that need the lease (e.g. /api/complete) use GetFile.
type fileRecord struct {
	FileRow
	ExpiresAt *int64 `json:"expires_at,omitempty"`
	// OverwriteSnapshot is the pre-overwrite metadata BeginOverwrite
	// persisted on the row (see overwriteSnapshot): the size, hash,
	// content type and version the row had while it was completed.
	// It is what lets an abandoned overwrite (discard, abort, lease
	// expiry) restore the previous file instead of losing it — the
	// snapshot lives in the store, so any request or background
	// sweep can roll back, not just the request that began the
	// overwrite. It is nil on rows that are not a pending
	// overwrite. Never exposed by the list API (json:"-").
	OverwriteSnapshot *overwriteSnapshot `json:"-"`
}

// overwriteSnapshot is the metadata a live file had before
// BeginOverwrite reused its row for a new upload. The old object
// is still on the backend until the new upload's PUT replaces it,
// so restoring these values brings the previous file back intact.
// Stored as one JSON column (SQL) or four hash fields (Redis);
// the shape is internal to the stores.
type overwriteSnapshot struct {
	Size        int64  `json:"size"`
	SHA256      string `json:"sha256"`
	ContentType string `json:"content_type"`
	Version     int    `json:"version"`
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
	// DeleteBackend removes one backend row. It is idempotent:
	// deleting a name that is not stored returns nil. Callers must
	// have checked that the backend holds no files first — this
	// method does not look at the files table. Note SaveBackends
	// upserts the given list but never deletes rows absent from it
	// (and the Redis implementation rebuilds the whole list), so
	// add/delete flows always pass the FULL list to SaveBackends
	// and use DeleteBackend for removals.
	DeleteBackend(name string) error
	// RepointFile atomically moves one file row to another backend:
	// backend/bucket/obj_key change in one conditional update
	// guarded on the row's current backend and on status in
	// (completed, deleted). It returns applied=false (nil error)
	// when the row is missing (ErrNotFound), is on a different
	// backend already, or is in another status — the migration
	// worker treats that as "already moved / not applicable" and
	// re-reads the row. DeletedAt is untouched, so a trashed file
	// keeps its 7-day clock. Only completed rows move usage
	// counters (SQL computes usage from rows; Redis moves the
	// used counter from the old backend to the new one).
	RepointFile(id, fromBackend, toBackend, toBucket, toKey string) (bool, error)
	// BackendFileCounts returns live (completed), trash (deleted)
	// and unfinished-upload (initiated/multipart, any expiry)
	// row counts for one backend. Expired rows are not counted:
	// they are dead rows reconcile sweeps. Used by the backends
	// list and by the delete refusal (409 with counts).
	BackendFileCounts(backend string) (live, trash, intents int, err error)
	// DiscardBackendFiles deletes EVERY file row referencing the
	// backend (live, trash, intents, expired) and returns how many
	// rows of each kind were removed (intents here counts all
	// initiated/multipart rows removed, expired included). Remote
	// objects are NOT touched — the node/bucket keeps them until
	// the user cleans it separately. Dead props of discarded files
	// are dropped with the rows; folders are untouched (they are
	// backend-independent). Used only by force-delete.
	DiscardBackendFiles(backend string) (live, trash, intents int, err error)
	BackendUsage(name string) (used, reserved int64, err error)
	GetFile(id string) (*fileRecord, error)
	FileByHash(sha256 string, size int64) (*fileRecord, error)
	// LiveFileByPath returns the live (completed, not deleted)
	// file row at (folderID, name) — the path-identity lookup
	// behind overwrite and restore-conflict checks. Any other
	// state at that path (an in-flight upload, a trashed file)
	// does not count: it returns ErrNotFound.
	LiveFileByPath(folderID, name string) (*fileRecord, error)
	// PendingFileByPath returns the unexpired initiated/multipart
	// row at (folderID, name), if one is in flight there — an
	// upload to this path is already running, so a second upload
	// must wait instead of creating a second row. An expired
	// lease does not count (reconcile sweeps it; the caller may
	// expire it on the spot). ErrNotFound otherwise.
	PendingFileByPath(folderID, name string) (*fileRecord, error)
	// BeginOverwrite reuses a live row for a new upload of the
	// same path: atomically (conditional on status='completed')
	// it stores the new size/sha256/content-type, flips the row
	// to status ('initiated' or 'multipart'), sets the lease and
	// bumps the version. The object key stays the file id, so
	// the PUT overwrites the old object in place (S3 PUT
	// semantics, RFC 4918 §9.7 — the same as an OS overwriting
	// a file). A row that is not completed (a concurrent
	// overwrite already in flight) returns ErrWrongState; a
	// missing row returns ErrNotFound. Usage counters move with
	// the row: the old size leaves 'used', the new size enters
	// 'reserved', and the dedup index drops the old hash until
	// the new upload completes. The row's previous metadata is
	// persisted on the row as an overwrite snapshot (see
	// fileRecord.OverwriteSnapshot) in the same write, so a
	// later discard / abort / lease expiry can restore the
	// previous file without the caller remembering it.
	BeginOverwrite(id, status string, size int64, sha256, contentType string, expiresAt int64) error
	// CancelOverwrite rolls a BeginOverwrite back: a row still
	// in its overwrite-pending state (initiated/multipart, with
	// the version BeginOverwrite bumped it to) returns to
	// completed with the old metadata the caller passes in, so
	// a failed relayed upload leaves the previous file intact.
	// The persisted snapshot is cleared with the rollback. A
	// row that already completed (or expired) is left alone
	// and returns ErrWrongState — completing wins over
	// cancelling. A missing row returns ErrNotFound.
	CancelOverwrite(id string, old *fileRecord) error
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
	// Publishing an overwrite (the row carries an overwrite
	// snapshot) also refreshes updated_at to the latest upload
	// time; a new file keeps the updated_at set at creation.
	// created_at is never changed.
	CompleteFile(id string) (applied bool, err error)
	// ExpireFile expires one unfinished intent (initiated/
	// multipart). A row carrying an overwrite snapshot is a live
	// file whose replacement never arrived, so it is rolled back
	// to the previous file (completed, old metadata) instead of
	// expiring — abandoning an overwrite (discard, abort, lease
	// expiry) must never lose the file. A missing row is nil.
	ExpireFile(id string) error
	// ExpireIntents sweeps every intent whose lease passed at
	// now and returns how many rows left the pending state:
	// plain intents expire, overwrite intents roll back to the
	// previous file (see ExpireFile). A rolled-back row counts,
	// so a second sweep finds nothing to do.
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
	// TrashCandidates returns trash entries whose deleted_at is
	// older than olderThan, oldest first, at most trashBatchLimit
	// of them. The background sweep re-runs hourly, so a larger
	// expired trash drains over successive sweeps.
	TrashCandidates(olderThan int64) ([]TrashEntry, error)
	// TrashCount returns how many files are in trash (status
	// deleted). Batch endpoints (purge-all, restore-all) use it
	// to report how many files a capped batch left behind.
	TrashCount() (int, error)
	// ListPurging returns every row stuck in the 'purging' state.
	// A row only sits there while a purge is in flight; one left
	// behind means the process died mid-purge (see
	// reclaimStalePurging). No cap: purging rows are transient
	// and there should be none at rest.
	ListPurging() ([]FileRow, error)
	RecountUsage() error
	// AppendAudit writes one audit entry (ID assigned by the
	// store). ListAudit returns newest first, filtered by f;
	// limit is clamped by the caller to 1..500.
	AppendAudit(e AuditEntry) error
	ListAudit(limit int, f AuditFilter) ([]AuditEntry, error)
	// CountAudit returns the number of audit entries matching f,
	// without the ListAudit limit — the total behind a filtered
	// /api/audit page.
	CountAudit(f AuditFilter) (int, error)
	// --- starred flag (v0.14.0) ---
	// SetFileStarred / SetFolderStarred flip the persistent
	// starred flag on one row. A missing row returns ErrNotFound.
	SetFileStarred(id string, starred bool) error
	SetFolderStarred(id string, starred bool) error
	// GetSetting reads one settings key. A missing key returns
	// ErrNotFound; settings are small strings (OAuth client IDs,
	// encrypted secrets, allowlists, numeric parameters).
	GetSetting(key string) (string, error)
	SetSetting(key, value string) error
	// --- metadata-only folders (v0.5.0) ---
	// CreateFolder inserts one folder row; a duplicate (parent_id,
	// name) returns ErrConflict. GetFolderByParentAndName resolves
	// one path segment. ListFolders returns direct children of a
	// parent ("" = root); ListAllFolders returns every folder row.
	CreateFolder(f *Folder) error
	GetFolder(id string) (*Folder, error)
	GetFolderByParentAndName(parentID, name string) (*Folder, error)
	ListFolders(parentID string) ([]Folder, error)
	ListAllFolders() ([]Folder, error)
	// RenameFolder changes only the name (conditional on the row
	// existing); a name already used in the same parent returns
	// ErrConflict. MoveFolder changes only the parent: the caller
	// must have checked for cycles (see isDescendantOf in
	// folders.go); the store guards the update itself with a
	// conditional write on the old parent, so a concurrent move
	// loses with ErrWrongState instead of silently winning.
	RenameFolder(id, name string, now int64) error
	MoveFolder(id, parentID string, now int64) error
	// DeleteFolderRow hard-deletes one folder row. The recursive
	// folder delete in folders.go soft-deletes the subtree's files
	// first, then calls this deepest-first.
	DeleteFolderRow(id string) error
	// ListAllFiles returns every file row of every status, uncapped
	// — migration, reconcile's dangling-folder check and the folder
	// listing aggregate from it. ListFiles stays capped at 200 and
	// keeps its completed-only (live) / deleted-only (trash) filter.
	ListAllFiles() ([]FileRow, error)
	// MoveFile moves a file to another folder ("" = root), guarding
	// the write on the folder the caller read: applied=false with
	// err=nil means the row moved concurrently (the handler
	// re-reads); a missing row returns ErrNotFound. The file name
	// is untouched — only folder_id changes.
	MoveFile(id, folderID string) (applied bool, err error)
	// SetFileFolderAndName sets a file's folder and basename
	// unconditionally, in one UPDATE. migrateFolders calls it
	// single-threaded at startup; WebDAV file MOVE calls it too
	// when the destination name differs (a move that only changes
	// the folder uses the guarded MoveFile instead). The single
	// UPDATE keeps folder_id + name consistent; two concurrent
	// moves of the same file end in one of two valid states, and
	// files cannot create tree cycles, so the weaker guard is fine.
	SetFileFolderAndName(id, folderID, name string) error
	// --- dead properties for WebDAV (v0.6.0) ---
	// A dead property is one client-stored (namespace, name) -> value
	// pair attached to a file or a folder, set via PROPPATCH and
	// returned in PROPFIND allprop. The name is Clark notation
	// "{namespace}local". ownerType is "file" or "folder" (the root
	// collection is a folder with ownerID ""). Values are the raw
	// inner XML of the property element. Props are metadata only:
	// purging a file or deleting a folder should also drop its props
	// (callers use DeletePropsFor; orphaned props are unreachable
	// and never surface).
	SetProp(ownerType, ownerID, name, value string) error
	GetProps(ownerType, ownerID string) (map[string]string, error)
	DeleteProp(ownerType, ownerID, name string) error
	DeletePropsFor(ownerType, ownerID string) error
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
// large files): among backends whose effective free space (write-stop
// cap minus used minus reserved) fits the file, pick the one with the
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
