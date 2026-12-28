package main

// Migration engine (v0.8.0): move every file off one backend onto
// one or more other backends, then (optionally) delete the source
// backend. The engine is the delete path for non-empty backends —
// force-delete never migrates; it discards the records instead
// (see handleBackendDelete in backends.go).
//
// Protections, in the order they apply:
//   - Pre-checks before anything moves: destination reachable,
//     destination != source, total bytes fit in destination
//     effective free space (write-stop cap minus used minus reserved,
//     counting pre-existing unexpired intents), auto mode places
//     every file by best-fit or refuses with the unplaceable list,
//     fixed mode refuses with the shortfall, no other migration /
//     reconcile / purge running (global lock), no unexpired upload
//     intents targeting the source.
//   - Write freeze: while a job runs, all writes are forbidden
//     globally (503 "migration in progress, read-only"); reads stay
//     allowed. The freeze is an in-memory flag plus the job row in
//     the store, so a server restart marks the job "interrupted",
//     lifts the freeze and never deletes the backend.
//   - Per-file protocol: copy -> HEAD-verify size -> atomically
//     repoint the row (one conditional update guarded on the current
//     backend) -> delete the source object. Crash-safe both ways:
//     copy-but-no-switch leaves a harmless destination orphan;
//     switch-but-no-source-delete leaves a source orphan; the final
//     reconcile finds both.
//   - Post-migration reconcile before any delete: every moved row
//     HEAD-verified on its new backend, zero rows referencing the
//     source, ListObjects on the source showing no referenced
//     object (unknown keys are listed as orphans, not silently
//     dropped), RecountUsage. Only then is the backend deleted.
//   - Idempotent resume: re-running a migration skips files that
//     are already on their planned destination.
//   - Stall guard: per-file byte progress is the heartbeat — a
//     9 GiB copy takes 17+ minutes and must not time out.
//   - Cancel: stops after the current file; moved files stay moved,
//     the backend stays, the freeze lifts.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	migrationJobsKey      = "migration.jobs"     // JSON array of job ids, newest first
	migrationJobKeyPrefix = "migration.job."     // + id -> full job JSON
	maxMigrationJobs      = 20
	migrationSaveMinGap   = 2 * time.Second // progress persistence throttle
)

// --- job model ---

type migrationPlanEntry struct {
	FileID      string `json:"file_id"`
	Name        string `json:"name"`
	Size        int64  `json:"size"`
	Destination string `json:"destination"`
	DestBucket  string `json:"dest_bucket"`
	DestKey     string `json:"dest_key"`
	Dedup       bool   `json:"dedup"` // repoint to an existing object, no copy
}

type unplaceableEntry struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Reason string `json:"reason"`
}

type orphanRef struct {
	Backend string `json:"backend"`
	Key     string `json:"key"`
}

type migrationJob struct {
	ID           string               `json:"id"`
	Source       string               `json:"source"`
	Mode         string               `json:"mode"` // auto | fixed
	Destination  string               `json:"destination,omitempty"`
	Destinations []string             `json:"destinations"`
	DeleteAfter  bool                 `json:"delete_after"`
	State        string               `json:"state"` // running | done | failed | cancelled | interrupted
	TotalFiles   int                  `json:"total_files"`
	TotalBytes   int64                `json:"total_bytes"`
	DoneFiles    int                  `json:"done_files"`
	DoneBytes    int64                `json:"done_bytes"`
	CurrentFile  string               `json:"current_file,omitempty"`
	CurrentBytes int64                `json:"current_bytes"`
	CurrentTotal int64                `json:"current_total"`
	Errors       []string             `json:"errors,omitempty"`
	Orphans      []orphanRef          `json:"orphans,omitempty"`
	Unplaceable  []unplaceableEntry   `json:"unplaceable,omitempty"`
	Plan         []migrationPlanEntry `json:"plan,omitempty"`
	StartedAt    int64                `json:"started_at"`
	UpdatedAt    int64                `json:"updated_at"`
	FinishedAt   int64                `json:"finished_at,omitempty"`
	Note         string               `json:"note,omitempty"`

	// runtime only, never persisted
	cancelCh  chan struct{} `json:"-"`
	cancelled atomic.Bool   `json:"-"`
	lastSaved time.Time     `json:"-"`
	mu        sync.Mutex    `json:"-"`
}

// withLock runs fn with the job mutex held. The worker is the only
// goroutine that mutates the job; the poll handler reads through
// snapshot, so every mutation goes through here.
func (j *migrationJob) withLock(fn func()) {
	j.mu.Lock()
	defer j.mu.Unlock()
	fn()
}

