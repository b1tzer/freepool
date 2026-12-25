package main

// Tests for v0.8.0 backend/device management (backends.go).

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestValidateBackendName(t *testing.T) {
	cases := []struct {
		name, kind string
		ok         bool
	}{
		{"gaia-disk", "disk", true},
		{"a-disk", "disk", true},
		{"x", "s3", true},
		{"u3", "s3", true},
		{"my-store-2", "s3", true},
		{"gaia", "disk", false},       // disk must end -disk
		{"u3-disk", "s3", false},      // s3 must not end -disk
		{"-disk", "disk", false},      // nothing before the suffix
		{"Gaia-disk", "disk", false},  // uppercase
		{"gaia_disk", "disk", false},  // underscore
		{"gaia disk", "disk", false},  // space
		{"-gaia-disk", "disk", false}, // leading dash
		{"gaia-disk-", "disk", false}, // trailing dash
		{"", "s3", false},
		{strings.Repeat("a", 65), "s3", false}, // > 64 chars
		{strings.Repeat("a", 64), "s3", true},
	}
	for _, c := range cases {
		err := validateBackendName(c.name, c.kind)
		if c.ok && err != nil {
			t.Errorf("validateBackendName(%q, %q) = %v, want ok", c.name, c.kind, err)
		}
		if !c.ok && err == nil {
			t.Errorf("validateBackendName(%q, %q) = nil, want error", c.name, c.kind)
		}
	}
}

func TestNormalizeEndpoint(t *testing.T) {
	cases := []struct {
		raw, kind, want string
		ok              bool
	}{
		{"100.112.17.123", "disk", "http://100.112.17.123:3900", true},
		{"100.112.17.123:3900", "disk", "http://100.112.17.123:3900", true},
		{"http://100.112.17.123:3900", "disk", "http://100.112.17.123:3900", true},
		{"https://example.com", "s3", "https://example.com", true},
		{"example.com", "s3", "http://example.com", true},
		{"example.com/", "s3", "http://example.com", true},
		{"http://a:1/b", "disk", "", false},   // path not allowed
		{"ftp://a", "s3", "", false},          // bad scheme
		{"http://user@a", "s3", "", false},    // userinfo
		{"", "disk", "", false},               // empty
		{"http://a/b?x=1", "s3", "", false},   // query
	}
	for _, c := range cases {
		got, err := normalizeEndpoint(c.raw, c.kind)
		if c.ok && (err != nil || got != c.want) {
			t.Errorf("normalizeEndpoint(%q, %q) = %q, %v, want %q", c.raw, c.kind, got, err, c.want)
		}
		if !c.ok && err == nil {
			t.Errorf("normalizeEndpoint(%q, %q) = %q, want error", c.raw, c.kind, got)
		}
	}
}

func TestDockerRunCommand(t *testing.T) {
	b := Backend{Name: "node-disk", Endpoint: "http://100.1.2.3:3900",
		PublicEndpoint: "http://100.1.2.3:3900", Bucket: "pool", Region: "pool",
		CapacityBytes: 21474836480}
	cmd := dockerRunCommand(b, "AK123", "SK456")
	for _, want := range []string{
		"docker run -d --name pool-agent --restart unless-stopped",
		"-p 3900:3900",
		"-e POOL_ADDR=:3900", "-e POOL_DIR=/data", "-e POOL_BUCKET=pool",
		"-e POOL_ACCESS_KEY=AK123", "-e POOL_SECRET_KEY=SK456",
		"-e POOL_CAPACITY_BYTES=21474836480",
		"-v /srv/pool:/data",
		"ghcr.io/b1tzer/pool-agent:0.4.1",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("docker command missing %q:\n%s", want, cmd)
		}
	}
	// Capacity 0 omits POOL_CAPACITY_BYTES (pool-agent uses the
	// whole disk) — the check endpoint syncs it later.
	b.CapacityBytes = 0
	if strings.Contains(dockerRunCommand(b, "AK", "SK"), "POOL_CAPACITY_BYTES") {
		t.Errorf("capacity 0 must omit POOL_CAPACITY_BYTES")
	}
}

