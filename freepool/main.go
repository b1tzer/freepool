// Command freepool is the Go port of freepool.py: an S3-only free-storage
// aggregator middleware.
//
// It stores ONLY metadata and the file -> backend mapping, in a
// pluggable store (see store.go; default SQLite). All file bytes
// pass through this server (batch 2, upload/download relay):
//
//	client -> POST /api/upload-intent  (middleware picks backend, mints a ticket)
//	client -> PUT  /api/relay/upload?ticket=... (FreePool streams it to the backend)
//	client -> POST /api/complete       (middleware HEAD-verifies, records it)
//	client -> GET  /api/download?id=  (302 to /api/relay/download?ticket=...)
//	client -> GET  /api/relay/download?ticket=... (FreePool streams it back)
//
// The ticket in the relay URL is the whole authorisation (see
// tickets.go): no login header is needed, so a new browser tab
// can download and the existing scripts work unchanged — they
// just PUT/GET the returned URL. Cost: every transfer crosses
// the server, counted once in and once out of its bandwidth.
//
// Business trade-offs (locked 2026-12-14, see ../MVP-DESIGN.md §2;
// placement changed to best-fit on 2026-12-16, see store.go):
// whole-file single-backend placement, best-fit placement with a
// configurable write-stop (default 95%, i.e. 5% reserve), two-phase
// upload with a 15-minute lease, copy-on-write versions, soft-delete
// to a 7-day trash (reconcile physically purges
// trash past 7 days; trash can also be purged by hand), metadata-only
// folders (v0.5.0: folders are rows in the metadata store, files
// carry folder_id, object keys are flat file ids — see folders.go),
// an append-only audit log (store + file), S3-native API with WebDAV
// as a future translation layer.
//
// Configuration is by environment only; secrets never go in a config
// file or the database:
//
//	FREEPOOL_TOKEN       required, Bearer token for the API
//	FREEPOOL_CONFIG      backends.json path (default backends.json)
//	FREEPOOL_STORE       metadata store: sqlite (default), mysql,
//	                     postgres, redis
//	FREEPOOL_DB          SQLite path (default freepool.db)
//	FREEPOOL_DSN         connection string for mysql / postgres
//	                     (driver DSN) and redis (redis:// URL or
//	                     host:port; default 127.0.0.1:6379)
//	FREEPOOL_PORT        listen port (default 8080, 127.0.0.1 only)
//	FREEPOOL_HOST        listen address (default 127.0.0.1; set to
//	                     0.0.0.0 in Docker, where the container must
//	                     accept connections from the Docker network)
//	FREEPOOL_VERIFY      "1" to HEAD-verify on /complete (default "1");
//	                     only seeds the setting on a fresh store —
//	                     the Settings tab owns the value after that
//	FREEPOOL_SECRET_KEY  32-byte master key (64 hex chars or base64)
//	                     for OAuth secret encryption + session signing;
//	                     without it a 0600 secret.key file is created
//	                     (FREEPOOL_SECRET_KEY_FILE overrides the path)
//	FREEPOOL_GITHUB_CLIENT_ID / FREEPOOL_GITHUB_CLIENT_SECRET
//	FREEPOOL_GOOGLE_CLIENT_ID / FREEPOOL_GOOGLE_CLIENT_SECRET
//	                     OAuth credentials: seed the settings on a
//	                     fresh store, or paste them in the Settings tab
//	FREEPOOL_ALLOWED_GITHUB_USERS / FREEPOOL_ALLOWED_GOOGLE_EMAILS
//	                     comma-separated login allowlist (defaults:
//	                     b1tzer / wk983843@gmail.com); seeds the
//	                     settings on a fresh store
//	FREEPOOL_<NAME>_KEY / FREEPOOL_<NAME>_SECRET  one pair per backend
//	                     (name upper-cased, non-alphanumerics become "_")
//
// Build:
//
//	go build -o freepool .
//	GOARCH=arm64 CGO_ENABLED=0 go build -o freepool-arm64 .  # for titan
package main

import (
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
)

const (
	UploadExpires         = 900                    // 15 min relay upload ticket = intent lease
	MultipartLeaseSeconds = 7200                   // 2 h multipart lease (see below)
	MaxSinglePut          = 5 * 1024 * 1024 * 1024 // 5 GiB
	// TrashRetentionSeconds is the default trash retention; the live
	// value comes from settings (trash_retention_days, default 7).
	TrashRetentionSeconds = 7 * 24 * 3600 // soft-deleted files kept 7 days
)

var (
	store Store
	token string
)

// Version is the release tag (e.g. v0.14.2), set at build time via
// -ldflags "-X main.Version=..."; "dev" for local builds.
var Version = "dev"