// snapshot returns a deep copy of the job for the poll handler. It
// is built field by field (never by copying the struct) because the
// job embeds a mutex and an atomic flag, which must not be copied.
func (j *migrationJob) snapshot() *migrationJob {
	j.mu.Lock()
	defer j.mu.Unlock()
	return &migrationJob{
		ID: j.ID, Source: j.Source, Mode: j.Mode, Destination: j.Destination,
		Destinations: append([]string(nil), j.Destinations...),
		DeleteAfter: j.DeleteAfter, State: j.State,
		TotalFiles: j.TotalFiles, TotalBytes: j.TotalBytes,
		DoneFiles: j.DoneFiles, DoneBytes: j.DoneBytes,
		CurrentFile: j.CurrentFile, CurrentBytes: j.CurrentBytes,
		CurrentTotal: j.CurrentTotal,
		Errors: append([]string(nil), j.Errors...),
		Orphans: append([]orphanRef(nil), j.Orphans...),
		Unplaceable: append([]unplaceableEntry(nil), j.Unplaceable...),
		Plan: append([]migrationPlanEntry(nil), j.Plan...),
		StartedAt: j.StartedAt, UpdatedAt: j.UpdatedAt,
		FinishedAt: j.FinishedAt, Note: j.Note,
		cancelCh: j.cancelCh,
	}
}

var (
	freezeMu    sync.RWMutex
	freezeJobID string // "" when no migration is running
)

// freezeActive reports whether a migration is running and which job
// holds the freeze.
func freezeActive() (string, bool) {
	freezeMu.RLock()
	defer freezeMu.RUnlock()
	return freezeJobID, freezeJobID != ""
}

func setFreeze(jobID string) {
	freezeMu.Lock()
	freezeJobID = jobID
	freezeMu.Unlock()
}

func clearFreeze() {
	freezeMu.Lock()
	freezeJobID = ""
	freezeMu.Unlock()
}

// requireNotFrozen answers 503 when a migration is running. Every
// write handler calls it after requireAuth; the migration worker
// itself never goes through HTTP, so it is not frozen out.
func requireNotFrozen(w http.ResponseWriter) bool {
	if id, ok := freezeActive(); ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error":        "migration in progress, read-only",
			"migration_id": id})
		return false
	}
	return true
}

// --- job persistence (settings keys; works on all three stores) ---

func saveMigrationJob(job *migrationJob) error {
	job.mu.Lock()
	defer job.mu.Unlock()
	return saveMigrationJobLocked(job)
}

func saveMigrationJobLocked(job *migrationJob) error {
	job.UpdatedAt = time.Now().Unix()
	data, err := json.Marshal(job)
	if err != nil {
		return err
	}
	if err := store.SetSetting(migrationJobKeyPrefix+job.ID, string(data)); err != nil {
		return err
	}
	// Index: newest first, capped; prune detail keys of jobs that
	// fall off the list so the settings table does not grow.
	ids := loadMigrationJobIDs()
	found := false
	for _, id := range ids {
		if id == job.ID {
			found = true
			break
		}
	}
	if !found {
		ids = append([]string{job.ID}, ids...)
	}
	if len(ids) > maxMigrationJobs {
		for _, id := range ids[maxMigrationJobs:] {
			_ = store.SetSetting(migrationJobKeyPrefix+id, "")
		}
		ids = ids[:maxMigrationJobs]
	}
	idx, _ := json.Marshal(ids)
	return store.SetSetting(migrationJobsKey, string(idx))
}

// saveMigrationJobThrottled persists a running job's progress at
// most once per migrationSaveMinGap (byte progress is the heartbeat
// during a long copy); force=true saves immediately (file done,
// state change).
func saveMigrationJobThrottled(job *migrationJob, force bool) {
	job.mu.Lock()
	defer job.mu.Unlock()
	if !force && time.Since(job.lastSaved) < migrationSaveMinGap {
		return
	}
	job.lastSaved = time.Now()
	_ = saveMigrationJobLocked(job)
}

func loadMigrationJobIDs() []string {
	raw, err := store.GetSetting(migrationJobsKey)
	if err != nil || raw == "" {
		return []string{}
	}
	var ids []string
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return []string{}
	}
	return ids
}