func TestRandomKey(t *testing.T) {
	for _, n := range []int{20, 40} {
		k, err := randomKey(n)
		if err != nil || len(k) != n {
			t.Fatalf("randomKey(%d) = %q, %v", n, k, err)
		}
		for _, c := range k {
			if !strings.ContainsRune(keyAlphabet, c) {
				t.Fatalf("randomKey(%d) has non-alphanumeric char %q", n, c)
			}
		}
	}
	k1, _ := randomKey(20)
	k2, _ := randomKey(20)
	if k1 == k2 {
		t.Fatalf("randomKey returned the same value twice")
	}
}

func TestBackendCredsSettingsFirst(t *testing.T) {
	testSecretKey(t)
	s := testStore(t)
	old := store
	store = s
	t.Cleanup(func() { store = old })
	// Stored credentials win over env vars.
	if err := saveBackendCreds("node-disk", "STORED-AK", "STORED-SK"); err != nil {
		t.Fatalf("saveBackendCreds: %v", err)
	}
	t.Setenv("FREEPOOL_NODE_DISK_KEY", "ENV-AK")
	t.Setenv("FREEPOOL_NODE_DISK_SECRET", "ENV-SK")
	if ak, sk := backendCreds("node-disk"); ak != "STORED-AK" || sk != "STORED-SK" {
		t.Fatalf("backendCreds = %q/%q, want stored pair", ak, sk)
	}
	// No stored credentials -> env fallback.
	if ak, sk := backendCreds("other-disk"); ak != "" || sk != "" {
		t.Fatalf("backendCreds(other-disk) = %q/%q, want empty", ak, sk)
	}
	t.Setenv("FREEPOOL_OTHER_DISK_KEY", "ENV2-AK")
	t.Setenv("FREEPOOL_OTHER_DISK_SECRET", "ENV2-SK")
	if ak, sk := backendCreds("other-disk"); ak != "ENV2-AK" || sk != "ENV2-SK" {
		t.Fatalf("backendCreds(other-disk) = %q/%q, want env pair", ak, sk)
	}
	// Clearing removes the stored pair; env takes over again.
	deleteBackendCreds("node-disk")
	if ak, _ := backendCreds("node-disk"); ak != "ENV-AK" {
		t.Fatalf("after deleteBackendCreds, backendCreds = %q, want ENV-AK", ak)
	}
}

// --- HTTP handler tests (auth via the Bearer token) ---

func testTokenAuth(t *testing.T) {
	t.Helper()
	old := token
	token = "test-token"
	t.Cleanup(func() { token = old })
}

