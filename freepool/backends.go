package main

// Backend/device management (v0.8.0): add, list, check and delete
// backends from the web UI.
//
// The backend list lives in the store (seeded once from
// backends.json — see main.go); the Store is the source of truth
// after first boot. Credentials for UI-added backends cannot come
// from environment variables, so they are stored encrypted in the
// settings table with the same AES-256-GCM mechanism as the OAuth
// secrets (crypto.go). backendCreds checks the settings first and
// falls back to the FREEPOOL_<NAME>_KEY/SECRET environment variables,
// so backends from backends.json keep working unchanged.
//
// Kind is the name suffix, the same convention DiskBackends uses:
// a name ending in "-disk" is a pool-agent disk node, anything else
// is an S3 object store. No schema change was needed for kinds.
//
// Deleting a backend never stops the remote pool-agent container
// and never wipes the remote disk or bucket: the objects stay where
// they are until the user cleans them separately. Every delete
// response carries the node cleanup command for disk backends.

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
)

const (
	// poolAgentImage is the image the docker command installs for a
	// new disk node. Keep in step with the pool-agent release.
	poolAgentImage = "ghcr.io/b1tzer/pool-agent:0.4.1"
	// poolAgentPort is the port pool-agent listens on (POOL_ADDR).
	poolAgentPort = "3900"
)

// --- credentials in settings ---

func backendCredKeySetting(name string) string   { return "backend." + name + ".key" }
func backendCredSecretSetting(name string) string { return "backend." + name + ".secret" }

func saveBackendCreds(name, ak, sk string) error {
	if err := store.SetSetting(backendCredKeySetting(name), ak); err != nil {
		return err
	}
	enc, err := encryptSecret(sk)
	if err != nil {
		return err
	}
	return store.SetSetting(backendCredSecretSetting(name), enc)
}

func deleteBackendCreds(name string) {
	// Storing "" clears the value (the same pattern saveSettings
	// uses to clear a secret); the key row itself is harmless.
	_ = store.SetSetting(backendCredKeySetting(name), "")
	_ = store.SetSetting(backendCredSecretSetting(name), "")
}

// backendCredsFromSettings returns the stored credentials for a
// UI-added backend, or ("", "") when none are stored.
func backendCredsFromSettings(name string) (string, string) {
	ak, err := store.GetSetting(backendCredKeySetting(name))
	if err != nil || ak == "" {
		return "", ""
	}
	sk := ""
	if enc, err := store.GetSetting(backendCredSecretSetting(name)); err == nil {
		sk, _ = decryptSecret(enc)
	}
	return ak, sk
}

// --- validation ---

