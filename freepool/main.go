// Command freepool is the Go port of freepool.py: an S3-only free-storage
// aggregator middleware.
//
// It stores ONLY metadata and the file -> backend mapping in SQLite.
// File bytes never pass through this server:
//
//	client -> POST /api/upload-intent  (middleware picks backend, signs URL)
//	client -> PUT <presigned URL>      (direct to R2 / B2 / U3 / Oracle)
//	client -> POST /api/complete       (middleware HEAD-verifies, records it)
//	client -> GET  /api/download?id=  (302 redirect to a presigned GET URL)
//
// Business trade-offs (locked 2026-12-14, see ../MVP-DESIGN.md §2;
// placement changed to best-fit on 2026-12-16, see store.go):
// whole-file single-backend placement, best-fit placement with an 85%
// hard write-stop, two-phase upload with a 15-minute lease, copy-on-write
// versions, soft-delete to a 7-day trash, S3-native API with WebDAV as
// a future translation layer.
//
// Configuration is by environment only; secrets never go in a config
// file or the database:
//
//	FREEPOOL_TOKEN       required, Bearer token for the API
//	FREEPOOL_CONFIG      backends.json path (default backends.json)
//	FREEPOOL_DB          SQLite path (default freepool.db)
//	FREEPOOL_PORT        listen port (default 8080, 127.0.0.1 only)
//	FREEPOOL_VERIFY      "1" to HEAD-verify on /complete (default "1")
//	FREEPOOL_<NAME>_KEY / FREEPOOL_<NAME>_SECRET  one pair per backend
//	                     (name upper-cased, non-alphanumerics become "_")
//
// Build:
//
//	go build -o freepool .
//	GOARCH=arm64 CGO_ENABLED=0 go build -o freepool-arm64 .  # for titan
package main

import (
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
)

const (
	UploadExpires         = 900                    // 15 min presigned PUT = intent lease
	MultipartLeaseSeconds = 7200                   // 2 h multipart lease (see below)
	DownloadExpires       = 3600                   // 1 h presigned GET
	MaxSinglePut          = 5 * 1024 * 1024 * 1024 // 5 GiB
	WriteStopFraction     = 0.85                   // hard write-stop at 85% of nominal
	TrashRetentionSeconds = 7 * 24 * 3600          // soft-deleted files kept 7 days
)

var (
	db               *sql.DB
	token            string
	verifyOnComplete bool
)

func backendCreds(name string) (string, string) {
	// Backend names are mapped to env vars by upper-casing and turning
	// every non-alphanumeric character into "_": "gaia-disk" reads
	// FREEPOOL_GAIA_DISK_KEY / FREEPOOL_GAIA_DISK_SECRET. (Dashes in
	// names used to be passed through verbatim, which bash cannot
	// export, so disk backends got no credentials at all.)
	upper := ""
	for _, c := range name {
		switch {
		case c >= 'a' && c <= 'z':
			upper += string(c - 'a' + 'A')
		case (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9'):
			upper += string(c)
		default:
			upper += "_"
		}
	}
	return os.Getenv("FREEPOOL_" + upper + "_KEY"), os.Getenv("FREEPOOL_" + upper + "_SECRET")
}

func main() {
	token = os.Getenv("FREEPOOL_TOKEN")
	if token == "" {
		log.Fatal("Set FREEPOOL_TOKEN first (e.g. FREEPOOL_TOKEN=$(openssl rand -hex 16)).")
	}
	verifyOnComplete = os.Getenv("FREEPOOL_VERIFY") != "0"
	configPath := os.Getenv("FREEPOOL_CONFIG")
	if configPath == "" {
		configPath = "backends.json"
	}
	dbPath := os.Getenv("FREEPOOL_DB")
	if dbPath == "" {
		dbPath = "freepool.db"
	}
	var err error
	db, err = openDB(dbPath)
	if err != nil {
		log.Fatalf("open db: %v", err)
	}
	defer db.Close()
	backends, err := loadBackends(db, configPath)
	if err != nil {
		if os.IsNotExist(err) {
			fmt.Printf("WARNING: no %s found — running with zero backends (quota/intent will report empty). Copy backends.json.example first.\n", configPath)
			backends = nil
		} else {
			log.Fatalf("load backends: %v", err)
		}
	}
	port := os.Getenv("FREEPOOL_PORT")
	if port == "" {
		port = "8080"
	}
	if _, err := strconv.Atoi(port); err != nil {
		log.Fatalf("bad FREEPOOL_PORT %q", port)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", handleUI)
	mux.HandleFunc("/api/health", handleHealth)
	mux.HandleFunc("/api/quota", handleQuota)
	mux.HandleFunc("/api/nodes", handleNodes)
	mux.HandleFunc("/api/files", handleFiles)
	mux.HandleFunc("/api/download", handleDownload)
	mux.HandleFunc("/api/download-url", handleDownloadURL)
	mux.HandleFunc("/api/upload-intent", handleUploadIntent)
	mux.HandleFunc("/api/complete", handleComplete)
	mux.HandleFunc("/api/multipart/start", handleMultipartStart)
	mux.HandleFunc("/api/reconcile", handleReconcile)
	// /api/files/<id> (DELETE) and /api/files/<id>/restore (POST)
	mux.HandleFunc("/api/files/", handleFileByID)
	fmt.Printf("FreePool listening on 127.0.0.1:%s (%d backends, verify_on_complete=%v)\n",
		port, len(backends), verifyOnComplete)
	log.Fatal(http.ListenAndServe("127.0.0.1:"+port, mux))
}