func loadMigrationJob(id string) (*migrationJob, error) {
	raw, err := store.GetSetting(migrationJobKeyPrefix + id)
	if err != nil || raw == "" {
		return nil, ErrNotFound
	}
	var job migrationJob
	if err := json.Unmarshal([]byte(raw), &job); err != nil {
		return nil, err
	}
	job.cancelCh = make(chan struct{})
	return &job, nil
}

func listMigrationJobs() ([]*migrationJob, error) {
	ids := loadMigrationJobIDs()
	out := make([]*migrationJob, 0, len(ids))
	for _, id := range ids {
		if j, err := loadMigrationJob(id); err == nil {
			out = append(out, j)
		}
	}
	return out, nil
}

// --- running registry ---

var (
	migMu      sync.Mutex
	migRunning = map[string]*migrationJob{}
)

func registerMigration(job *migrationJob) {
	migMu.Lock()
	migRunning[job.ID] = job
	migMu.Unlock()
}

func unregisterMigration(id string) {
	migMu.Lock()
	delete(migRunning, id)
	migMu.Unlock()
}

func runningMigration() *migrationJob {
	migMu.Lock()
	defer migMu.Unlock()
	for _, j := range migRunning {
		return j
	}
	return nil
}

// --- start: pre-checks + planning ---

type migrationError struct {
	status int
	msg    string
}

func (e *migrationError) Error() string { return e.msg }

// startMigration validates a migration request, plans the placement
// of every file, sets the freeze and launches the background worker.
// It returns a *migrationError with the HTTP status to answer when
// a pre-check refuses the job. deleteAfter=true means the source
// backend is deleted after the reconcile passes (migrate-then-delete).
func startMigration(source, mode, destination string, deleteAfter bool) (*migrationJob, *migrationError) {
	if mode != "auto" && mode != "fixed" {
		return nil, &migrationError{http.StatusBadRequest, "mode must be auto or fixed"}
	}
	if mode == "fixed" && destination == "" {
		return nil, &migrationError{http.StatusBadRequest, "fixed mode requires a destination"}
	}
	if mode == "auto" && destination != "" {
		return nil, &migrationError{http.StatusBadRequest, "auto mode takes no destination"}
	}
	if _, err := store.BackendByName(source); err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, &migrationError{http.StatusNotFound, "source backend not found"}
		}
		return nil, &migrationError{http.StatusInternalServerError, err.Error()}
	}
	if mode == "fixed" && destination == source {
		return nil, &migrationError{http.StatusBadRequest, "destination must differ from the source"}
	}
	if job := runningMigration(); job != nil {
		return nil, &migrationError{http.StatusConflict, "another migration is already running: " + job.ID}
	}
	jobID := "mig-" + randomID()
	// Freeze first, then try the reconcile lock: a reconcile that
	// is already running holds the lock and refuses us; one that
	// arrives later sees the freeze and refuses itself.
	setFreeze(jobID)
	if !reconcileMu.TryLock() {
		clearFreeze()
		return nil, &migrationError{http.StatusConflict, "reconcile or purge is running; try again when it finishes"}
	}
	job, merr := planMigration(jobID, source, mode, destination, deleteAfter)
	if merr != nil {
		reconcileMu.Unlock()
		clearFreeze()
		return nil, merr
	}
	if err := saveMigrationJob(job); err != nil {
		reconcileMu.Unlock()
		clearFreeze()
		return nil, &migrationError{http.StatusInternalServerError, err.Error()}
	}
	registerMigration(job)
	recordAudit(AuditEntry{Action: "migration-started", Backend: source, Result: "ok",
		Detail: fmt.Sprintf(`{"job":%q,"mode":%q,"files":%d,"bytes":%d,"delete_after":%v}`,
			job.ID, mode, job.TotalFiles, job.TotalBytes, deleteAfter)})
	reconcileMu.Unlock()
	go runMigration(job)
	return job, nil
}