// handleVersion serves GET /api/version: the release tag this binary
// was built with. Public like /api/health — a version string reveals
// nothing sensitive.
func handleVersion(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"version": Version})
}

// openStore selects the metadata store from FREEPOOL_STORE. A bad
// store name or a failed open is fatal at startup, never a silent
// fallback to SQLite — running on the wrong store would corrupt the
// usage accounting.
func openStore() (Store, error) {
	kind := os.Getenv("FREEPOOL_STORE")
	if kind == "" {
		kind = "sqlite"
	}
	dsn := os.Getenv("FREEPOOL_DSN")
	switch kind {
	case "sqlite":
		path := os.Getenv("FREEPOOL_DB")
		if path == "" {
			path = "freepool.db"
		}
		return openSQLStore(dialectSQLite, path)
	case "mysql":
		if dsn == "" {
			return nil, fmt.Errorf("FREEPOOL_STORE=mysql needs FREEPOOL_DSN, e.g. user:pass@tcp(127.0.0.1:3306)/freepool")
		}
		return openSQLStore(dialectMySQL, dsn)
	case "postgres":
		if dsn == "" {
			return nil, fmt.Errorf("FREEPOOL_STORE=postgres needs FREEPOOL_DSN, e.g. postgres://user:pass@127.0.0.1:5432/freepool?sslmode=disable")
		}
		return openSQLStore(dialectPostgres, dsn)
	case "redis":
		return openRedisStore(dsn)
	default:
		return nil, fmt.Errorf("unknown FREEPOOL_STORE %q (want sqlite, mysql, postgres, redis)", kind)
	}
}

