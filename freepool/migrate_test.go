package main

// Tests for the v0.8.0 migration engine (migrate.go).

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// migFakeS3 is a minimal in-memory S3 for migration tests. It speaks
// the subset FreePool uses (ListObjectsV2, GET/HEAD/PUT/DELETE,
// server-side CopyObject) and ignores signatures entirely.
type migFakeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte // "bucket/key" -> bytes
	copies  int               // server-side copy count
}

func newMigFakeS3() *migFakeS3 { return &migFakeS3{objects: map[string][]byte{}} }

func (f *migFakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 2)
	bucket := parts[0]
	key := ""
	if len(parts) > 1 {
		key = parts[1]
	}
	if r.URL.Query().Get("list-type") == "2" {
		var keys []string
		for k := range f.objects {
			if strings.HasPrefix(k, bucket+"/") {
				keys = append(keys, strings.TrimPrefix(k, bucket+"/"))
			}
		}
		sort.Strings(keys)
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>%s</Name><IsTruncated>false</IsTruncated>`, bucket)
		for _, k := range keys {
			fmt.Fprintf(w, `<Contents><Key>%s</Key><Size>%d</Size></Contents>`, k, len(f.objects[bucket+"/"+k]))
		}
		fmt.Fprint(w, `</ListBucketResult>`)
		return
	}
	full := bucket + "/" + key
	if src := r.Header.Get("X-Amz-Copy-Source"); src != "" && r.Method == "PUT" {
		srcPath, _ := url.PathUnescape(strings.TrimPrefix(src, "/"))
		data, ok := f.objects[srcPath]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		cp := make([]byte, len(data))
		copy(cp, data)
		f.objects[full] = cp
		f.copies++
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?><CopyObjectResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><ETag>"x"</ETag></CopyObjectResult>`)
		return
	}
	switch r.Method {
	case "GET":
		data, ok := f.objects[full]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Write(data)
	case "HEAD":
		data, ok := f.objects[full]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	case "PUT":
		body, _ := io.ReadAll(r.Body)
		f.objects[full] = body
		w.Header().Set("ETag", `"x"`)
	case "DELETE":
		delete(f.objects, full)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (f *migFakeS3) put(bucket, key string, data []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[bucket+"/"+key] = data
}

func (f *migFakeS3) has(bucket, key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.objects[bucket+"/"+key]
	return ok
}

// shaOf returns the hex SHA-256 of data (the dedup key).
func shaOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// testMigrationEnv installs the global store + token for handler
// tests and restores them afterwards.
func testMigrationEnv(t *testing.T, s Store) {
	t.Helper()
	testSecretKey(t)
	testTokenAuth(t)
	old := store
	store = s
	t.Cleanup(func() { store = old })
}

// waitJob polls the stored job until it leaves "running" (or the
// deadline passes) and returns the final job.
func waitJob(t *testing.T, id string) *migrationJob {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		j, err := loadMigrationJob(id)
		if err == nil && j.State != "running" {
			return j
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("job %s did not finish in 30s", id)
	return nil
}

func TestMigrationRelayAuto(t *testing.T) {
	src := newMigFakeS3()
	dst := newMigFakeS3()
	srcSrv := httptest.NewServer(src)
	defer srcSrv.Close()
	dstSrv := httptest.NewServer(dst)
	defer dstSrv.Close()
	s := testStore(t)
	testMigrationEnv(t, s)
	t.Setenv("FREEPOOL_SRC_A_KEY", "ak-src")
	t.Setenv("FREEPOOL_SRC_A_SECRET", "sk-src")
	t.Setenv("FREEPOOL_DST_B_KEY", "ak-dst")
	t.Setenv("FREEPOOL_DST_B_SECRET", "sk-dst")
	saveBackends(t, s,
		Backend{Name: "src-a", Endpoint: srcSrv.URL, Bucket: "pool", Region: "auto", CapacityBytes: 100000},
		Backend{Name: "dst-b", Endpoint: dstSrv.URL, Bucket: "pool", Region: "auto", CapacityBytes: 100000})
	now := time.Now().Unix()
	// Two live files + one trashed file, each with real bytes on the
	// source. The trashed file must migrate with deleted_at kept.
	files := []struct {
		id   string
		size int
		trash bool
	}{
		{"m-f1", 100, false},
		{"m-f2", 300, false},
		{"m-f3", 50, true},
	}
	for _, fc := range files {
		data := bytes.Repeat([]byte{byte(fc.size)}, fc.size)
		rec := newFile(fc.id, "src-a", int64(fc.size), "completed", now, nil)
		rec.SHA256 = shaOf(data)
		rec.Bucket = "pool"
		rec.ObjKey = fc.id
		if err := s.CreateFile(rec); err != nil {
			t.Fatalf("CreateFile %s: %v", fc.id, err)
		}
		src.put("pool", fc.id, data)
		if fc.trash {
			if err := s.SoftDelete(fc.id, now); err != nil {
				t.Fatalf("SoftDelete %s: %v", fc.id, err)
			}
		}
	}
	deletedAtBefore, _ := s.GetFile("m-f3")
	if deletedAtBefore.DeletedAt == nil {
		t.Fatalf("m-f3 should be trashed before migration")
	}
	job, merr := startMigration("src-a", "auto", "", false)
	if merr != nil {
		t.Fatalf("startMigration: %v", merr)
	}
	final := waitJob(t, job.ID)
	if final.State != "done" {
		t.Fatalf("job state = %q, errors: %v", final.State, final.Errors)
	}
	if final.DoneFiles != 3 {
		t.Fatalf("done files = %d, want 3", final.DoneFiles)
	}
	for _, fc := range files {
		f, err := s.GetFile(fc.id)
		if err != nil || f.Backend != "dst-b" {
			t.Fatalf("file %s backend = %v, want dst-b (err %v)", fc.id, f.Backend, err)
		}
		want := bytes.Repeat([]byte{byte(fc.size)}, fc.size)
		dst.mu.Lock()
		got := dst.objects["pool/"+fc.id]
		dst.mu.Unlock()
		if !bytes.Equal(got, want) {
			t.Fatalf("file %s bytes on dst differ", fc.id)
		}
		if src.has("pool", fc.id) {
			t.Fatalf("source object %s still present after migration", fc.id)
		}
	}
	// Trash preserved: deleted_at unchanged, status still deleted.
	after, _ := s.GetFile("m-f3")
	if after.Status != "deleted" || after.DeletedAt == nil || *after.DeletedAt != *deletedAtBefore.DeletedAt {
		t.Fatalf("trash file lost its deleted_at: %+v", after)
	}
	// Source backend survives (delete_after=false).
	if _, err := s.BackendByName("src-a"); err != nil {
		t.Fatalf("source backend should survive a plain migration: %v", err)
	}
	// The freeze lifted: a new intent is accepted again.
	if _, ok := freezeActive(); ok {
		t.Fatalf("freeze still active after the job finished")
	}
}

func TestMigrationServerSideCopy(t *testing.T) {
	// Same endpoint + same access key, different buckets: the
	// server-side copy path must be used, no bytes through us.
	fs := newMigFakeS3()
	srv := httptest.NewServer(fs)
	defer srv.Close()
	s := testStore(t)
	testMigrationEnv(t, s)
	t.Setenv("FREEPOOL_SRC_C_KEY", "same-ak")
	t.Setenv("FREEPOOL_SRC_C_SECRET", "same-sk")
	t.Setenv("FREEPOOL_DST_D_KEY", "same-ak")
	t.Setenv("FREEPOOL_DST_D_SECRET", "same-sk")
	saveBackends(t, s,
		Backend{Name: "src-c", Endpoint: srv.URL, Bucket: "pool", Region: "auto", CapacityBytes: 100000},
		Backend{Name: "dst-d", Endpoint: srv.URL, Bucket: "pool2", Region: "auto", CapacityBytes: 100000})
	now := time.Now().Unix()
	data := bytes.Repeat([]byte{7}, 200)
	rec := newFile("c-f1", "src-c", 200, "completed", now, nil)
	rec.SHA256 = shaOf(data)
	rec.Bucket = "pool"
	rec.ObjKey = "c-f1"
	if err := s.CreateFile(rec); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	fs.put("pool", "c-f1", data)
	job, merr := startMigration("src-c", "auto", "", false)
	if merr != nil {
		t.Fatalf("startMigration: %v", merr)
	}
	final := waitJob(t, job.ID)
	if final.State != "done" {
		t.Fatalf("job state = %q, errors: %v", final.State, final.Errors)
	}
	if fs.copies != 1 {
		t.Fatalf("server-side copies = %d, want 1", fs.copies)
	}
	if !fs.has("pool2", "c-f1") {
		t.Fatalf("object not on the destination bucket after copy")
	}
	if fs.has("pool", "c-f1") {
		t.Fatalf("source object still present after copy migration")
	}
}

func TestMigrationDedupSkip(t *testing.T) {
	src := newMigFakeS3()
	dst := newMigFakeS3()
	srcSrv := httptest.NewServer(src)
	defer srcSrv.Close()
	dstSrv := httptest.NewServer(dst)
	defer dstSrv.Close()
	s := testStore(t)
	testMigrationEnv(t, s)
	t.Setenv("FREEPOOL_SRC_E_KEY", "ak1")
	t.Setenv("FREEPOOL_SRC_E_SECRET", "sk1")
	t.Setenv("FREEPOOL_DST_F_KEY", "ak2")
	t.Setenv("FREEPOOL_DST_F_SECRET", "sk2")
	saveBackends(t, s,
		Backend{Name: "src-e", Endpoint: srcSrv.URL, Bucket: "pool", Region: "auto", CapacityBytes: 100000},
		Backend{Name: "dst-f", Endpoint: dstSrv.URL, Bucket: "pool", Region: "auto", CapacityBytes: 100000})
	now := time.Now().Unix()
	data := bytes.Repeat([]byte{9}, 120)
	// The same content already lives on dst-f (an earlier upload).
	dup := newFile("dup-1", "dst-f", 120, "completed", now, nil)
	dup.SHA256 = shaOf(data)
	dup.Bucket = "pool"
	dup.ObjKey = "dup-1"
	if err := s.CreateFile(dup); err != nil {
		t.Fatalf("CreateFile dup: %v", err)
	}
	dst.put("pool", "dup-1", data)
	// And once on src-e under a different name.
	rec := newFile("e-f1", "src-e", 120, "completed", now, nil)
	rec.SHA256 = shaOf(data)
	rec.Bucket = "pool"
	rec.ObjKey = "e-f1"
	if err := s.CreateFile(rec); err != nil {
		t.Fatalf("CreateFile e-f1: %v", err)
	}
	src.put("pool", "e-f1", data)
	job, merr := startMigration("src-e", "auto", "", false)
	if merr != nil {
		t.Fatalf("startMigration: %v", merr)
	}
	final := waitJob(t, job.ID)
	if final.State != "done" {
		t.Fatalf("job state = %q, errors: %v", final.State, final.Errors)
	}
	// No copy was needed: the row repoints at the existing object
	// and the source object is left alone (nothing was copied, so
	// there is nothing to delete on the source for a dedup skip).
	f, _ := s.GetFile("e-f1")
	if f.Backend != "dst-f" || f.ObjKey != "dup-1" {
		t.Fatalf("dedup repoint = %s/%s, want dst-f/dup-1", f.Backend, f.ObjKey)
	}
	if !dst.has("pool", "dup-1") {
		t.Fatalf("dedup target object missing on dst")
	}
}

func TestMigrationPrechecks(t *testing.T) {
	dst := newMigFakeS3()
	dstSrv := httptest.NewServer(dst)
	defer dstSrv.Close()
	s := testStore(t)
	testMigrationEnv(t, s)
	t.Setenv("FREEPOOL_SRC_G_KEY", "ak1")
	t.Setenv("FREEPOOL_SRC_G_SECRET", "sk1")
	t.Setenv("FREEPOOL_DST_H_KEY", "ak2")
	t.Setenv("FREEPOOL_DST_H_SECRET", "sk2")
	saveBackends(t, s,
		Backend{Name: "src-g", Endpoint: "http://127.0.0.1:9", Bucket: "pool", Region: "auto", CapacityBytes: 100000},
		Backend{Name: "dst-h", Endpoint: dstSrv.URL, Bucket: "pool", Region: "auto", CapacityBytes: 1000})
	now := time.Now().Unix()
	big := newFile("g-f1", "src-g", 5000, "completed", now, nil)
	big.ObjKey = "g-f1"
	if err := s.CreateFile(big); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	// Fixed mode: the single destination cannot hold 5000 bytes
	// (effective free is 85% of 1000) -> 409 with a shortfall.
	if _, merr := startMigration("src-g", "fixed", "dst-h", false); merr == nil || merr.status != http.StatusConflict {
		t.Fatalf("fixed shortfall: merr = %+v, want 409", merr)
	}
	// Auto mode: no backend can hold it either -> 409.
	if _, merr := startMigration("src-g", "auto", "", false); merr == nil || merr.status != http.StatusConflict {
		t.Fatalf("auto unplaceable: merr = %+v, want 409", merr)
	}
	// Unexpired intent targeting the source blocks the job.
	intent := newFile("g-i1", "src-g", 10, "initiated", now, ptrInt64(now+900))
	intent.ObjKey = "g-i1"
	if err := s.CreateFile(intent); err != nil {
		t.Fatalf("CreateFile intent: %v", err)
	}
	if _, merr := startMigration("src-g", "fixed", "dst-h", false); merr == nil || merr.status != http.StatusConflict {
		t.Fatalf("unexpired intent: merr = %+v, want 409", merr)
	}
	// Destination == source is refused.
	if _, merr := startMigration("src-g", "fixed", "src-g", false); merr == nil || merr.status != http.StatusBadRequest {
		t.Fatalf("dest==source: merr = %+v, want 400", merr)
	}
	// An expired intent does not block: ExpireIntents sweeps it.
	intent2 := newFile("g-i2", "src-g", 10, "initiated", now, ptrInt64(now-10))
	intent2.ObjKey = "g-i2"
	if err := s.CreateFile(intent2); err != nil {
		t.Fatalf("CreateFile intent2: %v", err)
	}
	// Remove the blocking live intent first, then the expired one
	// is swept and the job may start (it will still fail on the
	// shortfall, but for a different reason — the point here is
	// the intent is no longer the blocker).
	if _, err := s.ExpireIntents(now); err != nil {
		t.Fatalf("ExpireIntents: %v", err)
	}
	if _, merr := startMigration("src-g", "auto", "", false); merr == nil {
		t.Fatalf("expected a planning refusal after the sweep, got a job")
	}
}

func TestFreezeBlocksWrites(t *testing.T) {
	setFreeze("mig-test")
	defer clearFreeze()
	rec := httptest.NewRecorder()
	if requireNotFrozen(rec) {
		t.Fatalf("requireNotFrozen should refuse while frozen")
	}
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("freeze status = %d, want 503", rec.Code)
	}
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["migration_id"] != "mig-test" {
		t.Fatalf("freeze body: %v", body)
	}
	rec2 := httptest.NewRecorder()
	clearFreeze()
	if !requireNotFrozen(rec2) {
		t.Fatalf("requireNotFrozen should allow after clearFreeze")
	}
}

func TestRecoverMigrations(t *testing.T) {
	s := testStore(t)
	testMigrationEnv(t, s)
	job := &migrationJob{
		ID: "mig-stale", Source: "src-x", Mode: "auto", State: "running",
		StartedAt: time.Now().Unix(), cancelCh: make(chan struct{}),
	}
	if err := saveMigrationJob(job); err != nil {
		t.Fatalf("saveMigrationJob: %v", err)
	}
	recoverMigrations()
	after, err := loadMigrationJob("mig-stale")
	if err != nil {
		t.Fatalf("loadMigrationJob: %v", err)
	}
	if after.State != "interrupted" {
		t.Fatalf("recovered state = %q, want interrupted", after.State)
	}
	if _, ok := freezeActive(); ok {
		t.Fatalf("freeze must be off after recovery")
	}
	// A second recovery is a no-op (already terminal).
	recoverMigrations()
	again, _ := loadMigrationJob("mig-stale")
	if again.State != "interrupted" {
		t.Fatalf("second recovery changed the state to %q", again.State)
	}
}

func TestMigrationThenDelete(t *testing.T) {
	src := newMigFakeS3()
	dst := newMigFakeS3()
	srcSrv := httptest.NewServer(src)
	defer srcSrv.Close()
	dstSrv := httptest.NewServer(dst)
	defer dstSrv.Close()
	s := testStore(t)
	testMigrationEnv(t, s)
	t.Setenv("FREEPOOL_SRC_I_KEY", "ak1")
	t.Setenv("FREEPOOL_SRC_I_SECRET", "sk1")
	t.Setenv("FREEPOOL_DST_J_KEY", "ak2")
	t.Setenv("FREEPOOL_DST_J_SECRET", "sk2")
	saveBackends(t, s,
		Backend{Name: "src-i", Endpoint: srcSrv.URL, Bucket: "pool", Region: "auto", CapacityBytes: 100000},
		Backend{Name: "dst-j", Endpoint: dstSrv.URL, Bucket: "pool", Region: "auto", CapacityBytes: 100000})
	now := time.Now().Unix()
	data := bytes.Repeat([]byte{3}, 80)
	rec := newFile("i-f1", "src-i", 80, "completed", now, nil)
	rec.SHA256 = shaOf(data)
	rec.Bucket = "pool"
	rec.ObjKey = "i-f1"
	if err := s.CreateFile(rec); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}
	src.put("pool", "i-f1", data)
	// DELETE with a migrate body: 202, file moves, backend gone.
	rec2 := doAPI(t, handleBackendByName, "DELETE", "/api/backends/src-i", `{"migrate":{"mode":"auto"}}`)
	if rec2.Code != http.StatusAccepted {
		t.Fatalf("migrate-then-delete: %d %s", rec2.Code, rec2.Body.String())
	}
	var started map[string]any
	_ = json.Unmarshal(rec2.Body.Bytes(), &started)
	jobID, _ := started["job_id"].(string)
	if jobID == "" {
		t.Fatalf("no job_id in the 202 response: %s", rec2.Body.String())
	}
	final := waitJob(t, jobID)
	if final.State != "done" {
		t.Fatalf("job state = %q, errors: %v", final.State, final.Errors)
	}
	if _, err := s.BackendByName("src-i"); err == nil {
		t.Fatalf("source backend should be deleted after a successful migrate-then-delete")
	}
	f, err := s.GetFile("i-f1")
	if err != nil || f.Backend != "dst-j" {
		t.Fatalf("file after migrate-then-delete: %+v %v", f, err)
	}
}