// planMigration runs the pre-checks and builds the placement plan.
// It is called with the freeze set and reconcileMu held.
func planMigration(jobID, source, mode, destination string, deleteAfter bool) (*migrationJob, *migrationError) {
	now := time.Now().Unix()
	// Sweep stale intents first so they do not block the job; any
	// initiated/multipart row that survives is genuinely in flight.
	if _, err := store.ExpireIntents(now); err != nil {
		return nil, &migrationError{http.StatusInternalServerError, err.Error()}
	}
	rows, err := store.ListBackendFiles(source)
	if err != nil {
		return nil, &migrationError{http.StatusInternalServerError, err.Error()}
	}
	var pending []string
	var files []FileRow
	for _, f := range rows {
		switch f.Status {
		case "initiated", "multipart":
			pending = append(pending, f.Name+" ("+f.ID+")")
		case "completed", "deleted":
			files = append(files, f)
		}
	}
	if len(pending) > 0 {
		return nil, &migrationError{http.StatusConflict,
			"unexpired upload intents target " + source + "; wait for them to finish or expire: " + strings.Join(pending, ", ")}
	}
	if len(files) == 0 {
		return nil, &migrationError{http.StatusConflict, source + " holds no files to migrate; delete it directly"}
	}
	// Candidate destinations: every backend except the source.
	all, err := store.ListBackends()
	if err != nil {
		return nil, &migrationError{http.StatusInternalServerError, err.Error()}
	}
	var candidates []Backend
	for _, b := range all {
		if b.Name != source {
			candidates = append(candidates, b)
		}
	}
	if len(candidates) == 0 {
		return nil, &migrationError{http.StatusConflict, "no other backend to migrate to"}
	}
	// Reachability + effective free per candidate (probed once here
	// so a dead destination fails the pre-check, not the copy).
	type candState struct {
		b         Backend
		up        bool
		simFree   int64
		probeErr  error
	}
	states := make(map[string]*candState)
	for i := range candidates {
		b := candidates[i]
		st := &candState{b: b}
		if backendKind(b.Name) == "disk" {
			if _, ok := probeDiskBackend(b); ok {
				st.up = true
			} else {
				st.probeErr = fmt.Errorf("disk node %s is unreachable", b.Name)
			}
		} else {
			ak, sk := backendCreds(b.Name)
			if err := probeS3Backend(b, ak, sk); err != nil {
				st.probeErr = fmt.Errorf("s3 backend %s is unreachable: %v", b.Name, err)
			} else {
				st.up = true
			}
		}
		if st.up {
			free, err := effectiveFree(store, b)
			if err != nil {
				st.up = false
				st.probeErr = fmt.Errorf("cannot read free space for %s: %v", b.Name, err)
			} else {
				st.simFree = free
			}
		}
		states[b.Name] = st
	}
	// Largest first: best-fit on the biggest files leaves the
	// smallest gaps, and a file that fits nowhere is found early.
	sort.Slice(files, func(i, j int) bool { return files[i].Size > files[j].Size })
	job := &migrationJob{
		ID: jobID, Source: source, Mode: mode, Destination: destination,
		DeleteAfter: deleteAfter, State: "running",
		StartedAt: now, UpdatedAt: now, cancelCh: make(chan struct{}),
	}
	var unplaceable []unplaceableEntry
	for _, f := range files {
		// Dedup: a row with the same sha256+size already on another
		// backend means no copy is needed — just repoint. In fixed
		// mode the duplicate only counts when it is already ON the
		// fixed destination. ListBackendFiles does not carry the
		// sha, so re-read the record for it.
		if rec, err := store.GetFile(f.ID); err == nil && rec.SHA256 != "" {
			if dup, err := store.FileByHash(rec.SHA256, f.Size); err == nil && dup != nil {
				if mode == "auto" && dup.Backend != source {
					job.Plan = append(job.Plan, migrationPlanEntry{
						FileID: f.ID, Name: f.Name, Size: f.Size,
						Destination: dup.Backend, DestBucket: dup.Bucket,
						DestKey: dup.ObjKey, Dedup: true})
					continue
				}
				if mode == "fixed" && dup.Backend == destination {
					job.Plan = append(job.Plan, migrationPlanEntry{
						FileID: f.ID, Name: f.Name, Size: f.Size,
						Destination: destination, DestBucket: dup.Bucket,
						DestKey: dup.ObjKey, Dedup: true})
					continue
				}
			}
		}
		if mode == "fixed" {
			st := states[destination]
			if st == nil {
				return nil, &migrationError{http.StatusNotFound, "destination backend not found"}
			}
			if !st.up {
				return nil, &migrationError{http.StatusBadGateway, st.probeErr.Error()}
			}
			if st.simFree < f.Size {
				return nil, &migrationError{http.StatusConflict,
					fmt.Sprintf("destination %s cannot hold %s (%d bytes): effective free is %d bytes, shortfall %d bytes",
						destination, f.Name, f.Size, st.simFree, f.Size-st.simFree)}
			}
			st.simFree -= f.Size
			destB, _ := store.BackendByName(destination)
			job.Plan = append(job.Plan, migrationPlanEntry{
				FileID: f.ID, Name: f.Name, Size: f.Size,
				Destination: destination, DestBucket: destB.Bucket, DestKey: f.ObjKey})
			continue
		}
		// auto: best-fit over the reachable candidates — the
		// smallest simulated free space that still fits the file.
		var best *candState
		for _, b := range candidates {
			st := states[b.Name]
			if !st.up || st.simFree < f.Size {
				continue
			}
			if best == nil || st.simFree < best.simFree {
				best = st
			}
		}
		if best == nil {
			unplaceable = append(unplaceable, unplaceableEntry{
				ID: f.ID, Name: f.Name, Size: f.Size,
				Reason: "no reachable backend has enough effective free space"})
			continue
		}
		best.simFree -= f.Size
		job.Plan = append(job.Plan, migrationPlanEntry{
			FileID: f.ID, Name: f.Name, Size: f.Size,
			Destination: best.b.Name, DestBucket: best.b.Bucket, DestKey: f.ObjKey})
	}
	if len(unplaceable) > 0 {
		job.Unplaceable = unplaceable
		return nil, &migrationError{http.StatusConflict,
			fmt.Sprintf("%d file(s) cannot be placed on any backend", len(unplaceable))}
	}
	for _, p := range job.Plan {
		job.TotalFiles++
		if !p.Dedup {
			job.TotalBytes += p.Size
		}
	}
	destSet := map[string]bool{}
	for _, p := range job.Plan {
		destSet[p.Destination] = true
	}
	for d := range destSet {
		job.Destinations = append(job.Destinations, d)
	}
	sort.Strings(job.Destinations)
	return job, nil
}