func backendCreds(name string) (string, string) {
	// UI-added backends keep their credentials encrypted in
	// settings (see backends.go); check there first. Backends from
	// backends.json have no stored credentials, so they fall through
	// to the environment variables below and keep working unchanged.
	// (The store guard is for unit tests that never open a store.)
	if store != nil {
		if ak, sk := backendCredsFromSettings(name); ak != "" {
			return ak, sk
		}
	}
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
	configPath := os.Getenv("FREEPOOL_CONFIG")
	if configPath == "" {
		configPath = "backends.json"
	}
	var err error
	store, err = openStore()
	if err != nil {
		log.Fatalf("open store: %v", err)
	}
	defer store.Close()
	// One-time folder migration (v0.5.0): legacy names containing
	// "/" become folder rows + basename files. Idempotent — a second
	// run finds no "/" names and does nothing — and it never fails
	// startup over one bad legacy row (see migrateFolders).
	if n, err := migrateFolders(store); err != nil {
		log.Fatalf("migrate folders: %v", err)
	} else if n > 0 {
		fmt.Printf("migrated %d files from name-derived folders to metadata folders\n", n)
	}
	// The master key secures OAuth secrets and sessions; settings
	// load after it so stored secrets can be decrypted.
	if err := initSecretKey(); err != nil {
		log.Fatalf("secret key: %v", err)
	}
	if err := initSettings(store); err != nil {
		log.Fatalf("load settings: %v", err)
	}
	// Any migration that was running when the process stopped is
	// interrupted: the freeze lifts and no backend is deleted.
	// (See recoverMigrations in migrate.go.)
	recoverMigrations()
	// backends.json is seed-only (v0.8.0): the store is the source
	// of truth after first boot, so backends added or deleted in
	// the web UI survive restarts. Previously startup overwrote
	// the store list from the file, which would have wiped UI
	// changes on every restart.
	cfgBackends, cfgErr := readBackendsConfig(configPath)
	if cfgErr != nil && !os.IsNotExist(cfgErr) {
		log.Fatalf("load backends: %v", cfgErr)
	}
	existing, err := store.ListBackends()
	if err != nil {
		log.Fatalf("list backends: %v", err)
	}
	var backends []Backend
	switch {
	case len(existing) > 0:
		backends = existing
		if cfgErr == nil && len(cfgBackends) > 0 {
			fmt.Printf("backends.json ignored: store already has %d backend(s)\n", len(existing))
		}
	case cfgErr == nil:
		if err := store.SaveBackends(cfgBackends); err != nil {
			log.Fatalf("save backends: %v", err)
		}
		backends = cfgBackends
		fmt.Printf("seeded %d backend(s) from %s\n", len(cfgBackends), configPath)
	default:
		fmt.Printf("WARNING: no %s found — running with zero backends (quota/intent will report empty). Copy backends.json.example first.\n", configPath)
		backends = nil
	}
	port := os.Getenv("FREEPOOL_PORT")
	if port == "" {
		port = "8080"
	}
	if _, err := strconv.Atoi(port); err != nil {
		log.Fatalf("bad FREEPOOL_PORT %q", port)
	}
	host := os.Getenv("FREEPOOL_HOST")
	if host == "" {
		host = "127.0.0.1"
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", handleUI)
	mux.HandleFunc("/api/health", handleHealth)
	mux.HandleFunc("/api/version", handleVersion)
	mux.HandleFunc("/api/auth-config", handleAuthConfig)
	mux.HandleFunc("/api/auth/login", handleAuthLogin)
	mux.HandleFunc("/api/auth/me", handleAuthMe)
	mux.HandleFunc("/api/auth/change-username", handleAuthChangeUsername)
	mux.HandleFunc("/api/auth/change-password", handleAuthChangePassword)
	mux.HandleFunc("/api/csrf", handleCSRF)
	mux.HandleFunc("/api/settings", handleSettings)
	mux.HandleFunc("/api/logout", handleLogout)
	mux.HandleFunc("/auth/github", func(w http.ResponseWriter, r *http.Request) {
		handleAuthStart(w, r, &githubProvider)
	})
	mux.HandleFunc("/auth/google", func(w http.ResponseWriter, r *http.Request) {
		handleAuthStart(w, r, &googleProvider)
	})
	mux.HandleFunc("/auth/github/callback", func(w http.ResponseWriter, r *http.Request) {
		handleAuthCallback(w, r, &githubProvider)
	})
	mux.HandleFunc("/auth/google/callback", func(w http.ResponseWriter, r *http.Request) {
		handleAuthCallback(w, r, &googleProvider)
	})
	mux.HandleFunc("/api/quota", handleQuota)
	mux.HandleFunc("/api/nodes", handleNodes)
	mux.HandleFunc("/api/files", handleFiles)
	mux.HandleFunc("/api/folders", handleFolders)
	mux.HandleFunc("/api/folders/", handleFolderByID)
	mux.HandleFunc("/api/download", handleDownload)
	mux.HandleFunc("/api/download-url", handleDownloadURL)
	mux.HandleFunc("/api/relay/upload", handleRelayUpload)
	mux.HandleFunc("/api/relay/part", handleRelayPart)
	mux.HandleFunc("/api/relay/download", handleRelayDownload)
	mux.HandleFunc("/api/upload-intent", handleUploadIntent)
	mux.HandleFunc("/api/upload-relay", handleUploadRelay)
	mux.HandleFunc("/api/complete", handleComplete)
	mux.HandleFunc("/api/multipart/start", handleMultipartStart)
	mux.HandleFunc("/api/multipart/part", handleMultipartPart)
	mux.HandleFunc("/api/multipart/complete", handleMultipartComplete)
	mux.HandleFunc("/api/multipart/abort", handleMultipartAbort)
	mux.HandleFunc("/api/uploads/pending", handleUploadsPending)
	mux.HandleFunc("/api/uploads/discard", handleUploadDiscard)
	mux.HandleFunc("/api/reconcile", handleReconcile)
	mux.HandleFunc("/api/audit", handleAudit)
	mux.HandleFunc("/api/backends", handleBackends)
	mux.HandleFunc("/api/backends/test", handleBackendTest)
	mux.HandleFunc("/api/backends/", handleBackendByName)
	mux.HandleFunc("/api/migrations", handleMigrations)
	mux.HandleFunc("/api/migrations/", handleMigrationByID)
	// /api/files/<id> (DELETE) and /api/files/<id>/restore (POST)
	mux.HandleFunc("/api/files/", handleFileByID)
	// WebDAV (v0.6.0): mounted at the fixed prefix /dav (v0.6.2:
	// not user-configurable). The handler itself returns 404 while
	// dav_enabled is false.
	st := getSettings()
	mux.HandleFunc(davPrefix, handleDav)
	mux.HandleFunc(davPrefix+"/", handleDav)
	// Sweep orphaned WebDAV staging files from interrupted uploads.
	sweepDavStaging()
	// Sweep expired password sessions (v0.14.0); the API token and
	// OAuth cookies are unaffected by restarts either way.
	startPasswordSessionJanitor()
	// A purge interrupted by a crash leaves its row in 'purging':
	// invisible in every list and never re-driven. Reclaim those
	// rows at startup, when no purge can be in flight — the next
	// purge retries them (see reclaimStalePurging).
	reclaimStalePurging()
	// Sweep expired trash in the background (v0.14.6): the 7-day
	// purge used to run only inside a manual POST /api/reconcile.
	startTrashPurgeLoop()
	fmt.Printf("FreePool listening on %s:%s (%d backends, verify_on_complete=%v, github_oauth=%v, google_oauth=%v, webdav=%v)\n",
		host, port, len(backends), getSettings().VerifyOnComplete, getSettings().GitHubEnabled, getSettings().GoogleEnabled, st.DavEnabled)
	log.Fatal(http.ListenAndServe(host+":"+port, mux))
}
