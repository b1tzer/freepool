// Command pool-agent is a minimal single-node S3-compatible object
// store backing one local disk (/srv/pool) for FreePool.
//
// It implements the S3 subset FreePool needs — PUT/GET/HEAD/DELETE
// object, CreateMultipartUpload / UploadPart / CompleteMultipartUpload /
// AbortMultipartUpload — plus GET /health. Authentication is SigV4
// (presigned URLs and Authorization-header signatures), verified
// against the same canonicalization rules FreePool signs with.
//
// Whole files only: an object key maps to exactly one complete file
// on disk (ETag and Content-Type ride in xattrs). Nothing is chunked,
// striped or repacked at any level.
//
// Configuration is by environment only; secrets never go in a config
// file, the database, or a log:
//
//	POOL_ADDR            listen address (default ":3900")
//	POOL_DIR             data directory (default "/srv/pool")
//	POOL_BUCKET          the one bucket served (default "pool")
//	POOL_ACCESS_KEY      required, S3 access key for this node
//	POOL_SECRET_KEY      required, S3 secret key for this node
//	POOL_CAPACITY_BYTES  quota for the pool (0 = disk free only)
//	POOL_MIN_FREE_BYTES  disk-free reserve refused below (default 2 GiB)
//
// Build:
//
//	go build -o pool-agent .
//	GOARCH=arm64 CGO_ENABLED=0 go build -o pool-agent-arm64 .  # titan
package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"
)

const version = "pool-agent 1.0.0"

const (
	xattrETag = "user.pool.etag"
	xattrCT   = "user.pool.content-type"
)

type config struct {
	addr      string
	dir       string
	bucket    string
	accessKey string
	secretKey string
	capacity  int64 // 0 = no quota, disk free only
	minFree   int64
}

type server struct {
	cfg         config
	used        atomic.Int64 // bytes of completed objects on disk
	reserved    int64        // bytes admitted for in-flight single PUTs
	mu          sync.Mutex
	uploadLocks map[string]*sync.Mutex // one lock per multipart upload id
}

// lockUpload serializes CompleteMultipartUpload / AbortMultipartUpload
// for one upload id. A client that retries a slow complete (boto3's
// default read timeout is 60s; concatenating multi-GiB parts takes
// minutes on these disks) must not spawn parallel concatenations of
// the same parts: each one reads gigabytes for nothing and they race
// on the staging dir. Lock entries are never removed; uploads are
// rare enough that the map stays tiny.
func (s *server) lockUpload(id string) func() {
	s.mu.Lock()
	if s.uploadLocks == nil {
		s.uploadLocks = make(map[string]*sync.Mutex)
	}
	m, ok := s.uploadLocks[id]
	if !ok {
		m = &sync.Mutex{}
		s.uploadLocks[id] = m
	}
	s.mu.Unlock()
	m.Lock()
	return func() { m.Unlock() }
}

func getenvInt(name string, def int64) int64 {
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		log.Fatalf("bad %s %q: %v", name, v, err)
	}
	return n
}

func loadConfig() config {
	cfg := config{
		addr:      os.Getenv("POOL_ADDR"),
		dir:       os.Getenv("POOL_DIR"),
		bucket:    os.Getenv("POOL_BUCKET"),
		accessKey: os.Getenv("POOL_ACCESS_KEY"),
		secretKey: os.Getenv("POOL_SECRET_KEY"),
		capacity:  getenvInt("POOL_CAPACITY_BYTES", 0),
		minFree:   getenvInt("POOL_MIN_FREE_BYTES", 2<<30),
	}
	if cfg.addr == "" {
		cfg.addr = ":3900"
	}
	if cfg.dir == "" {
		cfg.dir = "/srv/pool"
	}
	if cfg.bucket == "" {
		cfg.bucket = "pool"
	}
	if cfg.accessKey == "" || cfg.secretKey == "" {
		log.Fatal("Set POOL_ACCESS_KEY and POOL_SECRET_KEY first.")
	}
	return cfg
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// diskStats returns total and available bytes of the filesystem
// holding dir.
func diskStats(dir string) (total, avail int64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	return int64(st.Blocks) * int64(st.Bsize), int64(st.Bavail) * int64(st.Bsize), nil
}

func setXattr(path, name, value string) error {
	return unix.Setxattr(path, name, []byte(value), 0)
}

func getXattr(path, name string) (string, error) {
	buf := make([]byte, 512)
	n, err := unix.Getxattr(path, name, buf)
	if err != nil {
		return "", err
	}
	return string(buf[:n]), nil
}

// initUsed walks the pool once at startup and sums completed objects.
// Temp files (.tmp-*), the multipart staging dir (.uploads) and
// anything hidden are excluded.
func (s *server) initUsed() error {
	var total int64
	err := filepath.WalkDir(s.cfg.dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".uploads" {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".tmp-") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		total += info.Size()
		return nil
	})
	if err != nil {
		return err
	}
	s.used.Store(total)
	return nil
}