// --- worker ---

func runMigration(job *migrationJob) {
	defer unregisterMigration(job.ID)
	defer clearFreeze()
	finish := func(state string, note string) {
		job.withLock(func() {
			job.State = state
			job.FinishedAt = time.Now().Unix()
			job.CurrentFile = ""
			job.Note = note
		})
		_ = saveMigrationJob(job)
		action := "migration-" + state
		if state == "done" {
			action = "migration-completed"
		}
		recordAudit(AuditEntry{Action: action, Backend: job.Source, Result: "ok",
			Detail: fmt.Sprintf(`{"job":%q,"files":%d,"bytes":%d,"errors":%d}`,
				job.ID, job.DoneFiles, job.DoneBytes, len(job.Errors))})
	}
	for i := range job.Plan {
		if job.cancelled.Load() {
			finish("cancelled", "cancelled by the user; files already moved stay moved, the backend was not deleted")
			return
		}
		p := job.Plan[i]
		job.withLock(func() {
			job.CurrentFile = p.Name
			job.CurrentTotal = p.Size
			job.CurrentBytes = 0
		})
		// Re-read the row: the plan is a snapshot, and a resumed
		// run (or a file moved by an earlier attempt) may already
		// be on its destination.
		f, err := store.GetFile(p.FileID)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				job.withLock(func() {
					job.Errors = append(job.Errors, "file "+p.Name+" vanished during migration")
				})
				continue
			}
			job.withLock(func() {
				job.Errors = append(job.Errors, "read "+p.Name+": "+err.Error())
			})
			continue
		}
		if f.Backend != job.Source {
			if f.Backend == p.Destination {
				job.withLock(func() {
					job.DoneFiles++
					job.DoneBytes += f.Size
				})
				saveMigrationJobThrottled(job, true)
				continue
			}
			job.withLock(func() {
				job.Errors = append(job.Errors,
					"file "+p.Name+" is on unexpected backend "+f.Backend)
			})
			continue
		}
		if err := migrateOneFile(job, f, p); err != nil {
			job.withLock(func() {
				job.Errors = append(job.Errors, err.Error())
			})
			continue
		}
		job.withLock(func() {
			job.DoneFiles++
			job.DoneBytes += f.Size
		})
		saveMigrationJobThrottled(job, true)
	}
	if job.cancelled.Load() {
		finish("cancelled", "cancelled by the user; files already moved stay moved, the backend was not deleted")
		return
	}
	if problems, orphans := verifyMigration(job); len(problems) > 0 {
		job.withLock(func() {
			job.Errors = append(job.Errors, problems...)
			job.Orphans = append(job.Orphans, orphans...)
		})
		finish("failed", "reconcile failed; the backend was NOT deleted")
		return
	} else {
		job.withLock(func() {
			job.Orphans = append(job.Orphans, orphans...)
		})
	}
	if job.DeleteAfter {
		if err := deleteBackendInternal(job.Source); err != nil {
			job.withLock(func() {
				job.Errors = append(job.Errors, "delete backend after migration: "+err.Error())
			})
			finish("failed", "migration completed but the backend could not be deleted; it is empty and can be deleted directly")
			return
		}
	}
	finish("done", "")
}