func doAPI(t *testing.T, h http.HandlerFunc, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr *strings.Reader
	if body == "" {
		rdr = strings.NewReader("")
	} else {
		rdr = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, rdr)
	req.Header.Set("Authorization", "Bearer test-token")
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func TestBackendAddDiskAndCheck(t *testing.T) {
	testSecretKey(t)
	testTokenAuth(t)
	s := testStore(t)
	old := store
	store = s
	t.Cleanup(func() { store = old })
	// A fake pool-agent answering /health with no quota and a 20 GiB disk.
	health := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"ok":true,"hostname":"node1","bucket":"pool","capacity_bytes":0,"used_bytes":0,"disk_total_bytes":21474836480,"disk_available_bytes":20000000000,"version":"1.1.0"}`)
	}))
	defer health.Close()
	rec := doAPI(t, handleBackends, "POST", "/api/backends",
		`{"kind":"disk","name":"node-disk","endpoint":`+fmt.Sprintf("%q", health.URL)+`}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("add disk: %d %s", rec.Code, rec.Body.String())
	}
	var added struct {
		Backend       Backend `json:"backend"`
		DockerCommand string  `json:"docker_command"`
		Reachable     bool    `json:"reachable"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &added); err != nil {
		t.Fatalf("decode add response: %v", err)
	}
	if added.Backend.Bucket != "pool" || added.Backend.Region != "pool" {
		t.Fatalf("disk backend bucket/region = %q/%q, want pool/pool", added.Backend.Bucket, added.Backend.Region)
	}
	if added.Backend.CapacityBytes != 21474836480 {
		t.Fatalf("capacity auto-detected = %d, want 21474836480 (disk total)", added.Backend.CapacityBytes)
	}
	if !added.Reachable || !strings.Contains(added.DockerCommand, "ghcr.io/b1tzer/pool-agent:0.4.1") {
		t.Fatalf("add response: reachable=%v command=%q", added.Reachable, added.DockerCommand)
	}
	// Duplicate name -> 409.
	rec = doAPI(t, handleBackends, "POST", "/api/backends",
		`{"kind":"disk","name":"node-disk","endpoint":"http://127.0.0.1:3900"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate add: %d, want 409", rec.Code)
	}
	// Check endpoint: reachable, capacity synced.
	rec = doAPI(t, handleBackendByName, "POST", "/api/backends/node-disk/check", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("check: %d %s", rec.Code, rec.Body.String())
	}
	var checked map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &checked)
	if checked["reachable"] != true || checked["version"] != "1.1.0" {
		t.Fatalf("check response: %v", checked)
	}
	// docker-command re-renders from the stored credentials.
	rec = doAPI(t, handleBackendByName, "GET", "/api/backends/node-disk/docker-command", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "POOL_ACCESS_KEY=") {
		t.Fatalf("docker-command: %d %s", rec.Code, rec.Body.String())
	}
}