var backendNameRe = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,62}[a-z0-9])?$`)

// validateBackendName checks a backend name: 1-64 chars, lowercase
// letters, digits and dashes, starting and ending alphanumeric.
// The env-var mapping (upper-case, "-" -> "_") is injective over
// this alphabet, so two different names can never collide in env
// vars. kind "disk" requires the "-disk" suffix (the DiskBackends
// convention); kind "s3" forbids it.
func validateBackendName(name, kind string) error {
	if !backendNameRe.MatchString(name) {
		return errors.New("backend name must be 1-64 chars, lowercase letters, digits and dashes, starting and ending with a letter or digit")
	}
	if kind == "disk" {
		if !strings.HasSuffix(name, "-disk") || len(name) <= len("-disk") {
			return errors.New("disk backend names must end with -disk")
		}
	} else if kind == "s3" {
		if strings.HasSuffix(name, "-disk") {
			return errors.New("s3 backend names must not end with -disk")
		}
	}
	return nil
}

var bucketNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

func validateBucketName(bucket string) error {
	if !bucketNameRe.MatchString(bucket) || strings.Contains(bucket, "..") {
		return errors.New("bucket name must be 3-63 chars, lowercase letters, digits, dots and dashes")
	}
	return nil
}

// normalizeEndpoint parses an endpoint the user typed (scheme and
// port may be omitted for a disk node) into the canonical form
// stored in the backend row. Disk nodes listen on :3900, so a
// missing port means :3900 for them; S3 endpoints keep the scheme's
// default port. A path is never allowed: endpoints are origins.
func normalizeEndpoint(raw, kind string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("endpoint required")
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("bad endpoint: %v", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("endpoint scheme must be http or https")
	}
	if u.Host == "" || u.User != nil || u.Fragment != "" || u.RawQuery != "" {
		return "", errors.New("endpoint must be a plain host[:port]")
	}
	if u.Path != "" && u.Path != "/" {
		return "", errors.New("endpoint must not have a path")
	}
	host := u.Hostname()
	if host == "" {
		return "", errors.New("endpoint host required")
	}
	port := u.Port()
	if port == "" && kind == "disk" {
		port = poolAgentPort
	}
	u.Path = ""
	if port != "" {
		u.Host = host + ":" + port
	} else {
		u.Host = host
	}
	return u.String(), nil
}

// --- key generation ---

const keyAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

func randomKey(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		b[i] = keyAlphabet[int(b[i])%len(keyAlphabet)]
	}
	return string(b), nil
}

// --- docker command ---

// dockerRunCommand renders the exact command to run on a new disk
// node: the released pool-agent image, POOL_DIR=/data with
// /srv/pool mounted there (the compose layout), POOL_BUCKET=pool,
// and the generated credentials. POOL_CAPACITY_BYTES is omitted
// when the capacity is unknown (0): pool-agent then uses the whole
// disk, and the first connection check syncs the detected capacity
// into the backend row.
func dockerRunCommand(b Backend, ak, sk string) string {
	var sb strings.Builder
	sb.WriteString("docker run -d --name pool-agent --restart unless-stopped -p 3900:3900 \\\n")
	sb.WriteString("  -e POOL_ADDR=:3900 -e POOL_DIR=/data -e POOL_BUCKET=pool \\\n")
	sb.WriteString("  -e POOL_ACCESS_KEY=" + ak + " -e POOL_SECRET_KEY=" + sk + " \\\n")
	if b.CapacityBytes > 0 {
		fmt.Fprintf(&sb, "  -e POOL_CAPACITY_BYTES=%d \\\n", b.CapacityBytes)
	}
	sb.WriteString("  -v /srv/pool:/data " + poolAgentImage)
	return sb.String()
}

// nodeCleanupCommand is what the delete response shows for a disk
// backend: stop and remove the container. The data under /srv/pool
// is deliberately left alone — removing it is a separate, explicit
// step for the node owner.
func nodeCleanupCommand() string {
	return "docker stop pool-agent && docker rm pool-agent"
}

// --- probes ---

// probeDiskBackend checks a pool-agent /health. It returns the live
// health (capacity is the node's quota when set, else its disk
// total — the caller picks which) and whether the node answered.
func probeDiskBackend(b Backend) (agentHealth, bool) {
	var zero agentHealth
	resp, err := agentHTTP.Get(strings.TrimRight(b.Endpoint, "/") + "/health")
	if err != nil {
		return zero, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return zero, false
	}
	var h agentHealth
	if err := json.NewDecoder(resp.Body).Decode(&h); err != nil || !h.OK {
		return zero, false
	}
	return h, true
}

// probeDiskCapacity is the capacity FreePool records for a disk
// node: the node's own quota when it has one, else its disk total.
func probeDiskCapacity(h agentHealth) int64 {
	if h.CapacityBytes > 0 {
		return h.CapacityBytes
	}
	return h.DiskTotalBytes
}

// probeS3Backend checks an S3 backend by listing one object key.
// It returns nil when the bucket answers with 200.
func probeS3Backend(b Backend, ak, sk string) error {
	if ak == "" {
		return fmt.Errorf("no credentials for %s", b.Name)
	}
	code, _, body, err := signedRequest(ak, sk, "GET", b.Endpoint, s3URI(b.Bucket, ""), "list-type=2&max-keys=1", b.Region, nil, "")
	if err != nil {
		return err
	}
	if code != 200 {
		return fmt.Errorf("ListObjects on %s: HTTP %d: %s", b.Name, code, strings.TrimSpace(string(body)))
	}
	return nil
}

// --- backend view ---

type backendView struct {
	Name                   string `json:"name"`
	Kind                   string `json:"kind"`
	Endpoint               string `json:"endpoint"`
	PublicEndpoint         string `json:"public_endpoint"`
	Bucket                 string `json:"bucket"`
	Region                 string `json:"region"`
	CapacityBytes          int64  `json:"capacity_bytes"`
	EffectiveCapacityBytes int64  `json:"effective_capacity_bytes"`
	UsedBytes              int64  `json:"used_bytes"`
	ReservedBytes          int64  `json:"reserved_bytes"`
	EffectiveFreeBytes     int64  `json:"effective_free_bytes"`
	WriteAllowed           bool   `json:"write_allowed"`
	LiveFiles              int    `json:"live_files"`
	TrashFiles             int    `json:"trash_files"`
	Intents                int    `json:"intents"`
	IsUp                   bool   `json:"is_up"`
	Version                string `json:"version,omitempty"`
	HasCredentials         bool   `json:"has_credentials"`
}

// buildBackendViews loads every backend with usage, file counts and
// live health. Health probes run concurrently (disk /health is 5s,
// S3 ListObjects is bounded by the probe context) so one slow
// backend cannot stall the list.
func buildBackendViews() ([]backendView, error) {
	all, err := store.ListBackends()
	if err != nil {
		return nil, err
	}
	views := make([]backendView, len(all))
	var wg sync.WaitGroup
	for i, b := range all {
		wg.Add(1)
		go func(i int, b Backend) {
			defer wg.Done()
			used, reserved, _ := store.BackendUsage(b.Name)
			live, trash, intents, _ := store.BackendFileCounts(b.Name)
			ak, _ := backendCreds(b.Name)
			effCap := effectiveCapacity(b.CapacityBytes)
			effFree := effCap - used - reserved
			v := backendView{
				Name: b.Name, Kind: backendKind(b.Name), Endpoint: b.Endpoint,
				PublicEndpoint: b.PublicEndpoint, Bucket: b.Bucket, Region: b.Region,
				CapacityBytes: b.CapacityBytes, EffectiveCapacityBytes: effCap,
				UsedBytes: used, ReservedBytes: reserved, EffectiveFreeBytes: effFree,
				WriteAllowed: effFree > 0, LiveFiles: live, TrashFiles: trash, Intents: intents,
				HasCredentials: ak != "",
			}
			if v.Kind == "disk" {
				if h, ok := probeDiskBackend(b); ok {
					v.IsUp = true
					v.Version = h.Version
				}
			} else {
				if ak, sk := backendCreds(b.Name); ak != "" {
					if err := probeS3Backend(b, ak, sk); err == nil {
						v.IsUp = true
					}
				}
			}
			views[i] = v
		}(i, b)
	}
	wg.Wait()
	if views == nil {
		views = []backendView{}
	}
	return views, nil
}

// saveBackendList persists the full backend list. SaveBackends
// upserts the given rows (and the Redis implementation rebuilds the
// whole list), so callers always pass the complete list — never a
// single row.
func saveBackendList(all []Backend) error {
	return store.SaveBackends(all)
}

// deleteBackendInternal removes one backend row and its stored
// credentials and audits the removal. The caller must have ensured
// the backend holds no files (plain delete) or moved/discarded them
// (migration / force-delete). It never touches the remote node.
func deleteBackendInternal(name string) error {
	return deleteBackendInternalReq(nil, "", name)
}

// deleteBackendInternalReq is deleteBackendInternal for an HTTP
// trigger: r/endpoint name the request for the audit entry. A nil
// request (the migration worker finishing a migrate-then-delete)
// writes the entry without source fields.
func deleteBackendInternalReq(r *http.Request, endpoint string, name string) error {
	if err := store.DeleteBackend(name); err != nil {
		return err
	}
	deleteBackendCreds(name)
	recordAuditReq(r, endpoint, AuditEntry{Action: "backend-delete", Backend: name, Result: "ok"})
	return nil
}

// --- routes ---

// handleBackends serves GET /api/backends (list) and POST
// /api/backends (add a disk or S3 backend).
func handleBackends(w http.ResponseWriter, r *http.Request) {
	if !requireAuth(w, r) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		views, err := buildBackendViews()
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"backends": views})
	case http.MethodPost:
		handleBackendAdd(w, r)
	default:
		writeErr(w, http.StatusNotFound, "not found")
	}
}

func handleBackendAdd(w http.ResponseWriter, r *http.Request) {
	if !requireNotFrozen(w) {
		return
	}
	data, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad json")
		return
	}
	kind := strings.ToLower(strings.TrimSpace(strField(data, "kind")))
	if kind != "disk" && kind != "s3" {
		writeErr(w, http.StatusBadRequest, "kind must be disk or s3")
		return
	}
	name := strings.TrimSpace(strField(data, "name"))
	if err := validateBackendName(name, kind); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if _, err := store.BackendByName(name); err == nil {
		writeErr(w, http.StatusConflict, "a backend named "+name+" already exists")
		return
	} else if !errors.Is(err, ErrNotFound) {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	endpoint, err := normalizeEndpoint(strField(data, "endpoint"), kind)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	capacity := intField(data, "capacity_bytes")
	if capacity < 0 {
		writeErr(w, http.StatusBadRequest, "capacity_bytes must be >= 0")
		return
	}
	all, err := store.ListBackends()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if kind == "disk" {
		b := Backend{Name: name, Endpoint: endpoint, PublicEndpoint: endpoint,
			Bucket: "pool", Region: "pool", CapacityBytes: capacity}
		ak, err := randomKey(20)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		sk, err := randomKey(40)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		// The node is usually not running yet — the user runs the
		// docker command after adding. When it IS already up,
		// auto-detect the capacity from /health instead of
		// trusting the typed value.
		reachable := false
		if h, ok := probeDiskBackend(b); ok {
			reachable = true
			if capacity == 0 {
				b.CapacityBytes = probeDiskCapacity(h)
			}
		}
		if err := saveBackendCreds(name, ak, sk); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if err := saveBackendList(append(all, b)); err != nil {
			deleteBackendCreds(name)
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "backend-add", Backend: name, Result: "ok",
			Detail: fmt.Sprintf(`{"kind":"disk","endpoint":%q,"reachable":%v}`, endpoint, reachable)})
		writeJSON(w, http.StatusCreated, map[string]any{
			"backend":        b,
			"docker_command": dockerRunCommand(b, ak, sk),
			"reachable":      reachable,
			"note":           "Run the docker command on the new server, then use 检查连接 to verify it."})
		return
	}
	// kind == "s3": validate credentials against the bucket BEFORE
	// saving anything, so a typo cannot create a dead backend.
	bucket := strings.TrimSpace(strField(data, "bucket"))
	if err := validateBucketName(bucket); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	region := strings.TrimSpace(strField(data, "region"))
	if region == "" {
		region = "auto"
	}
	ak := strings.TrimSpace(strField(data, "access_key"))
	sk := strField(data, "secret")
	if ak == "" || sk == "" {
		writeErr(w, http.StatusBadRequest, "access_key and secret are required for s3")
		return
	}
	if capacity == 0 {
		writeErr(w, http.StatusBadRequest, "capacity_bytes is required for s3 (the quota you want to enforce)")
		return
	}
	publicEndpoint := strings.TrimSpace(strField(data, "public_endpoint"))
	if publicEndpoint != "" {
		if publicEndpoint, err = normalizeEndpoint(publicEndpoint, "s3"); err != nil {
			writeErr(w, http.StatusBadRequest, "bad public_endpoint: "+err.Error())
			return
		}
	} else {
		publicEndpoint = endpoint
	}
	b := Backend{Name: name, Endpoint: endpoint, PublicEndpoint: publicEndpoint,
		Bucket: bucket, Region: region, CapacityBytes: capacity}
	if err := probeS3Backend(b, ak, sk); err != nil {
		writeErr(w, http.StatusBadGateway, "cannot reach bucket: "+err.Error())
		return
	}
	if err := saveBackendCreds(name, ak, sk); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := saveBackendList(append(all, b)); err != nil {
		deleteBackendCreds(name)
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "backend-add", Backend: name, Result: "ok",
		Detail: fmt.Sprintf(`{"kind":"s3","endpoint":%q,"bucket":%q}`, endpoint, bucket)})
	writeJSON(w, http.StatusCreated, map[string]any{"backend": b})
}

// handleBackendTest serves POST /api/backends/test: a connectivity
// pre-check for an S3 backend that is not saved yet. The request
// carries endpoint/bucket/region/key/secret; the secret is used
// only to sign the listing and is never logged or echoed back.
// The response reports reachability, the bucket's used bytes and
// object count (from a paginated ListObjectsV2 sum — S3 has no
// capacity API, so used space is the only number a listing can
// produce), and a capacity preset matched by endpoint hostname
// (r2 10 GiB, u3 10 GiB, Oracle Always Free 20 GiB) for prefilling
// the capacity field. A failure returns reachable:false with the
// precise S3 error, not a bare status code.
func handleBackendTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !requireAuth(w, r) {
		return
	}
	data, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad json")
		return
	}
	endpoint, err := normalizeEndpoint(strField(data, "endpoint"), "s3")
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	bucket := strings.TrimSpace(strField(data, "bucket"))
	if err := validateBucketName(bucket); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	region := strings.TrimSpace(strField(data, "region"))
	if region == "" {
		region = "auto"
	}
	ak := strings.TrimSpace(strField(data, "access_key"))
	sk := strField(data, "secret")
	if ak == "" || sk == "" {
		writeErr(w, http.StatusBadRequest, "access_key and secret are required")
		return
	}
	used, count, truncated, lerr := s3ListStats(endpoint, bucket, region, ak, sk)
	if lerr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"reachable": false, "error": lerr.Error()})
		return
	}
	out := map[string]any{
		"reachable": true, "used_bytes": used, "object_count": count,
		"truncated": truncated}
	if capBytes, provider, ok := s3CapacityPreset(endpoint); ok {
		out["capacity_preset_bytes"] = capBytes
		out["capacity_preset"] = provider
	}
	writeJSON(w, http.StatusOK, out)
}

// handleBackendByName serves, under /api/backends/<name>/:
//   - DELETE /api/backends/<name>: delete the backend (plain /
//     migrate-then-delete / force-delete — see handleBackendDelete).
//   - GET docker-command: the docker run command for a disk backend
//     (rebuilt from the stored credentials; S3 backends get a 400).
//   - POST check: probe the backend and sync a disk node's detected
//     capacity into the stored row; for S3 it also recomputes used
//     space from a bucket listing.
//   - GET files: the backend's live files (flat list with virtual
//     paths) for the per-device file browser.
//   - POST migrate: start a migration job (see migrate.go).
func handleBackendByName(w http.ResponseWriter, r *http.Request) {
	if !requireAuth(w, r) {
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/backends/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) == 1 && parts[0] != "" && r.Method == http.MethodDelete {
		b, err := store.BackendByName(parts[0])
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				writeErr(w, http.StatusNotFound, "backend not found")
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		handleBackendDelete(w, r, *b)
		return
	}
	if len(parts) != 2 {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	name, action := parts[0], parts[1]
	b, err := store.BackendByName(name)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			writeErr(w, http.StatusNotFound, "backend not found")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	switch {
	case action == "docker-command" && r.Method == http.MethodGet:
		if backendKind(name) != "disk" {
			writeErr(w, http.StatusBadRequest, "docker-command is only for disk backends")
			return
		}
		ak, sk := backendCreds(name)
		if ak == "" {
			writeErr(w, http.StatusInternalServerError, "no credentials for "+name)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"docker_command": dockerRunCommand(*b, ak, sk)})
	case action == "files" && r.Method == http.MethodGet:
		handleBackendFiles(w, r, *b)
	case action == "check" && r.Method == http.MethodPost:
		handleBackendCheck(w, r, *b)
	case action == "migrate" && r.Method == http.MethodPost:
		handleBackendMigrate(w, r, *b)
	default:
		writeErr(w, http.StatusNotFound, "not found")
	}
}

// backendFileView is one live file in a backend's file list: the
// flat row plus its virtual path (folder chain), so the device view
// can show where the file lives without a folder tree.
type backendFileView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Path        string `json:"path"`
	Size        int64  `json:"size"`
	ContentType string `json:"content_type"`
	Backend     string `json:"backend"`
	Bucket      string `json:"bucket"`
	CreatedAt   int64  `json:"created_at"`
	Status      string `json:"status"`
	Starred     bool   `json:"starred"`
}

// handleBackendFiles serves GET /api/backends/<name>/files: the
// backend's live files only (trash and unexpired intents stay in
// their own views), with virtual paths, newest first.
func handleBackendFiles(w http.ResponseWriter, r *http.Request, b Backend) {
	rows, err := store.ListBackendFiles(b.Name)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	files := make([]backendFileView, 0, len(rows))
	var totalBytes int64
	for _, f := range rows {
		if f.Status != "completed" {
			continue
		}
		totalBytes += f.Size
		files = append(files, backendFileView{
			ID: f.ID, Name: f.Name, Path: displayName(f), Size: f.Size,
			ContentType: f.ContentType, Backend: f.Backend, Bucket: f.Bucket,
			CreatedAt: f.CreatedAt, Status: f.Status, Starred: f.Starred})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].CreatedAt > files[j].CreatedAt })
	writeJSON(w, http.StatusOK, map[string]any{
		"backend": b.Name, "files": files,
		"total_files": len(files), "total_bytes": totalBytes})
}

// handleBackendCheck probes a backend and, for a disk node that
// answers, syncs the detected capacity into the stored row.
func handleBackendCheck(w http.ResponseWriter, r *http.Request, b Backend) {
	if backendKind(b.Name) == "disk" {
		h, ok := probeDiskBackend(b)
		if !ok {
			writeJSON(w, http.StatusOK, map[string]any{
				"reachable": false, "error": "no answer from " + b.Endpoint + "/health"})
			return
		}
		detected := probeDiskCapacity(h)
		changed := false
		if detected > 0 && detected != b.CapacityBytes {
			all, err := store.ListBackends()
			if err == nil {
				for i := range all {
					if all[i].Name == b.Name {
						all[i].CapacityBytes = detected
					}
				}
				if err := saveBackendList(all); err == nil {
					changed = true
					b.CapacityBytes = detected
					recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "backend-check", Backend: b.Name, Result: "ok",
						Detail: fmt.Sprintf(`{"capacity_bytes":%d}`, detected)})
				}
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"reachable": true, "capacity_bytes": detected,
			"capacity_synced": changed, "version": h.Version,
			"hostname": h.Hostname, "disk_total_bytes": h.DiskTotalBytes,
			"disk_available_bytes": h.DiskAvailBytes})
		return
	}
	ak, sk := backendCreds(b.Name)
	if err := probeS3Backend(b, ak, sk); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"reachable": false, "error": err.Error()})
		return
	}
	// Reachable: recompute used space from a bucket listing, so the
	// check doubles as a used-space refresh for S3 backends.
	used, count, truncated, lerr := s3ListStats(b.Endpoint, b.Bucket, b.Region, ak, sk)
	if lerr != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"reachable": true, "error": "used-space listing failed: " + lerr.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"reachable": true, "used_bytes": used, "object_count": count,
		"truncated": truncated})
}

// handleBackendDelete deletes a backend. Three ways, chosen by the
// request body (all three refuse while a migration runs):
//   - no body: plain delete; 409 with the file counts when the
//     backend still holds files.
//   - {"migrate": {"mode": "auto"|"fixed", "destination": "..."}}:
//     migrate every file elsewhere first (a background job; 202
//     with the job id), then delete — only after the migration's
//     reconcile passes.
//   - {"force": true}: force-delete — discard the backend row, its
//     stored credentials and ALL file rows referencing it (live,
//     trash and intents), audited with the counts. Remote objects
//     are NOT deleted; the response says so and shows the node
//     cleanup command for disk backends. There is no "delete the
//     files too" path: force-delete discards FreePool's records of
//     the files, it never wipes the remote objects.
func handleBackendDelete(w http.ResponseWriter, r *http.Request, b Backend) {
	if !requireNotFrozen(w) {
		return
	}
	// A backend pinned as the WebDAV upload target cannot go away
	// silently: the user must move the pin in Settings first.
	if st := getSettings(); st.DavBackend == b.Name {
		writeErr(w, http.StatusConflict, "backend is pinned as the WebDAV upload target; change the WebDAV backend in Settings first")
		return
	}
	data, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad json")
		return
	}
	force := false
	if v, ok := data["force"].(bool); ok {
		force = v
	}
	var migrate map[string]any
	if m, ok := data["migrate"].(map[string]any); ok {
		migrate = m
	}
	live, trash, intents, err := store.BackendFileCounts(b.Name)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	total := live + trash + intents
	if migrate != nil {
		mode := strings.ToLower(strings.TrimSpace(strField(migrate, "mode")))
		dest := strings.TrimSpace(strField(migrate, "destination"))
		job, jerr := startMigration(b.Name, mode, dest, true)
		if jerr != nil {
			writeErr(w, jerr.status, jerr.msg)
			return
		}
		snap := job.snapshot()
		writeJSON(w, http.StatusAccepted, map[string]any{
			"job_id": snap.ID, "state": snap.State, "source": b.Name,
			"note": "Files migrate first; the backend is deleted only after the migration reconcile passes."})
		return
	}
	if total == 0 {
		if err := deleteBackendInternalReq(r, restEndpoint(r), b.Name); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, deleteResponse(b, 0, 0, 0, false))
		return
	}
	if !force {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":      "backend still holds files",
			"file_count": total, "live_files": live,
			"trash_files": trash, "intents": intents})
		return
	}
	// Force-delete: discard the records, keep the remote objects.
	dLive, dTrash, dIntents, err := store.DiscardBackendFiles(b.Name)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := store.DeleteBackend(b.Name); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	deleteBackendCreds(b.Name)
	recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "backend-force-delete", Backend: b.Name, Result: "ok",
		Detail: fmt.Sprintf(`{"live":%d,"trash":%d,"intents":%d}`, dLive, dTrash, dIntents)})
	writeJSON(w, http.StatusOK, deleteResponse(b, dLive, dTrash, dIntents, true))
}

// deleteResponse builds the delete response body. For disk backends
// it carries the node cleanup command and the explicit warning that
// the remote objects are still on the node.
func deleteResponse(b Backend, live, trash, intents int, forced bool) map[string]any {
	out := map[string]any{
		"ok": true, "deleted": true, "backend": b.Name,
		"discarded": map[string]int{"live": live, "trash": trash, "intents": intents},
	}
	if backendKind(b.Name) == "disk" {
		out["cleanup_command"] = nodeCleanupCommand()
		out["note"] = "FreePool's records are gone; the objects are still on the node's disk until you clean them there. Remove the container with the cleanup command above, then delete /srv/pool on the node if you want the bytes back."
	} else {
		out["note"] = "FreePool's records are gone; the objects stay in the bucket until you delete them there."
	}
	if forced {
		out["forced"] = true
	}
	return out
}