// migrateOneFile moves a single file row to its planned destination:
// copy -> HEAD-verify -> conditional repoint -> delete the source
// object. The caller has already re-read the row and confirmed it
// is still on the source backend.
func migrateOneFile(job *migrationJob, f *fileRecord, p migrationPlanEntry) error {
	srcB, err := store.BackendByName(job.Source)
	if err != nil {
		return fmt.Errorf("file %s: source backend gone: %v", p.Name, err)
	}
	dstB, err := store.BackendByName(p.Destination)
	if err != nil {
		return fmt.Errorf("file %s: destination backend gone: %v", p.Name, err)
	}
	if p.Dedup {
		// No copy: the object already exists on the destination.
		// Verify it before repointing.
		if n, code, err := headObjectSize(*dstB, p.DestBucket, p.DestKey); err != nil || code != 200 || (n >= 0 && n != f.Size) {
			return fmt.Errorf("file %s: dedup target on %s failed HEAD verification (code %d)", p.Name, p.Destination, code)
		}
	} else {
		if err := copyObject(job, *srcB, *dstB, f, p); err != nil {
			return err
		}
		if n, code, err := headObjectSize(*dstB, p.DestBucket, p.DestKey); err != nil || code != 200 || (n >= 0 && n != f.Size) {
			return fmt.Errorf("file %s: destination HEAD verification failed after copy (code %d)", p.Name, code)
		}
	}
	applied, err := store.RepointFile(f.ID, job.Source, p.Destination, p.DestBucket, p.DestKey)
	if err != nil {
		return fmt.Errorf("file %s: repoint failed: %v", p.Name, err)
	}
	if !applied {
		// Someone else moved it (resume) — accept it if it landed
		// on the planned destination, else fail the file.
		if cur, rerr := store.GetFile(f.ID); rerr == nil && cur.Backend == p.Destination {
			return nil
		}
		return fmt.Errorf("file %s: repoint did not apply (row moved elsewhere)", p.Name)
	}
	// The row now points at the destination; the source object is
	// a leftover. The object lives in the source backend's bucket
	// by definition (not the row's recorded bucket, which is the
	// same in production but must not be trusted here). A failed
	// source delete is recorded, not fatal here — the final
	// reconcile decides whether the job may finish.
	if p.Dedup {
		return nil
	}
	if err := deleteObjectVerified(*srcB, srcB.Bucket, f.ObjKey); err != nil {
		return fmt.Errorf("file %s: source object could not be deleted: %v", p.Name, err)
	}
	return nil
}