// admit reserves room for a single PUT of size bytes (size < 0 means
// unknown length: only the disk-free reserve is checked). It returns
// false when the write must be refused.
func (s *server) admit(size int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if size >= 0 && s.cfg.capacity > 0 &&
		s.used.Load()+s.reserved+size > s.cfg.capacity {
		return false
	}
	_, avail, err := diskStats(s.cfg.dir)
	if err == nil {
		need := size
		if need < 0 {
			need = 0
		}
		if avail-need < s.cfg.minFree {
			return false
		}
	}
	if size > 0 {
		s.reserved += size
	}
	return true
}

func (s *server) releaseReserved(size int64) {
	if size <= 0 {
		return
	}
	s.mu.Lock()
	s.reserved -= size
	s.mu.Unlock()
}

// commitReserved moves an admitted reservation into used, adjusting
// for the actual bytes written and a replaced object's old size.
func (s *server) commitReserved(admitted, actual, oldSize int64) {
	if admitted > 0 {
		s.mu.Lock()
		s.reserved -= admitted
		s.mu.Unlock()
	}
	s.used.Add(actual - oldSize)
}

func writeJSON(w http.ResponseWriter, code int, obj any) {
	body, _ := json.Marshal(obj)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(code)
	w.Write(body)
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeS3Error(w, http.StatusMethodNotAllowed, "MethodNotAllowed", "only GET is allowed on /health")
		return
	}
	total, avail, _ := diskStats(s.cfg.dir)
	hn, _ := os.Hostname()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "hostname": hn, "bucket": s.cfg.bucket,
		"capacity_bytes": s.cfg.capacity, "used_bytes": s.used.Load(),
		"disk_total_bytes": total, "disk_available_bytes": avail,
		"version": version,
	})
}

// statusWriter records the status code for the access log.
type statusWriter struct {
	http.ResponseWriter
	status  int
	written int64
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	w.written += int64(n)
	return n, err
}

// ServeHTTP logs method, path and status only — never the query
// string (presigned URLs carry bearer-capable signatures) and never
// an Authorization header.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
	start := time.Now()
	if r.URL.Path == "/health" {
		s.handleHealth(sw, r)
	} else {
		s.handleS3(sw, r)
	}
	log.Printf("%s %s %d %dB %s", r.Method, r.URL.Path, sw.status, sw.written, time.Since(start).Round(time.Millisecond))
}

func main() {
	cfg := loadConfig()
	if err := os.MkdirAll(cfg.dir, 0755); err != nil {
		log.Fatalf("mkdir %s: %v", cfg.dir, err)
	}
	s := &server{cfg: cfg}
	if err := s.initUsed(); err != nil {
		log.Fatalf("scan pool dir: %v", err)
	}
	total, avail, _ := diskStats(cfg.dir)
	fmt.Printf("pool-agent %s: dir=%s bucket=%s capacity=%d used=%d disk_total=%d disk_avail=%d\n",
		version, cfg.dir, cfg.bucket, cfg.capacity, s.used.Load(), total, avail)
	log.Fatal(http.ListenAndServe(cfg.addr, s))
}
