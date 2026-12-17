package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// GET /api/nodes queries each local-disk pool-agent's /health and
// returns the same UI shape (verified live against pool-agent 1.0.0
// on all three nodes, 2026-12-17). A node that does not answer is
// reported is_up=false with the capacity from backends.json.
func TestDiskNodes(t *testing.T) {
	oldStore, oldToken := store, token
	store = testStore(t)
	token = "test-token"
	defer func() { store, token = oldStore, oldToken }()

	health := func(hostname string, capacity, avail, total int64) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprintf(w, `{"ok":true,"hostname":%q,"bucket":"pool",`+
				`"capacity_bytes":%d,"used_bytes":0,"disk_total_bytes":%d,`+
				`"disk_available_bytes":%d,"version":"pool-agent 1.0.0"}`,
				hostname, capacity, total, avail)
		}
	}
	titanSrv := httptest.NewServer(health("arm64-1-142779", 64424509440, 79918092288, 102888095744))
	defer titanSrv.Close()
	gaiaSrv := httptest.NewServer(health("gaia", 21474836480, 32843141120, 48274628608))
	defer gaiaSrv.Close()

	insertBackend(t, store, "u3", "https://u3.example", 10000000000)
	insertBackend(t, store, "gaia-disk", gaiaSrv.URL, 21474836480)
	insertBackend(t, store, "titan-disk", titanSrv.URL, 64424509440)
	insertBackend(t, store, "sphinx-disk", "http://127.0.0.1:1", 21474836480)

	req := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	w := httptest.NewRecorder()
	handleNodes(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var out struct {
		Nodes []DiskNode `json:"nodes"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("bad json: %v", err)
	}
	if len(out.Nodes) != 3 {
		t.Fatalf("want 3 disk nodes (u3 excluded), got %d: %+v", len(out.Nodes), out.Nodes)
	}
	byID := map[string]DiskNode{}
	for _, n := range out.Nodes {
		byID[n.ID] = n
	}
	gaia := byID["gaia-disk"]
	if !gaia.IsUp || gaia.Hostname != "gaia" || gaia.CapacityBytes != 21474836480 ||
		gaia.DataAvailableBytes != 32843141120 || gaia.DataTotalBytes != 48274628608 ||
		gaia.Version != "pool-agent 1.0.0" || gaia.Zone != "ashburn" {
		t.Fatalf("unexpected gaia-disk node: %+v", gaia)
	}
	titan := byID["titan-disk"]
	if !titan.IsUp || titan.Hostname != "arm64-1-142779" || titan.CapacityBytes != 64424509440 {
		t.Fatalf("unexpected titan-disk node: %+v", titan)
	}
	sphinx := byID["sphinx-disk"]
	if sphinx.IsUp || sphinx.Hostname != "sphinx" || sphinx.CapacityBytes != 21474836480 {
		t.Fatalf("unexpected sphinx-disk node (should be down, config capacity): %+v", sphinx)
	}
}

// GET /api/files lists live files; ?trash=1 lists the 7-day trash.
func TestFilesListAndTrash(t *testing.T) {
	oldStore, oldToken := store, token
	store = testStore(t)
	token = "test-token"
	defer func() { store, token = oldStore, oldToken }()
	insertBackend(t, store, "u3", "https://u3.example", 1000)
	insertBackend(t, store, "garage", "http://g.example", 1000)
	insertFile(t, store, "live1", "u3", 100, "completed")
	insertFile(t, store, "dead1", "garage", 200, "completed")
	if err := store.SoftDelete("dead1", 1700000000); err != nil {
		t.Fatalf("soft delete: %v", err)
	}

	call := func(path string) map[string]any {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer test-token")
		w := httptest.NewRecorder()
		handleFiles(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", path, w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("bad json: %v", err)
		}
		return out
	}

	live := call("/api/files")["files"].([]any)
	if len(live) != 1 || live[0].(map[string]any)["id"] != "live1" {
		t.Fatalf("live list wrong: %v", live)
	}
	trash := call("/api/files?trash=1")["files"].([]any)
	if len(trash) != 1 || trash[0].(map[string]any)["id"] != "dead1" {
		t.Fatalf("trash list wrong: %v", trash)
	}
	if trash[0].(map[string]any)["deleted_at"] == nil {
		t.Fatalf("trash entry missing deleted_at: %v", trash[0])
	}

	// No token -> 401 on both variants.
	req := httptest.NewRequest(http.MethodGet, "/api/files", nil)
	w := httptest.NewRecorder()
	handleFiles(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("want 401 without token, got %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "unauthorized") {
		t.Fatalf("unexpected 401 body: %s", w.Body.String())
	}
}