// copyObject streams one object from the source backend to the
// destination. Same endpoint + same access key -> server-side copy
// (no bytes through this server); otherwise the server streams
// GET -> PUT, a disclosed exception to "bytes never touch the
// server" in the same class as the WebDAV relay upload. A failed
// server-side copy falls back to relay; both write the same key
// with the same bytes, so the fallback is safe even if the copy
// actually completed.
func copyObject(job *migrationJob, srcB, dstB Backend, f *fileRecord, p migrationPlanEntry) error {
	srcAK, srcSK := backendCreds(srcB.Name)
	dstAK, dstSK := backendCreds(dstB.Name)
	if srcAK == "" || dstAK == "" {
		return fmt.Errorf("file %s: no credentials for %s or %s", p.Name, srcB.Name, dstB.Name)
	}
	if srcB.Endpoint == dstB.Endpoint && srcAK == dstAK {
		code, _, err := signedCopyObject(dstAK, dstSK, dstB.Endpoint, dstB.Bucket, srcB.Bucket, f.ObjKey, p.DestKey, dstB.Region)
		if err == nil && code == 200 {
			job.withLock(func() { job.CurrentBytes = f.Size })
			saveMigrationJobThrottled(job, false)
			return nil
		}
		// Non-200 or error: fall through to relay. (A copy that
		// timed out after actually completing is harmless: the
		// relay writes identical bytes to the same key.)
	}
	ctx := context.Background()
	resp, err := signedRequestStream(ctx, srcAK, srcSK, "GET", srcB.Endpoint, s3URI(srcB.Bucket, f.ObjKey), "", srcB.Region, nil)
	if err != nil {
		return fmt.Errorf("file %s: GET from %s: %v", p.Name, srcB.Name, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("file %s: GET from %s returned HTTP %d", p.Name, srcB.Name, resp.StatusCode)
	}
	ct := f.ContentType
	if ct == "" {
		ct = "application/octet-stream"
	}
	pr := &progressReader{r: resp.Body, onProgress: func(n int64) {
		job.withLock(func() { job.CurrentBytes = n })
		saveMigrationJobThrottled(job, false)
	}}
	code, body, err := signedPutStream(ctx, dstAK, dstSK, dstB.Endpoint, s3URI(dstB.Bucket, p.DestKey), dstB.Region, ct, pr, f.Size)
	if err != nil {
		return fmt.Errorf("file %s: PUT to %s: %v", p.Name, dstB.Name, err)
	}
	if code != 200 {
		return fmt.Errorf("file %s: PUT to %s returned HTTP %d: %s", p.Name, dstB.Name, code, strings.TrimSpace(string(body)))
	}
	job.withLock(func() { job.CurrentBytes = f.Size })
	return nil
}

type progressReader struct {
	r          io.Reader
	n          int64
	onProgress func(n int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.n += int64(n)
		if p.onProgress != nil {
			p.onProgress(p.n)
		}
	}
	return n, err
}

// headObjectSize returns the Content-Length of an object, or -1 when
// the server answers 200 without a length (treated as a pass, the
// same rule completeUpload uses).
func headObjectSize(b Backend, bucket, key string) (int64, int, error) {
	ak, sk := backendCreds(b.Name)
	if ak == "" {
		return 0, 0, fmt.Errorf("no credentials for %s", b.Name)
	}
	code, headers, _, err := signedRequest(ak, sk, "HEAD", b.Endpoint, s3URI(bucket, key), "", b.Region, nil, "")
	if err != nil {
		return 0, 0, err
	}
	if code != 200 {
		return 0, code, nil
	}
	cl := headers.Get("Content-Length")
	if cl == "" {
		return -1, code, nil
	}
	n, err := strconv.ParseInt(cl, 10, 64)
	if err != nil {
		return -1, code, nil
	}
	return n, code, nil
}

// deleteObjectVerified deletes an object and confirms it is gone
// (DELETE, then HEAD until 404, up to 3 tries) — the same sequence
// purgeOne uses.
func deleteObjectVerified(b Backend, bucket, key string) error {
	ak, sk := backendCreds(b.Name)
	if ak == "" {
		return fmt.Errorf("no credentials for %s", b.Name)
	}
	code, _, _, err := signedRequest(ak, sk, "DELETE", b.Endpoint, s3URI(bucket, key), "", b.Region, nil, "")
	if err != nil {
		return err
	}
	if code != 200 && code != 204 && code != 404 {
		return fmt.Errorf("DELETE on %s returned HTTP %d", b.Name, code)
	}
	for i := 0; i < 3; i++ {
		code, _, _, err := signedRequest(ak, sk, "HEAD", b.Endpoint, s3URI(bucket, key), "", b.Region, nil, "")
		if err == nil && code == 404 {
			return nil
		}
		time.Sleep(time.Second)
	}
	return fmt.Errorf("object still present on %s after DELETE", b.Name)
}

// verifyMigration is the post-migration reconcile. It returns the
// discrepancy list and the source orphans found; an empty
// discrepancy list means the backend may be deleted. Orphans on the
// source (objects with no file row) are recorded on the job and do
// NOT fail it — the delete only removes FreePool's rows, never the
// remote objects.
func verifyMigration(job *migrationJob) ([]string, []orphanRef) {
	var problems []string
	var orphans []orphanRef
	rows, err := store.ListBackendFiles(job.Source)
	if err != nil {
		return []string{"list source files: " + err.Error()}, nil
	}
	for _, f := range rows {
		problems = append(problems, "file "+f.Name+" ("+f.ID+") still references "+job.Source)
	}
	for _, p := range job.Plan {
		f, err := store.GetFile(p.FileID)
		if err != nil {
			problems = append(problems, "file "+p.Name+" vanished after migration")
			continue
		}
		b, err := store.BackendByName(f.Backend)
		if err != nil {
			problems = append(problems, "file "+p.Name+": backend "+f.Backend+" not found")
			continue
		}
		n, code, err := headObjectSize(*b, f.Bucket, f.ObjKey)
		if err != nil || code != 200 || (n >= 0 && n != f.Size) {
			problems = append(problems, "file "+p.Name+": object missing or size mismatch on "+f.Backend+" (HEAD "+strconv.Itoa(code)+")")
		}
	}
	srcB, err := store.BackendByName(job.Source)
	if err != nil {
		problems = append(problems, "source backend gone before reconcile: "+err.Error())
		return problems, orphans
	}
	movedKeys := map[string]bool{}
	for _, p := range job.Plan {
		if !p.Dedup {
			movedKeys[p.DestKey] = true
		}
	}
	keys, err := listBackendObjects(*srcB)
	if err != nil {
		problems = append(problems, "list source objects: "+err.Error())
		return problems, orphans
	}
	for _, k := range keys {
		if movedKeys[k] {
			problems = append(problems, "object "+k+" still present on "+job.Source)
		} else {
			orphans = append(orphans, orphanRef{Backend: job.Source, Key: k})
		}
	}
	_ = store.RecountUsage()
	return problems, orphans
}

// --- startup recovery ---

// recoverMigrations marks any job that was "running" when the
// process stopped as "interrupted" and leaves the freeze off, so a
// restart never deletes a backend and never leaves the server
// read-only. Re-running the migration is idempotent: files already
// on their destination are skipped.
func recoverMigrations() {
	jobs, err := listMigrationJobs()
	if err != nil {
		return
	}
	now := time.Now().Unix()
	for _, j := range jobs {
		if j.State != "running" {
			continue
		}
		j.State = "interrupted"
		j.FinishedAt = now
		j.CurrentFile = ""
		j.Note = "server restarted during migration; no files were lost — re-run the migration to resume"
		_ = saveMigrationJob(j)
		recordAudit(AuditEntry{Action: "migration-interrupted", Backend: j.Source, Result: "ok",
			Detail: fmt.Sprintf(`{"job":%q}`, j.ID)})
	}
}

// --- HTTP handlers ---

// handleBackendMigrate starts a migration job for one backend:
// POST /api/backends/:name/migrate {"mode":"auto"|"fixed",
// "destination":"<name>"} -> 202 {job_id, state}. The migration
// itself does NOT delete the backend; use DELETE with a migrate
// body for migrate-then-delete.
func handleBackendMigrate(w http.ResponseWriter, r *http.Request, b Backend) {
	if !requireNotFrozen(w) {
		return
	}
	data, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad json")
		return
	}
	mode := strings.ToLower(strings.TrimSpace(strField(data, "mode")))
	dest := strings.TrimSpace(strField(data, "destination"))
	job, merr := startMigration(b.Name, mode, dest, false)
	if merr != nil {
		writeErr(w, merr.status, merr.msg)
		return
	}
	snap := job.snapshot()
	writeJSON(w, http.StatusAccepted, map[string]any{
		"job_id": snap.ID, "state": snap.State, "source": snap.Source})
}