func TestBackendAddS3RejectsDeadEndpoint(t *testing.T) {
	testSecretKey(t)
	testTokenAuth(t)
	s := testStore(t)
	old := store
	store = s
	t.Cleanup(func() { store = old })
	// Nothing listens on this port: the S3 probe must fail BEFORE
	// saving, so no dead backend is created.
	rec := doAPI(t, handleBackends, "POST", "/api/backends",
		`{"kind":"s3","name":"dead-s3","endpoint":"http://127.0.0.1:9","bucket":"test-bucket","region":"auto","access_key":"ak","secret":"sk","capacity_bytes":1000}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("dead S3 add: %d, want 502", rec.Code)
	}
	if _, err := store.BackendByName("dead-s3"); err == nil {
		t.Fatalf("dead backend was saved")
	}
	// S3 without a capacity is refused.
	rec = doAPI(t, handleBackends, "POST", "/api/backends",
		`{"kind":"s3","name":"nocap","endpoint":"http://127.0.0.1:9","bucket":"test-bucket","access_key":"ak","secret":"sk"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("S3 without capacity: %d, want 400", rec.Code)
	}
}

func TestBackendDeleteForceAndCounts(t *testing.T) {
	testSecretKey(t)
	testTokenAuth(t)
	s := testStore(t)
	old := store
	store = s
	t.Cleanup(func() { store = old })
	saveBackends(t, s,
		Backend{Name: "gone-disk", Endpoint: "http://127.0.0.1:3900", Bucket: "pool", Region: "pool", CapacityBytes: 10000},
		Backend{Name: "keep-s3", Endpoint: "http://127.0.0.1:9", Bucket: "b", Region: "auto", CapacityBytes: 10000})
	now := int64(1790000000)
	_ = s.CreateFile(newFile("d-f1", "gone-disk", 100, "completed", now, nil))
	_ = s.CreateFile(newFile("d-f2", "gone-disk", 50, "completed", now, nil))
	_ = s.SoftDelete("d-f2", now)
	_ = s.CreateFile(newFile("d-f3", "gone-disk", 25, "initiated", now, ptrInt64(now+900)))
	_ = s.CreateFile(newFile("d-f4", "keep-s3", 70, "completed", now, nil))
	// Plain delete of a non-empty backend -> 409 with the counts.
	rec := doAPI(t, handleBackendByName, "DELETE", "/api/backends/gone-disk", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("plain delete: %d, want 409", rec.Code)
	}
	var refused map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &refused)
	if refused["live_files"] != float64(1) || refused["trash_files"] != float64(1) || refused["intents"] != float64(1) {
		t.Fatalf("409 counts: %v", refused)
	}
	// Force-delete: rows gone, backend gone, other backend intact.
	rec = doAPI(t, handleBackendByName, "DELETE", "/api/backends/gone-disk", `{"force":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("force delete: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "docker stop pool-agent") {
		t.Fatalf("force-delete response must carry the node cleanup command: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "still on the node's disk") {
		t.Fatalf("force-delete response must warn the objects stay on the node: %s", rec.Body.String())
	}
	for _, id := range []string{"d-f1", "d-f2", "d-f3"} {
		if _, err := s.GetFile(id); err == nil {
			t.Fatalf("discarded file %s still present", id)
		}
	}
	if _, err := s.BackendByName("gone-disk"); err == nil {
		t.Fatalf("backend row still present after force-delete")
	}
	if f, err := s.GetFile("d-f4"); err != nil || f.Backend != "keep-s3" {
		t.Fatalf("other backend's file must survive: %+v %v", f, err)
	}
	entries, err := s.ListAudit(10, AuditFilter{Action: "backend-force-delete"})
	if err != nil || len(entries) != 1 || entries[0].Backend != "gone-disk" {
		t.Fatalf("force-delete audit: %+v err %v", entries, err)
	}
	if !strings.Contains(entries[0].Detail, `"live":1`) || !strings.Contains(entries[0].Detail, `"trash":1`) {
		t.Fatalf("force-delete audit detail must record the counts: %q", entries[0].Detail)
	}
}

func TestS3CapacityPreset(t *testing.T) {
	GiB := int64(1024 * 1024 * 1024)
	cases := []struct {
		endpoint string
		bytes    int64
		provider string
		ok       bool
	}{
		{"https://6a47dc6235bf637749feae97c3f1af95.r2.cloudflarestorage.com", 10 * GiB, "r2", true},
		{"https://r2.cloudflarestorage.com", 10 * GiB, "r2", true},
		{"https://u3.altare.global", 10 * GiB, "u3", true},
		{"https://u3-asia.altare.global", 10 * GiB, "u3", true},
		{"https://idguhhg4ckvg.compat.objectstorage.us-ashburn-1.oraclecloud.com", 20 * GiB, "oracle", true},
		{"https://example.compat.objectstorage.eu-frankfurt-1.oraclecloud.com", 20 * GiB, "oracle", true},
		{"https://s3.us-east-1.amazonaws.com", 0, "", false},
		{"https://minio.example.com", 0, "", false},
		{"not a url", 0, "", false},
		{"", 0, "", false},
	}
	for _, c := range cases {
		b, p, ok := s3CapacityPreset(c.endpoint)
		if b != c.bytes || p != c.provider || ok != c.ok {
			t.Fatalf("preset(%q) = (%d, %q, %v), want (%d, %q, %v)", c.endpoint, b, p, ok, c.bytes, c.provider, c.ok)
		}
	}
}

func TestBackendTestEndpoint(t *testing.T) {
	testSecretKey(t)
	testTokenAuth(t)
	s := testStore(t)
	old := store
	store = s
	t.Cleanup(func() { store = old })
	// Fake S3 with two objects (9 + 7 bytes).
	fake, srv := newFakeS3(t)
	fake.objects["a.txt"] = []byte("123456789")
	fake.objects["b.bin"] = []byte("1234567")
	body := fmt.Sprintf(`{"endpoint":%q,"bucket":"test-bucket","region":"auto","access_key":"ak","secret":"sk"}`, srv.URL)
	rec := doAPI(t, handleBackendTest, "POST", "/api/backends/test", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("test: got %d: %s", rec.Code, rec.Body.String())
	}
	var d map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatalf("test JSON: %v", err)
	}
	if d["reachable"] != true || d["used_bytes"] != float64(16) || d["object_count"] != float64(2) {
		t.Fatalf("test result wrong: %v", d)
	}
	if _, ok := d["capacity_preset_bytes"]; ok {
		t.Fatalf("127.0.0.1 must not match a capacity preset: %v", d)
	}
	if d["truncated"] != false {
		t.Fatalf("truncated must be false: %v", d)
	}
	// Nothing listens here: reachable:false with a precise error,
	// and the secret is never echoed back.
	rec = doAPI(t, handleBackendTest, "POST", "/api/backends/test",
		`{"endpoint":"http://127.0.0.1:9","bucket":"test-bucket","region":"auto","access_key":"ak","secret":"s3cr3t-value"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("dead endpoint: got %d, want 200 with reachable:false", rec.Code)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatalf("dead JSON: %v", err)
	}
	if d["reachable"] != false || d["error"] == nil || d["error"] == "" {
		t.Fatalf("dead endpoint must report reachable:false with an error: %v", d)
	}
	if strings.Contains(rec.Body.String(), "s3cr3t-value") {
		t.Fatal("test response must never echo the secret")
	}
	// Missing secret is a 400.
	rec = doAPI(t, handleBackendTest, "POST", "/api/backends/test",
		fmt.Sprintf(`{"endpoint":%q,"bucket":"test-bucket","access_key":"ak"}`, srv.URL))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing secret: got %d, want 400", rec.Code)
	}
}

func TestBackendFilesEndpoint(t *testing.T) {
	testSecretKey(t)
	testTokenAuth(t)
	s := testStore(t)
	old := store
	store = s
	t.Cleanup(func() { store = old })
	saveBackends(t, s,
		Backend{Name: "alpha", Endpoint: "http://127.0.0.1:9", Bucket: "b", Region: "auto", CapacityBytes: 10000},
		Backend{Name: "beta", Endpoint: "http://127.0.0.1:9", Bucket: "b", Region: "auto", CapacityBytes: 10000})
	now := int64(1790000000)
	_ = s.CreateFile(newFile("f-a1", "alpha", 100, "completed", now, nil))
	_ = s.CreateFile(newFile("f-a2", "alpha", 50, "completed", now+10, nil))
	_ = s.CreateFile(newFile("f-a3", "alpha", 25, "initiated", now, ptrInt64(now+900)))
	_ = s.CreateFile(newFile("f-b1", "beta", 70, "completed", now, nil))
	rec := doAPI(t, handleBackendByName, "GET", "/api/backends/alpha/files", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("files: got %d: %s", rec.Code, rec.Body.String())
	}
	var d struct {
		Backend    string `json:"backend"`
		Files      []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			Path string `json:"path"`
			Size int64  `json:"size"`
		} `json:"files"`
		TotalFiles int   `json:"total_files"`
		TotalBytes int64 `json:"total_bytes"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatalf("files JSON: %v", err)
	}
	if d.Backend != "alpha" || d.TotalFiles != 2 || d.TotalBytes != 150 {
		t.Fatalf("files summary wrong: %+v", d)
	}
	if len(d.Files) != 2 || d.Files[0].ID != "f-a2" || d.Files[1].ID != "f-a1" {
		t.Fatalf("files must be alpha's completed files, newest first: %+v", d.Files)
	}
	if d.Files[0].Path != "f-a2" && !strings.Contains(d.Files[0].Path, "f-a2") {
		t.Fatalf("file path wrong: %q", d.Files[0].Path)
	}
	// Unknown backend is a 404.
	rec = doAPI(t, handleBackendByName, "GET", "/api/backends/nope/files", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown backend files: got %d, want 404", rec.Code)
	}
}

func TestUploadIntentBackendParam(t *testing.T) {
	testSecretKey(t)
	testTokenAuth(t)
	s := testStore(t)
	old := store
	store = s
	t.Cleanup(func() { store = old })
	fake, srv := newFakeS3(t)
	_ = fake
	saveBackends(t, s,
		Backend{Name: "alpha", Endpoint: srv.URL, Bucket: "b", Region: "auto", CapacityBytes: 100 << 20},
		Backend{Name: "beta", Endpoint: srv.URL, Bucket: "b", Region: "auto", CapacityBytes: 100 << 20},
		Backend{Name: "tiny", Endpoint: srv.URL, Bucket: "b", Region: "auto", CapacityBytes: 5})
	t.Setenv("FREEPOOL_ALPHA_KEY", "ak")
	t.Setenv("FREEPOOL_ALPHA_SECRET", "sk")
	t.Setenv("FREEPOOL_BETA_KEY", "ak")
	t.Setenv("FREEPOOL_BETA_SECRET", "sk")
	t.Setenv("FREEPOOL_TINY_KEY", "ak")
	t.Setenv("FREEPOOL_TINY_SECRET", "sk")
	// Pinned to beta: the intent lands there, not on best-fit alpha.
	intent, ierr := createUploadIntent(uploadIntentRequest{
		Name: "pinned.txt", Size: 10, ContentType: "text/plain", BackendName: "beta",
	})
	if ierr != nil {
		t.Fatalf("pinned intent: %v", ierr)
	}
	if intent.Backend != "beta" {
		t.Fatalf("pinned intent backend %q, want beta", intent.Backend)
	}
	// Unknown backend errors.
	if _, ierr := createUploadIntent(uploadIntentRequest{
		Name: "x.txt", Size: 10, ContentType: "text/plain", BackendName: "nope",
	}); ierr == nil {
		t.Fatal("unknown backend must error")
	}
	// Backend with no room is a 507.
	if _, ierr := createUploadIntent(uploadIntentRequest{
		Name: "x.txt", Size: 1000, ContentType: "text/plain", BackendName: "tiny",
	}); ierr == nil || ierr.status != 507 {
		t.Fatalf("no-room backend must be 507, got %+v", ierr)
	}
	// No backend param: best-fit placement is unchanged.
	intent, ierr = createUploadIntent(uploadIntentRequest{
		Name: "free.txt", Size: 10, ContentType: "text/plain",
	})
	if ierr != nil {
		t.Fatalf("unpinned intent: %v", ierr)
	}
	if intent.Backend != "alpha" && intent.Backend != "beta" {
		t.Fatalf("unpinned intent backend %q, want alpha or beta", intent.Backend)
	}
}

func TestUploadRelayEndpoint(t *testing.T) {
	testSecretKey(t)
	testTokenAuth(t)
	s := testStore(t)
	old := store
	store = s
	t.Cleanup(func() { store = old })
	fake, srv := newFakeS3(t)
	saveBackends(t, s,
		Backend{Name: "alpha", Endpoint: srv.URL, Bucket: "b", Region: "auto", CapacityBytes: 100 << 20},
		Backend{Name: "beta", Endpoint: srv.URL, Bucket: "b", Region: "auto", CapacityBytes: 100 << 20},
		Backend{Name: "tiny", Endpoint: srv.URL, Bucket: "b", Region: "auto", CapacityBytes: 5})
	t.Setenv("FREEPOOL_ALPHA_KEY", "ak")
	t.Setenv("FREEPOOL_ALPHA_SECRET", "sk")
	t.Setenv("FREEPOOL_BETA_KEY", "ak")
	t.Setenv("FREEPOOL_BETA_SECRET", "sk")
	t.Setenv("FREEPOOL_TINY_KEY", "ak")
	t.Setenv("FREEPOOL_TINY_SECRET", "sk")

	// doAPI sends the test Bearer token; the relay reads the file
	// bytes from the request body (Content-Type defaults to
	// application/octet-stream when absent).
	relay := func(backend, name, body string) *httptest.ResponseRecorder {
		t.Helper()
		return doAPI(t, handleUploadRelay, "POST", "/api/upload-relay?backend="+backend+"&name="+url.QueryEscape(name), body)
	}

	// Pinned relay upload lands on alpha, bytes intact, completed.
	payload := "hello relay world"
	rec := relay("alpha", "relay.txt", payload)
	if rec.Code != http.StatusOK {
		t.Fatalf("relay: got %d: %s", rec.Code, rec.Body.String())
	}
	var d struct {
		FileID  string `json:"file_id"`
		Backend string `json:"backend"`
		Name    string `json:"name"`
		Size    int64  `json:"size"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatalf("relay JSON: %v", err)
	}
	if d.Backend != "alpha" || d.Name != "relay.txt" || d.Size != int64(len(payload)) {
		t.Fatalf("relay result wrong: %+v", d)
	}
	f, err := s.GetFile(d.FileID)
	if err != nil || f.Status != "completed" || f.Backend != "alpha" {
		t.Fatalf("relay file must be completed on alpha: %+v %v", f, err)
	}
	if got := string(fake.objects[d.FileID]); got != payload {
		t.Fatalf("relay bytes on backend wrong: %q, want %q", got, payload)
	}
	// A second relay to beta lands on beta (pin is per-request).
	rec = relay("beta", "relay2.txt", "second")
	if rec.Code != http.StatusOK {
		t.Fatalf("relay to beta: got %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil || d.Backend != "beta" {
		t.Fatalf("relay to beta must land on beta: %v %+v", err, d)
	}
	// Unknown backend is a 500 (intent creation fails).
	if rec := relay("nope", "x.txt", "x"); rec.Code != http.StatusInternalServerError {
		t.Fatalf("relay unknown backend: got %d, want 500", rec.Code)
	}
	// Backend with no room is a 507.
	if rec := relay("tiny", "x.txt", strings.Repeat("x", 1000)); rec.Code != 507 {
		t.Fatalf("relay no-room backend: got %d, want 507", rec.Code)
	}
	// Missing backend is a 400.
	if rec := relay("", "x.txt", "x"); rec.Code != http.StatusBadRequest {
		t.Fatalf("relay missing backend: got %d, want 400", rec.Code)
	}
	// Empty body is a 411 (Content-Length required).
	if rec := relay("alpha", "x.txt", ""); rec.Code != http.StatusLengthRequired {
		t.Fatalf("relay empty body: got %d, want 411", rec.Code)
	}
	// Bad name is a 400.
	if rec := relay("alpha", "a/b.txt", "x"); rec.Code != http.StatusBadRequest {
		t.Fatalf("relay bad name: got %d, want 400", rec.Code)
	}
	// No auth is a 401.
	req := httptest.NewRequest("POST", "/api/upload-relay?backend=alpha&name=x.txt", strings.NewReader("x"))
	rec2 := httptest.NewRecorder()
	handleUploadRelay(rec2, req)
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("relay unauthenticated: got %d, want 401", rec2.Code)
	}
}