// handleMigrations serves GET /api/migrations (newest first).
func handleMigrations(w http.ResponseWriter, r *http.Request) {
	if !requireAuth(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	jobs, err := listMigrationJobs()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"jobs": jobs})
}

// handleMigrationByID serves GET /api/migrations/:id (poll progress)
// and POST /api/migrations/:id/cancel (stop after the current file;
// already-moved files stay moved, the backend stays).
func handleMigrationByID(w http.ResponseWriter, r *http.Request) {
	if !requireAuth(w, r) {
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/migrations/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	id := parts[0]
	if len(parts) == 1 && r.Method == http.MethodGet {
		// A running job's live progress comes from the registry;
		// anything else comes from the store.
		migMu.Lock()
		live, ok := migRunning[id]
		migMu.Unlock()
		if ok {
			writeJSON(w, http.StatusOK, map[string]any{"job": live.snapshot()})
			return
		}
		job, err := loadMigrationJob(id)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				writeErr(w, http.StatusNotFound, "migration not found")
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"job": job})
		return
	}
	if len(parts) == 2 && parts[1] == "cancel" && r.Method == http.MethodPost {
		migMu.Lock()
		live, ok := migRunning[id]
		migMu.Unlock()
		if !ok {
			writeErr(w, http.StatusConflict, "migration is not running")
			return
		}
		if !live.cancelled.Swap(true) {
			close(live.cancelCh)
		}
		writeJSON(w, http.StatusAccepted, map[string]any{"job_id": id, "state": "cancelling"})
		return
	}
	writeErr(w, http.StatusNotFound, "not found")
}