func TestFileRenameEndpoint(t *testing.T) {
	testSecretKey(t)
	testTokenAuth(t)
	s := testStore(t)
	old := store
	store = s
	t.Cleanup(func() { store = old })
	now := int64(1790000000)
	_ = s.CreateFile(newFile("r-f1", "alpha", 100, "completed", now, nil))
	_ = s.CreateFile(newFile("r-f2", "alpha", 50, "initiated", now, ptrInt64(now+900)))
	// Rename a completed file: 200, name changed, key untouched.
	rec := doAPI(t, handleFileByID, "POST", "/api/files/r-f1/rename", `{"name":"renamed.txt"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("rename: got %d: %s", rec.Code, rec.Body.String())
	}
	f, err := s.GetFile("r-f1")
	if err != nil || f.Name != "renamed.txt" || f.ObjKey != "k/r-f1" {
		t.Fatalf("rename did not apply cleanly: %+v %v", f, err)
	}
	// Bad names are 400.
	for _, bad := range []string{``, "a/b.txt", "..", "."} {
		rec = doAPI(t, handleFileByID, "POST", "/api/files/r-f1/rename", fmt.Sprintf(`{"name":%q}`, bad))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("rename %q: got %d, want 400", bad, rec.Code)
		}
	}
	// An initiated file cannot be renamed.
	rec = doAPI(t, handleFileByID, "POST", "/api/files/r-f2/rename", `{"name":"x.txt"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("rename initiated: got %d, want 409", rec.Code)
	}
	// Unknown file is a 404.
	rec = doAPI(t, handleFileByID, "POST", "/api/files/nope/rename", `{"name":"x.txt"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("rename unknown: got %d, want 404", rec.Code)
	}
}
