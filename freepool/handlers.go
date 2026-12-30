package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// reconcileMu serializes /api/reconcile and purge-all: both walk the
// trash and purge rows, so they must never run against each other.
// Single-file purge does not take it — ClaimForPurge is atomic.
var reconcileMu sync.Mutex

// uploadMu serializes upload-intent row resolution (the live /
// pending lookup plus BeginOverwrite / CreateFile) across the
// single-PUT, multipart-start and relay paths. Without it, two
// concurrent uploads to the same path could both win a row — the
// first flipping the live row to initiated, the second seeing no
// live file and creating a fresh row — and publish two live files
// at one path. The critical section is all fast store reads plus
// one conditional write (no backend network calls), so holding it
// for a whole intent creation is cheap. It is a leaf lock: no
// other lock is held while taking it.
var uploadMu sync.Mutex

// --- helpers ---

func writeJSON(w http.ResponseWriter, code int, obj any) {
	body, _ := json.Marshal(obj)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(code)
	w.Write(body)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// auth checks the Bearer token. /api/health is public; everything else
// requires it. Request lines are never logged: they may contain
// presigned URLs, which are bearer tokens.
func authed(r *http.Request) bool {
	return token != "" && r.Header.Get("Authorization") == "Bearer "+token
}

// requireAuth accepts a Bearer token (API token or a password
// session token, see auth_password.go) OR a valid OAuth session
// cookie (see auth.go). /api/health is public and does not call it.
func requireAuth(w http.ResponseWriter, r *http.Request) bool {
	if authed(r) {
		return true
	}
	if _, ok := authedPasswordSession(r); ok {
		return true
	}
	if _, _, ok := authedSession(r); ok {
		return true
	}
	writeErr(w, http.StatusUnauthorized, "unauthorized")
	return false
}

func readBody(r *http.Request) (map[string]any, error) {
	defer r.Body.Close()
	data, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 {
		return map[string]any{}, nil
	}
	var out map[string]any
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func strField(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	return ""
}

func intField(m map[string]any, key string) int64 {
	switch v := m[key].(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}

func randomID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func encodeName(name string) string { return encodeSegment(name) }

// validateName rejects names that cannot be a logical path: empty,
// leading/trailing slash, empty segments, ".." segments, NUL. Names
// may contain "/" (a logical folder path, e.g. 照片/2026/a.jpg);
// the object key scheme is untouched.
func validateName(name string) error {
	if name == "" {
		return errors.New("name required")
	}
	if strings.ContainsRune(name, 0) {
		return errors.New("name contains NUL")
	}
	if strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") {
		return errors.New("name must not start or end with /")
	}
	if strings.Contains(name, "//") {
		return errors.New("name contains //")
	}
	for _, seg := range strings.Split(name, "/") {
		if seg == ".." {
			return errors.New("name contains ..")
		}
	}
	return nil
}

// normalizePrefix turns a ?prefix= query value into the canonical
// folder prefix: no leading slash, trailing slash when non-empty.
// "" means the root.
func normalizePrefix(p string) string {
	p = strings.TrimPrefix(p, "/")
	if p != "" && !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

// folderEntry is one direct subfolder of a listed folder, with
// recursive file counts (all live files in its subtree) and the
// recursive total size. The id is what the UI navigates and acts
// on; name is the display name.
type folderEntry struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Count   int    `json:"count"`
	Size    int64  `json:"size"`
	Starred bool   `json:"starred"`
}

// folderView is the data behind GET /api/files and GET /api/folders:
// the direct files and subfolders of one folder, plus the breadcrumb.
// It is built from one full load of the folder table and the file
// table (personal scale: hundreds of rows), so subtree counts are
// exact and the 200-row cap applies only to the direct file list,
// not to the aggregation.
type folderView struct {
	files      []FileRow
	folders    []folderEntry
	breadcrumb []Folder
}

// loadFolderView builds the view for folderID. trash selects the
// trash listing (deleted files) instead of the live listing
// (completed files). Files whose folder_id points at a folder that
// no longer exists ("dangling" — the folder was deleted while the
// file was in trash, or a concurrent delete interleaved) are shown
// at the root instead of hidden, so they stay visible and
// actionable; reconcile still reports them.
func loadFolderView(folderID string, trash bool) (*folderView, error) {
	allFolders, err := store.ListAllFolders()
	if err != nil {
		return nil, err
	}
	parentOf := map[string]string{}
	for _, f := range allFolders {
		parentOf[f.ID] = f.ParentID
	}
	allFiles, err := store.ListAllFiles()
	if err != nil {
		return nil, err
	}
	// Subtree stats: each file adds its size to every ancestor
	// folder (recursive counts, matching the old prefix aggregation).
	stats := map[string]*folderEntry{}
	for _, f := range allFolders {
		stats[f.ID] = &folderEntry{ID: f.ID, Name: f.Name, Starred: f.Starred}
	}
	// isLive reports whether a row belongs in this view.
	isLive := func(f FileRow) bool {
		if trash {
			return f.Status == "deleted" && f.DeletedAt != nil
		}
		return f.Status == "completed" && f.DeletedAt == nil
	}
	var direct []FileRow
	for _, f := range allFiles {
		if !isLive(f) {
			continue
		}
		fid := f.FolderID
		if fid != "" {
			if _, ok := parentOf[fid]; !ok {
				fid = "" // dangling: show at root
			}
		}
		// Add to every ancestor's stats.
		for cur := fid; cur != ""; {
			if st, ok := stats[cur]; ok {
				st.Count++
				st.Size += f.Size
			}
			cur = parentOf[cur]
		}
		if fid == folderID {
			direct = append(direct, f)
		}
	}
	// Direct subfolders of this folder, in name order.
	var subs []folderEntry
	for _, f := range allFolders {
		if f.ParentID == folderID {
			subs = append(subs, *stats[f.ID])
		}
	}
	sort.Slice(subs, func(i, j int) bool { return subs[i].Name < subs[j].Name })
	// Direct files, newest first, capped at 200 (the old ListFiles
	// cap, applied here after filtering instead of before).
	// "Newest" is the last upload time: a file overwritten today
	// sorts ahead of a file first uploaded earlier.
	sort.Slice(direct, func(i, j int) bool { return direct[i].UpdatedAt > direct[j].UpdatedAt })
	if len(direct) > 200 {
		direct = direct[:200]
	}
	if direct == nil {
		direct = []FileRow{}
	}
	if subs == nil {
		subs = []folderEntry{}
	}
	crumbs, err := folderPath(store, folderID)
	if err != nil {
		return nil, err
	}
	return &folderView{files: direct, folders: subs, breadcrumb: crumbs}, nil
}

// displayName returns a file's virtual path for audit entries and
// user-facing messages ("照片/2026/a.jpg"); if the folder chain is
// broken it falls back to the bare basename so auditing never fails
// a request.
func displayName(f FileRow) string {
	if p, err := virtualPath(store, f); err == nil {
		return p
	}
	return f.Name
}

// --- routes ---

func handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func handleQuota(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !requireAuth(w, r) {
		return
	}
	all, err := store.ListBackends()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	type quota struct {
		Name                   string `json:"name"`
		Bucket                 string `json:"bucket"`
		CapacityBytes          int64  `json:"capacity_bytes"`
		EffectiveCapacityBytes int64  `json:"effective_capacity_bytes"`
		UsedBytes              int64  `json:"used_bytes"`
		ReservedBytes          int64  `json:"reserved_bytes"`
		FreeBytes              int64  `json:"free_bytes"`
		EffectiveFreeBytes     int64  `json:"effective_free_bytes"`
		WriteAllowed           bool   `json:"write_allowed"`
	}
	var out []quota
	for _, b := range all {
		used, reserved, _ := store.BackendUsage(b.Name)
		effCap := effectiveCapacity(b.CapacityBytes)
		effFree := effCap - used - reserved
		out = append(out, quota{
			Name: b.Name, Bucket: b.Bucket, CapacityBytes: b.CapacityBytes,
			EffectiveCapacityBytes: effCap, UsedBytes: used, ReservedBytes: reserved,
			FreeBytes: b.CapacityBytes - used, EffectiveFreeBytes: effFree,
			WriteAllowed: effFree > 0,
		})
	}
	if out == nil {
		out = []quota{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"backends": out, "write_stop_fraction": writeStopFraction()})
}

func handleFiles(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !requireAuth(w, r) {
		return
	}
	// ?trash=1 lists soft-deleted files (7-day trash) for restore;
	// default lists live files only. Both read the metadata store,
	// never S3. ?folder_id=<id> selects one folder (default root);
	// ?prefix=<path>/ is the pre-v0.5 compat shim: it resolves the
	// path against the folder tree and serves that folder's view
	// (an unresolvable prefix returns an empty view, not an error,
	// so old links keep working).
	trash := r.URL.Query().Get("trash") == "1"
	folderID := r.URL.Query().Get("folder_id")
	if folderID == "" {
		if prefix := normalizePrefix(r.URL.Query().Get("prefix")); prefix != "" {
			fid, err := resolveFolderPath(store, prefix)
			if err == nil {
				folderID = fid
			} else {
				// Unresolvable legacy prefix: empty view.
				writeJSON(w, http.StatusOK, map[string]any{
					"files": []FileRow{}, "folders": []folderEntry{},
					"folder_id": "", "breadcrumb": []Folder{{ID: "", Name: "根目录"}},
					"prefix": prefix, "trash": trash})
				return
			}
		}
	}
	if folderID != "" {
		if _, err := store.GetFolder(folderID); err != nil {
			writeErr(w, http.StatusNotFound, "folder not found")
			return
		}
	}
	view, err := loadFolderView(folderID, trash)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"files": view.files, "folders": view.folders,
		"folder_id": folderID, "breadcrumb": view.breadcrumb,
		"prefix": "", "trash": trash})
}

// handleFolders serves GET /api/folders (list one folder's direct
// children, or ?tree=1 for the whole tree flat with paths, for the
// move picker) and POST /api/folders (create).
func handleFolders(w http.ResponseWriter, r *http.Request) {
	if !requireAuth(w, r) {
		return
	}
	if r.Method == http.MethodGet {
		if r.URL.Query().Get("tree") == "1" {
			all, err := store.ListAllFolders()
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			type treeFolder struct {
				ID       string `json:"id"`
				ParentID string `json:"parent_id"`
				Name     string `json:"name"`
				Path     string `json:"path"`
				Size     int64  `json:"size"`
				Starred  bool   `json:"starred"`
			}
			byID := map[string]Folder{}
			for _, f := range all {
				byID[f.ID] = f
			}
			// Recursive sizes: each live file adds its size to
			// every ancestor folder (same aggregation as
			// loadFolderView, one pass over the file table).
			sizes := map[string]int64{}
			if allFiles, err := store.ListAllFiles(); err == nil {
				parentOf := map[string]string{}
				for _, f := range all {
					parentOf[f.ID] = f.ParentID
				}
				for _, f := range allFiles {
					if f.Status != "completed" || f.DeletedAt != nil {
						continue
					}
					for cur := f.FolderID; cur != ""; {
						sizes[cur] += f.Size
						cur = parentOf[cur]
					}
				}
			}
			out := []treeFolder{}
			for _, f := range all {
				// Walk up to build the full path (in-memory, no
				// extra store reads).
				var segs []string
				for cur := f.ID; cur != ""; {
					parent, ok := byID[cur]
					if !ok {
						break
					}
					segs = append([]string{parent.Name}, segs...)
					cur = parent.ParentID
				}
				out = append(out, treeFolder{
					ID: f.ID, ParentID: f.ParentID, Name: f.Name,
					Path: strings.Join(segs, "/"),
					Size: sizes[f.ID], Starred: f.Starred})
			}
			writeJSON(w, http.StatusOK, map[string]any{"folders": out})
			return
		}
		parentID := r.URL.Query().Get("parent_id")
		if parentID != "" {
			if _, err := store.GetFolder(parentID); err != nil {
				writeErr(w, http.StatusNotFound, "folder not found")
				return
			}
		}
		view, err := loadFolderView(parentID, false)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"folders": view.folders, "parent_id": parentID,
			"breadcrumb": view.breadcrumb})
		return
	}
	if r.Method == http.MethodPost {
		if !requireNotFrozen(w) {
			return
		}
		data, err := readBody(r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "bad json")
			return
		}
		parentID := strings.TrimSpace(strField(data, "parent_id"))
		name := strings.TrimSpace(strField(data, "name"))
		if err := validateFolderName(name); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		if parentID != "" {
			if _, err := store.GetFolder(parentID); err != nil {
				writeErr(w, http.StatusBadRequest, "parent folder not found")
				return
			}
		}
		now := time.Now().Unix()
		f := &Folder{ID: randomID(), ParentID: parentID, Name: name,
			CreatedAt: now, UpdatedAt: now}
		if err := store.CreateFolder(f); err != nil {
			if errors.Is(err, ErrConflict) {
				writeErr(w, http.StatusConflict, "a folder with this name already exists here")
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "folder-create", FileID: f.ID,
			Name: name, Result: "ok",
			Detail: fmt.Sprintf(`{"parent_id":%q}`, parentID)})
		writeJSON(w, http.StatusCreated, map[string]any{"folder": f})
		return
	}
	writeErr(w, http.StatusNotFound, "not found")
}

// handleFolderByID serves /api/folders/<id>/rename (POST),
// /api/folders/<id>/move (POST) and /api/folders/<id> (DELETE).
func handleFolderByID(w http.ResponseWriter, r *http.Request) {
	if !requireAuth(w, r) {
		return
	}
	// Both branches below are writes (rename/move, recursive
	// delete); there is no GET on this route.
	if !requireNotFrozen(w) {
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/folders/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) != 2 || r.Method != http.MethodPost {
		if len(parts) == 1 && r.Method == http.MethodDelete {
			// Recursive delete: subtree files to trash, folder rows
			// gone. Serialized with reconcile/purge-all: all three
			// walk the trash, so they must never interleave.
			reconcileMu.Lock()
			defer reconcileMu.Unlock()
			id := parts[0]
			f, err := store.GetFolder(id)
			if err != nil {
				writeErr(w, http.StatusNotFound, "folder not found")
				return
			}
			trashed, deleted, err := deleteFolderTree(store, id, time.Now().Unix())
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "folder-delete", FileID: id,
				Name: f.Name, Result: "ok",
				Detail: fmt.Sprintf(`{"files_trashed":%d,"folders_deleted":%d}`, trashed, deleted)})
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": true, "folder_id": id,
				"files_trashed": trashed, "folders_deleted": deleted})
			return
		}
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	id, action := parts[0], parts[1]
	data, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad json")
		return
	}
	now := time.Now().Unix()
	switch action {
	case "rename":
		name := strings.TrimSpace(strField(data, "name"))
		if err := validateFolderName(name); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		f, err := store.GetFolder(id)
		if err != nil {
			writeErr(w, http.StatusNotFound, "folder not found")
			return
		}
		if err := store.RenameFolder(id, name, now); err != nil {
			if errors.Is(err, ErrConflict) {
				writeErr(w, http.StatusConflict, "a folder with this name already exists here")
				return
			}
			if errors.Is(err, ErrNotFound) {
				writeErr(w, http.StatusNotFound, "folder not found")
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "folder-rename", FileID: id,
			Name: name, Result: "ok",
			Detail: fmt.Sprintf(`{"old_name":%q}`, f.Name)})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "folder_id": id, "name": name})
	case "move":
		parentID := strings.TrimSpace(strField(data, "parent_id"))
		f, err := store.GetFolder(id)
		if err != nil {
			writeErr(w, http.StatusNotFound, "folder not found")
			return
		}
		if parentID != "" {
			if _, err := store.GetFolder(parentID); err != nil {
				writeErr(w, http.StatusBadRequest, "target folder not found")
				return
			}
			// Cycle check: the target must not be the folder
			// itself or one of its descendants.
			inside, err := isDescendantOf(store, parentID, id)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			if inside {
				writeErr(w, http.StatusConflict, "cannot move a folder into itself or its own subfolder")
				return
			}
		}
		if err := store.MoveFolder(id, parentID, now); err != nil {
			if errors.Is(err, ErrConflict) {
				writeErr(w, http.StatusConflict, "a folder with this name already exists in the target folder")
				return
			}
			if errors.Is(err, ErrWrongState) {
				writeErr(w, http.StatusConflict, "folder was moved concurrently; retry")
				return
			}
			if errors.Is(err, ErrNotFound) {
				writeErr(w, http.StatusNotFound, "folder not found")
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "folder-move", FileID: id,
			Name: f.Name, Result: "ok",
			Detail: fmt.Sprintf(`{"old_parent_id":%q,"parent_id":%q}`, f.ParentID, parentID)})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "folder_id": id, "parent_id": parentID})
	case "star":
		// POST /api/folders/<id>/star {"starred": true|false} —
		// the folder-only spelling (POST /api/files/<id>/star
		// accepts a folder id too). The body was already read
		// above, before the switch — do not re-read it.
		starred, ok := starredFromData(data)
		if !ok {
			writeErr(w, http.StatusBadRequest, "starred must be true or false")
			return
		}
		if _, err := store.GetFolder(id); err != nil {
			writeErr(w, http.StatusNotFound, "folder not found")
			return
		}
		if err := store.SetFolderStarred(id, starred); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "star", FileID: id, Result: "ok",
			Detail: fmt.Sprintf(`{"type":"folder","starred":%v}`, starred)})
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "id": id, "type": "folder", "starred": starred})
	default:
		writeErr(w, http.StatusNotFound, "not found")
	}
}

// resolveUploadTarget resolves an upload's (name, folder_id) into a
// folder id and a basename. folder_id wins when given (the name must
// then be a bare basename); otherwise a legacy name containing "/"
// is split and the intermediate folders are auto-created, so old
// clients keep working unchanged.
func resolveUploadTarget(name, folderID string) (string, string, error) {
	if folderID != "" {
		if err := validateBasename(name); err != nil {
			return "", "", err
		}
		if _, err := store.GetFolder(folderID); err != nil {
			return "", "", errors.New("folder not found")
		}
		return folderID, name, nil
	}
	segments, basename, err := splitLegacyName(name)
	if err != nil {
		return "", "", err
	}
	if len(segments) == 0 {
		return "", basename, nil
	}
	fid, err := ensureFolderPath(store, segments)
	if err != nil {
		return "", "", err
	}
	return fid, basename, nil
}

// returns the relay download URL as JSON instead of a 302.
// Browsers cannot read a 302 Location from a fetch with an
// Authorization header (and following it would carry the Bearer
// token to the backend, which the backend rejects as a second
// auth method), so the UI opens the returned URL with a plain
// navigation instead. The URL carries a short-lived download
// ticket, so the new tab needs no login header.
func handleDownloadURL(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !requireAuth(w, r) {
		return
	}
	fid := r.URL.Query().Get("id")
	f, err := store.GetFile(fid)
	if err != nil || f.Status != "completed" {
		writeErr(w, http.StatusNotFound, "file not found")
		return
	}
	ticket, err := mintRelayTicket(ticketPurposeDownload, f.ID, "", 0, TicketDownloadTTL)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"url": relayURL(r, relayDownloadPath, ticket), "expires_in": int(TicketDownloadTTL.Seconds())})
}

func handleDownload(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !requireAuth(w, r) {
		return
	}
	fid := r.URL.Query().Get("id")
	f, err := store.GetFile(fid)
	if err != nil || f.Status != "completed" {
		writeErr(w, http.StatusNotFound, "file not found")
		return
	}
	// 302 to the FreePool relay, not to the backend: the relay
	// URL carries a short-lived download ticket, so the client
	// that follows it needs no Authorization header.
	ticket, err := mintRelayTicket(ticketPurposeDownload, f.ID, "", 0, TicketDownloadTTL)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Location", relayURL(r, relayDownloadPath, ticket))
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusFound)
}

// POST /api/upload-relay?backend=<name>&name=<file>&folder_id=<id>
// (v0.10.0) Relay upload for the device file view. The browser cannot
// PUT directly to a disk backend: its endpoint is a plain-http
// Tailscale address, cross-origin from the https UI, and mixed
// content on top. Some S3 buckets (Oracle) have no CORS rule either.
// So the file bytes stream through FreePool to the pinned backend
// instead — same intent -> PUT -> complete flow as the WebDAV relay,
// same-origin for the browser. All uploads now relay through
// FreePool (batch 2); this endpoint stays as the device-view
// spelling (one POST with the bytes, auth header, no intent round
// trip), while the global Files upload goes intent -> relay PUT ->
// complete.
func handleUploadRelay(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !requireAuth(w, r) {
		return
	}
	if !requireNotFrozen(w) {
		return
	}
	backend := r.URL.Query().Get("backend")
	name := r.URL.Query().Get("name")
	folderID := r.URL.Query().Get("folder_id")
	size := r.ContentLength
	if size <= 0 {
		writeErr(w, http.StatusLengthRequired, "upload-relay requires Content-Length (no empty files, no chunked uploads)")
		return
	}
	if err := validateFileName(name); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if backend == "" {
		writeErr(w, http.StatusBadRequest, "backend required")
		return
	}
	ctype := r.Header.Get("Content-Type")
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	intent, ierr := createUploadIntent(uploadIntentRequest{
		Name: name, FolderID: folderID, Size: size, ContentType: ctype,
		BackendName: backend, ServerEndpoint: true,
		LeaseSeconds: int64(MultipartLeaseSeconds),
		R:            r, Endpoint: restEndpoint(r),
	})
	if ierr != nil {
		writeErr(w, ierr.status, ierr.msg)
		return
	}
	b, err := store.BackendByName(intent.Backend)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	ak, sk := backendCreds(b.Name)
	if ak == "" {
		writeErr(w, http.StatusBadGateway, "no credentials for "+b.Name)
		return
	}
	// Server-side PUT, signed with UNSIGNED-PAYLOAD so the body
	// streams without buffering (same as the WebDAV relay).
	code, respBody, err := signedPutStream(r.Context(), ak, sk, b.Endpoint, s3URI(b.Bucket, intent.Key), b.Region, ctype, r.Body, size)
	if err != nil {
		rollbackOverwriteIfIntact(intent)
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if code != 200 {
		rollbackOverwriteIfIntact(intent)
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("backend PUT returned %d: %s", code, strings.TrimSpace(string(respBody))))
		return
	}
	if _, ierr := completeUpload(r, restEndpoint(r), intent.FileID); ierr != nil {
		writeErr(w, ierr.status, ierr.msg)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": true, "file_id": intent.FileID, "backend": intent.Backend, "name": name, "size": size})
}

func handleUploadIntent(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !requireAuth(w, r) {
		return
	}
	if !requireNotFrozen(w) {
		return
	}
	data, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad json")
		return
	}
	ctype := strField(data, "content_type")
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	intent, ierr := createUploadIntent(uploadIntentRequest{
		Name: strField(data, "name"), FolderID: strField(data, "folder_id"),
		Size: intField(data, "size"), ContentType: ctype, SHA256: strField(data, "sha256"),
		BackendName: strField(data, "backend"),
		R:           r, Endpoint: restEndpoint(r),
	})
	if ierr != nil {
		writeErr(w, ierr.status, ierr.msg)
		return
	}
	if intent.Dedup {
		writeJSON(w, http.StatusOK, map[string]any{
			"file_id": intent.FileID, "backend": intent.Backend, "bucket": intent.Bucket, "key": intent.Key,
			"dedup": true, "howto": "already stored; no upload needed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"file_id": intent.FileID, "backend": intent.Backend, "bucket": intent.Bucket, "key": intent.Key,
		"upload_url": intent.UploadURL, "expires_in": UploadExpires, "expires_at": intent.ExpiresAt,
		"howto": "PUT the file bytes to upload_url with exactly the same Content-Type, then POST /api/complete within 15 minutes"})
}

// uploadIntentRequest describes one single-PUT intent creation.
// The REST handler and the WebDAV relay upload share it.
type uploadIntentRequest struct {
	Name, FolderID string
	Size           int64
	ContentType    string
	SHA256         string
	// BackendName pins the placement to one backend ("" = best-fit).
	BackendName string
	// ServerEndpoint is retained for callers that PUT through
	// FreePool itself (WebDAV relay, upload-relay): it used to
	// pick the endpoint the presigned URL pointed at. Relay URLs
	// point at FreePool, so it no longer affects the URL; the
	// server-side PUTs still use the server-side endpoint.
	ServerEndpoint bool
	// LeaseSeconds overrides the 15-min intent lease (0 = default).
	// WebDAV relay uses the 2-h multipart lease so a slow large
	// upload cannot expire mid-stream.
	LeaseSeconds int64
	// R is the triggering HTTP request (nil in tests / non-HTTP
	// callers); Endpoint names the capability for the audit entry
	// (e.g. "POST /api/upload-intent", "DAV PUT"). When R is nil
	// the audit entry is written without source fields.
	R        *http.Request
	Endpoint string
}

type uploadIntent struct {
	FileID, Backend, Bucket, Key, UploadURL string
	ExpiresAt                               int64
	Dedup                                   bool
	// Reused reports that the intent reuses a live row at the
	// target path (same file id, new version) instead of a fresh
	// row. Old is that row as it was before BeginOverwrite, so a
	// failed relayed upload can roll it back.
	Reused bool
	Old    *fileRecord
}

// intentError carries the HTTP status the REST handler reports for
// an intent/complete failure. WebDAV maps 500s to 502.
type intentError struct {
	status int
	msg    string
}

func (e *intentError) Error() string { return e.msg }

// overwriteTarget resolves a live file at (folderID, basename)
// for an overwrite upload (v0.14.6): the file stays on its
// current backend, and the room check counts the old object's
// space as freed (free + old size >= new size — a same-size
// overwrite must pass on a full backend). It returns
// (nil, nil, nil) when no live file is there (fresh upload); a
// non-nil intentError is a hard failure (507/500). A trashed
// file at the path does not block: deleting then re-creating is
// a new file, and the trash keeps the old one.
func overwriteTarget(folderID, basename string, size int64) (*fileRecord, *Backend, *intentError) {
	live, err := store.LiveFileByPath(folderID, basename)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, nil, nil
		}
		return nil, nil, &intentError{http.StatusInternalServerError, err.Error()}
	}
	b, err := store.BackendByName(live.Backend)
	if err != nil {
		return nil, nil, &intentError{http.StatusInternalServerError, err.Error()}
	}
	free, err := effectiveFree(store, *b)
	if err != nil {
		return nil, nil, &intentError{http.StatusInternalServerError, err.Error()}
	}
	if free+live.Size < size {
		return nil, nil, &intentError{507, fmt.Sprintf("backend %s has no room (%.0f%% write-stop)", b.Name, writeStopFraction()*100)}
	}
	return live, b, nil
}

// createUploadIntent runs the shared single-PUT intent flow:
// folder resolution, size checks, dedup (when SHA256 is given),
// backend placement, relay ticket, the initiated row, audit.
// The whole call runs under uploadMu (see above): the live /
// pending lookup and the row write must be one atomic decision,
// or two concurrent uploads to the same path publish two rows.
func createUploadIntent(req uploadIntentRequest) (*uploadIntent, *intentError) {
	uploadMu.Lock()
	defer uploadMu.Unlock()
	// Folder target: folder_id wins; a legacy name with "/" is split
	// and the folders auto-created. The stored name is the basename.
	folderID, basename, err := resolveUploadTarget(req.Name, req.FolderID)
	if err != nil {
		return nil, &intentError{http.StatusBadRequest, err.Error()}
	}
	if req.Size <= 0 {
		return nil, &intentError{http.StatusBadRequest, "size required"}
	}
	if req.Size > MaxSinglePut {
		return nil, &intentError{http.StatusBadRequest, "over 5 GiB single-PUT limit; use multipart"}
	}
	// Dedup by content hash: same bytes already stored -> reference it
	// instead of uploading (and charging) a second copy.
	if req.SHA256 != "" {
		if dup, err := store.FileByHash(req.SHA256, req.Size); err == nil {
			return &uploadIntent{FileID: dup.ID, Backend: dup.Backend, Bucket: dup.Bucket, Key: dup.ObjKey, Dedup: true}, nil
		} else if !errors.Is(err, ErrNotFound) {
			return nil, &intentError{http.StatusInternalServerError, err.Error()}
		}
	}
	now := time.Now().Unix()
	// Overwrite (v0.14.6): a live file at the target path is
	// reused — same row (same file id, same object key), new
	// version — instead of a second live row. The PUT overwrites
	// the object in place (S3 PUT semantics, RFC 4918 §9.7); a
	// backend pin is ignored for overwrites because the file
	// stays where it is. The web UI prompts first (POST
	// /api/files/check-conflicts); the API itself overwrites,
	// like PUT to an existing URI must.
	if live, b, ierr := overwriteTarget(folderID, basename, req.Size); ierr != nil {
		return nil, ierr
	} else if live != nil {
		ak, _ := backendCreds(b.Name)
		if ak == "" {
			return nil, &intentError{http.StatusInternalServerError, "no credentials for " + b.Name}
		}
		lease := int64(UploadExpires)
		if req.LeaseSeconds > 0 {
			lease = req.LeaseSeconds
		}
		expires := now + lease
		// The ticket lives exactly as long as the lease, and is
		// minted before the row flips so a mint failure changes
		// nothing.
		ticket, terr := mintRelayTicket(ticketPurposeUpload, live.ID, "", 0, time.Duration(lease)*time.Second)
		if terr != nil {
			return nil, &intentError{http.StatusInternalServerError, terr.Error()}
		}
		if err := store.BeginOverwrite(live.ID, "initiated", req.Size, req.SHA256, req.ContentType, expires); err != nil {
			if errors.Is(err, ErrNotFound) || errors.Is(err, ErrWrongState) {
				// Lost a race (deleted, or a concurrent overwrite
				// began): fall through to a fresh row below — the
				// pending check there turns the concurrent case
				// into a 409 instead of a second row.
			} else {
				return nil, &intentError{http.StatusInternalServerError, err.Error()}
			}
		} else {
			url := relayURL(req.R, relayUploadPath, ticket)
			recordAuditReq(req.R, req.Endpoint, AuditEntry{Action: "upload-intent", FileID: live.ID, Name: displayName(FileRow{ID: live.ID, Name: basename, FolderID: folderID}),
				Backend: b.Name, ObjKey: live.ObjKey, Result: "ok",
				Detail: fmt.Sprintf(`{"size":%d,"overwrite":true,"old_size":%d}`, req.Size, live.Size)})
			return &uploadIntent{FileID: live.ID, Backend: b.Name, Bucket: b.Bucket, Key: live.ObjKey, UploadURL: url, ExpiresAt: expires, Reused: true, Old: live}, nil
		}
	}
	// No live file: a pending upload to this path still blocks a
	// fresh row, or two concurrent uploads would publish two live
	// files at one path. An expired lease does not block
	// (reconcile sweeps it; the row is dead).
	if _, perr := store.PendingFileByPath(folderID, basename); perr == nil {
		return nil, &intentError{http.StatusConflict, "an upload to this path is already in progress; retry"}
	} else if !errors.Is(perr, ErrNotFound) {
		return nil, &intentError{http.StatusInternalServerError, perr.Error()}
	}
	var b *Backend
	if req.BackendName != "" {
		b, err = store.BackendByName(req.BackendName)
		if err != nil {
			return nil, &intentError{http.StatusInternalServerError, err.Error()}
		}
		if free, err := effectiveFree(store, *b); err != nil {
			return nil, &intentError{http.StatusInternalServerError, err.Error()}
		} else if free < req.Size {
			return nil, &intentError{507, fmt.Sprintf("backend %s has no room (%.0f%% write-stop)", b.Name, writeStopFraction()*100)}
		}
	} else {
		b, err = pickBackend(store, req.Size)
		if err != nil {
			return nil, &intentError{http.StatusInternalServerError, err.Error()}
		}
		if b == nil {
			return nil, &intentError{507, fmt.Sprintf("no backend has room (%.0f%% write-stop)", writeStopFraction()*100)}
		}
	}
	ak, _ := backendCreds(b.Name)
	if ak == "" {
		return nil, &intentError{http.StatusInternalServerError, "no credentials for " + b.Name}
	}
	fid := randomID()
	// Flat object key (v0.5.0): the file id itself, independent of
	// any folder path — renaming or moving a folder never changes
	// it, and the old single-PUT vs multipart key-encoding split
	// (one %2F-encoded the name, the other used it raw) is gone.
	key := fid
	lease := int64(UploadExpires)
	if req.LeaseSeconds > 0 {
		lease = req.LeaseSeconds
	}
	expires := now + lease
	// Relay URL with a ticket that lives exactly as long as the
	// lease, minted before the row is created so a mint failure
	// changes nothing. The client PUTs to FreePool, never to the
	// backend directly.
	ticket, terr := mintRelayTicket(ticketPurposeUpload, fid, "", 0, time.Duration(lease)*time.Second)
	if terr != nil {
		return nil, &intentError{http.StatusInternalServerError, terr.Error()}
	}
	url := relayURL(req.R, relayUploadPath, ticket)
	if err := store.CreateFile(&fileRecord{FileRow: FileRow{
		ID: fid, Name: basename, FolderID: folderID, Size: req.Size, SHA256: req.SHA256, ContentType: req.ContentType,
		Backend: b.Name, Bucket: b.Bucket, ObjKey: key, Status: "initiated",
		CreatedAt: now, Version: 1,
	}, ExpiresAt: &expires}); err != nil {
		return nil, &intentError{http.StatusInternalServerError, err.Error()}
	}
	recordAuditReq(req.R, req.Endpoint, AuditEntry{Action: "upload-intent", FileID: fid, Name: displayName(FileRow{ID: fid, Name: basename, FolderID: folderID}),
		Backend: b.Name, ObjKey: key, Result: "ok",
		Detail: fmt.Sprintf(`{"size":%d}`, req.Size)})
	return &uploadIntent{FileID: fid, Backend: b.Name, Bucket: b.Bucket, Key: key, UploadURL: url, ExpiresAt: expires}, nil
}

func handleComplete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !requireAuth(w, r) {
		return
	}
	if !requireNotFrozen(w) {
		return
	}
	data, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad json")
		return
	}
	fid := strField(data, "file_id")
	already, ierr := completeUpload(r, restEndpoint(r), fid)
	if ierr != nil {
		writeErr(w, ierr.status, ierr.msg)
		return
	}
	if already {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "file_id": fid, "already_completed": true})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "file_id": fid})
}

// rollbackOverwriteIfIntact restores a reused row after a failed
// relayed PUT (DAV relay, upload-relay): the intent flipped the
// live row to initiated, so without a rollback the previous file
// would vanish from the listing when the lease expires. The
// rollback only runs when the backend object is provably
// untouched — HEAD size still equals the old size — so a partial
// PUT (a backend that stores partial bodies) never gets old
// metadata pointed at new bytes. A failed /api/complete is NOT
// rolled back: the object may already be the new bytes, and
// davLazyComplete can still publish it from the initiated row.
func rollbackOverwriteIfIntact(intent *uploadIntent) {
	if intent == nil || !intent.Reused || intent.Old == nil {
		return
	}
	b, err := store.BackendByName(intent.Backend)
	if err != nil {
		return
	}
	ak, sk := backendCreds(b.Name)
	if ak == "" {
		return
	}
	code, headers, _, err := signedRequest(ak, sk, "HEAD", b.Endpoint, s3URI(b.Bucket, intent.Key), "", b.Region, nil, "")
	if err != nil || code != 200 {
		return
	}
	cl := headers.Get("Content-Length")
	if cl == "" {
		return
	}
	if n, _ := strconv.ParseInt(cl, 10, 64); n != intent.Old.Size {
		return
	}
	store.CancelOverwrite(intent.FileID, intent.Old)
}

// completeUpload runs the shared /api/complete flow for one file:
// expiry check (expiring the row), HEAD verification of size when
// enabled, the conditional CompleteFile write, audit. It returns
// alreadyCompleted=true when the file was already completed. The
// WebDAV relay upload and the server-side copy use it too, so the
// publish path is one piece of code everywhere. r/endpoint name
// the triggering request for the audit entry; both may be nil/"" for
// callers without a request in scope (davLazyComplete), in which
// case the entry is written without source fields.
func completeUpload(r *http.Request, endpoint string, fid string) (bool, *intentError) {
	f, err := store.GetFile(fid)
	if err != nil {
		return false, &intentError{http.StatusNotFound, "file not found"}
	}
	if f.Status == "completed" {
		return true, nil
	}
	if f.ExpiresAt != nil && *f.ExpiresAt < time.Now().Unix() {
		store.ExpireFile(fid)
		return false, &intentError{http.StatusGone, "intent expired; request a new upload-intent"}
	}
	if verifyOnCompleteEnabled() {
		b, err := store.BackendByName(f.Backend)
		if err != nil {
			return false, &intentError{http.StatusInternalServerError, err.Error()}
		}
		ak, sk := backendCreds(f.Backend)
		code, headers, _, err := signedRequest(ak, sk, "HEAD", b.Endpoint, s3URI(f.Bucket, f.ObjKey), "", b.Region, nil, "")
		if err != nil {
			return false, &intentError{http.StatusBadGateway, err.Error()}
		}
		if code != 200 {
			return false, &intentError{http.StatusBadGateway, fmt.Sprintf("object not found on %s (HEAD %d); upload may have failed or not finished", f.Backend, code)}
		}
		// Size must match the intent; a partial upload must not publish.
		if cl := headers.Get("Content-Length"); cl != "" {
			if n, _ := strconv.ParseInt(cl, 10, 64); n != f.Size {
				return false, &intentError{http.StatusBadGateway, fmt.Sprintf("size mismatch: intent %d bytes, remote %d bytes", f.Size, n)}
			}
		}
	}
	applied, err := store.CompleteFile(fid)
	if err != nil {
		return false, &intentError{http.StatusInternalServerError, err.Error()}
	}
	if !applied {
		// Lost a race: re-read and report the real state.
		f2, err := store.GetFile(fid)
		if err != nil {
			return false, &intentError{http.StatusNotFound, "file not found"}
		}
		if f2.Status == "completed" {
			return true, nil
		}
		return false, &intentError{http.StatusConflict, "file is " + f2.Status + ", cannot complete"}
	}
	recordAuditReq(r, endpoint, AuditEntry{Action: "complete", FileID: fid, Name: displayName(f.FileRow),
		Backend: f.Backend, ObjKey: f.ObjKey, Result: "ok"})
	return false, nil
}

func handleMultipartStart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !requireAuth(w, r) {
		return
	}
	if !requireNotFrozen(w) {
		return
	}
	data, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad json")
		return
	}
	name := strField(data, "name")
	size := intField(data, "size")
	parts := intField(data, "parts")
	ctype := strField(data, "content_type")
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	sha := strField(data, "sha256")
	// Same folder resolution as single-PUT intents (see
	// resolveUploadTarget): folder_id wins, legacy "/" names split
	// with folders auto-created.
	folderID, basename, err := resolveUploadTarget(name, strField(data, "folder_id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if size <= 0 || parts < 2 {
		writeErr(w, http.StatusBadRequest, "size, parts>=2 required")
		return
	}
	// Overwrite (v0.14.6): same-row reuse as single-PUT intents
	// (see overwriteTarget): the multipart upload lands on the
	// live row's backend/key, and the row flips to multipart. The
	// resolution runs under uploadMu; the row write below
	// re-checks under the same mutex, because the backend
	// CreateMultipartUpload call in between takes time and a
	// concurrent upload may have reused the row first.
	var reuse *fileRecord
	var b *Backend
	uploadMu.Lock()
	live, lb, ierr := overwriteTarget(folderID, basename, size)
	if ierr != nil {
		uploadMu.Unlock()
		writeErr(w, ierr.status, ierr.msg)
		return
	}
	if live != nil {
		reuse, b = live, lb
	} else if _, perr := store.PendingFileByPath(folderID, basename); perr == nil {
		uploadMu.Unlock()
		writeErr(w, http.StatusConflict, "an upload to this path is already in progress; retry")
		return
	} else if !errors.Is(perr, ErrNotFound) {
		uploadMu.Unlock()
		writeErr(w, http.StatusInternalServerError, perr.Error())
		return
	}
	uploadMu.Unlock()
	if b == nil {
		// v0.11.0: optional backend pin (device-view uploads), same
		// room check as createUploadIntent; absent = best-fit.
		if backendName := strField(data, "backend"); backendName != "" {
			var err error
			b, err = store.BackendByName(backendName)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			if free, err := effectiveFree(store, *b); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			} else if free < size {
				writeErr(w, 507, fmt.Sprintf("backend %s has no room (%.0f%% write-stop)", b.Name, writeStopFraction()*100))
				return
			}
		} else {
			var err error
			b, err = pickBackend(store, size)
			if err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			if b == nil {
				writeErr(w, 507, fmt.Sprintf("no backend has room (%.0f%% write-stop)", writeStopFraction()*100))
				return
			}
		}
	}
	ak, sk := backendCreds(b.Name)
	if ak == "" {
		writeErr(w, http.StatusInternalServerError, "no credentials for "+b.Name)
		return
	}
	fid := randomID()
	// Flat object key (v0.5.0): the file id itself, same as
	// single-PUT intents — no more encoding split between the two
	// upload paths. An overwrite reuses the live row's id/key.
	key := fid
	if reuse != nil {
		fid = reuse.ID
		key = reuse.ObjKey
	}
	uri := s3URI(b.Bucket, key)
	code, _, body, err := signedRequest(ak, sk, "POST", b.Endpoint, uri, "uploads", b.Region, nil, ctype)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if code != 200 {
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("CreateMultipartUpload failed: %d", code))
		return
	}
	var result struct {
		XMLName  xml.Name `xml:"InitiateMultipartUploadResult"`
		UploadID string   `xml:"UploadId"`
	}
	if err := xml.Unmarshal(body, &result); err != nil || result.UploadID == "" {
		writeErr(w, http.StatusBadGateway, "could not parse UploadId from CreateMultipartUpload response")
		return
	}
	// Relay part URLs: each part PUT goes through FreePool with a
	// short-lived ticket bound to this file, UploadID and part
	// number (15 min, like the per-part presigned URLs before).
	// Direct part PUTs only work for backends with CORS, so the
	// relay is the one code path for all backends.
	urls := make([]string, 0, parts)
	for i := int64(1); i <= parts; i++ {
		ticket, terr := mintRelayTicket(ticketPurposePart, fid, result.UploadID, int(i), TicketPartTTL)
		if terr != nil {
			writeErr(w, http.StatusInternalServerError, terr.Error())
			return
		}
		urls = append(urls, relayURL(r, relayPartPath, ticket))
	}
	// Multipart rows get a much longer lease than single-PUT intents:
	// a 9 GiB multipart takes ~17 min on these disks (~10 min uploading
	// parts + ~7 min server-side concatenation), which already exceeds
	// the 15-min intent lease — observed 2026-12-17, /api/complete then
	// 410s even though the object exists. The per-part relay tickets
	// stay at 15 min; only the DB lease is longer. A part PUT whose
	// ticket expired just needs a fresh start call for new part
	// URLs (same UploadID, same row) — or the POST
	// /api/multipart/part relay, which takes the UploadID directly.
	now := time.Now().Unix()
	expires := now + MultipartLeaseSeconds
	// The row write re-checks under uploadMu: the backend call
	// above took time, and a concurrent upload may have reused
	// the row (or started one) since the first check. On a
	// mismatch the backend upload is aborted (best effort — the
	// backend's own lifecycle cleans it up otherwise) and the
	// caller retries the start.
	abortBackendUpload := func() {
		signedRequest(ak, sk, "DELETE", b.Endpoint, s3URI(b.Bucket, key), "uploadId="+url.QueryEscape(result.UploadID), b.Region, nil, "")
	}
	uploadMu.Lock()
	if reuse != nil {
		cur, gerr := store.GetFile(reuse.ID)
		if gerr != nil || cur.Status != "completed" || cur.Version != reuse.Version {
			uploadMu.Unlock()
			abortBackendUpload()
			writeErr(w, http.StatusConflict, "file changed concurrently; retry")
			return
		}
		if err := store.BeginOverwrite(reuse.ID, "multipart", size, sha, ctype, expires); err != nil {
			uploadMu.Unlock()
			abortBackendUpload()
			if errors.Is(err, ErrNotFound) || errors.Is(err, ErrWrongState) {
				writeErr(w, http.StatusConflict, "file changed concurrently; retry")
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		uploadMu.Unlock()
	} else {
		if _, perr := store.PendingFileByPath(folderID, basename); perr == nil {
			uploadMu.Unlock()
			abortBackendUpload()
			writeErr(w, http.StatusConflict, "an upload to this path is already in progress; retry")
			return
		} else if !errors.Is(perr, ErrNotFound) {
			uploadMu.Unlock()
			abortBackendUpload()
			writeErr(w, http.StatusInternalServerError, perr.Error())
			return
		}
		if err := store.CreateFile(&fileRecord{FileRow: FileRow{
			ID: fid, Name: basename, FolderID: folderID, Size: size, SHA256: sha, ContentType: ctype,
			Backend: b.Name, Bucket: b.Bucket, ObjKey: key, Status: "multipart",
			CreatedAt: now, Version: 1,
		}, ExpiresAt: &expires}); err != nil {
			uploadMu.Unlock()
			abortBackendUpload()
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		uploadMu.Unlock()
	}
	detail := fmt.Sprintf(`{"size":%d,"parts":%d}`, size, parts)
	if reuse != nil {
		detail = fmt.Sprintf(`{"size":%d,"parts":%d,"overwrite":true,"old_size":%d}`, size, parts, reuse.Size)
	}
	recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "multipart-start", FileID: fid, Name: displayName(FileRow{ID: fid, Name: basename, FolderID: folderID}),
		Backend: b.Name, ObjKey: key, Result: "ok",
		Detail: detail})
	writeJSON(w, http.StatusOK, map[string]any{
		"file_id": fid, "upload_id": result.UploadID, "backend": b.Name, "part_urls": urls,
		"howto": "PUT each part to its URL (ETag in the response header), then POST /api/multipart/complete with file_id, upload_id and the part ETags"})
}

// --- resumable multipart relay (v0.11.0) ---
//
// The web UI uploads large files (>100 MiB) as a multipart upload
// relayed through FreePool, one part at a time: a page refresh or
// navigation only loses the part in flight, and the upload resumes
// from the next missing part (progress lives in the browser's
// localStorage; the row's 2-hour lease bounds the resume window).
// Direct part PUTs only work for backends with CORS (U3, R2); disk
// backends (plain-http Tailscale endpoints) and Oracle (no CORS
// rule) cannot take them from the browser, so every part goes
// through the server — one code path for all backends, and resume
// never depends on ticket expiry (a fresh start call re-mints
// part URLs for the same UploadID).
//
// The client holds the UploadID (returned by /api/multipart/start,
// persisted in localStorage with the per-part ETags); the server
// takes it from the request and never stores it. /api/multipart/
// start returns relay part URLs (PUT with the ticket in the URL,
// ETag in the response header) for API/CLI clients.

// multipartPartRequest is the validated identity of one relayed part.
type multipartPartRequest struct {
	file  *fileRecord
	part  int
	upID  string
	ak, sk string
	b     *Backend
}

// loadMultipartRow resolves a multipart row for the relay endpoints:
// the row must exist, be in multipart status and unexpired, and the
// caller must supply the UploadID the start call returned. An
// expired row is expired on the spot (reservation released) and
// reports 410, like /api/complete.
func loadMultipartRow(fid, upID string) (*multipartPartRequest, *intentError) {
	if fid == "" || upID == "" {
		return nil, &intentError{http.StatusBadRequest, "file_id, upload_id required"}
	}
	f, err := store.GetFile(fid)
	if err != nil {
		return nil, &intentError{http.StatusNotFound, "file not found"}
	}
	if f.Status != "multipart" {
		return nil, &intentError{http.StatusConflict, "file is not a multipart upload"}
	}
	if f.ExpiresAt != nil && *f.ExpiresAt < time.Now().Unix() {
		store.ExpireFile(fid)
		return nil, &intentError{http.StatusGone, "multipart upload expired; start a new upload"}
	}
	b, err := store.BackendByName(f.Backend)
	if err != nil {
		return nil, &intentError{http.StatusInternalServerError, err.Error()}
	}
	ak, sk := backendCreds(f.Backend)
	if ak == "" {
		return nil, &intentError{http.StatusInternalServerError, "no credentials for " + f.Backend}
	}
	return &multipartPartRequest{file: f, upID: upID, ak: ak, sk: sk, b: b}, nil
}

// handleMultipartPart streams one part through FreePool to the
// backend's multipart upload and returns the part ETag:
// POST /api/multipart/part?file_id=<id>&part_number=<n>&upload_id=<uid>
// with the raw part bytes in the body (Content-Length required).
// S3 rejects parts under 5 MiB (except the last) at Complete, not
// here — the web UI sends 32 MiB parts, so this stays a plain relay.
func handleMultipartPart(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !requireAuth(w, r) {
		return
	}
	if !requireNotFrozen(w) {
		return
	}
	q := r.URL.Query()
	part, err := strconv.Atoi(q.Get("part_number"))
	if err != nil || part < 1 || part > 10000 {
		writeErr(w, http.StatusBadRequest, "part_number 1..10000 required")
		return
	}
	if r.ContentLength <= 0 {
		writeErr(w, http.StatusLengthRequired, "multipart part requires Content-Length")
		return
	}
	m, ierr := loadMultipartRow(q.Get("file_id"), q.Get("upload_id"))
	if ierr != nil {
		writeErr(w, ierr.status, ierr.msg)
		return
	}
	m.part = part
	// Canonical query order is partNumber < uploadId; the raw
	// string is passed through to the signature unchanged.
	qs := "partNumber=" + strconv.Itoa(part) + "&uploadId=" + url.QueryEscape(m.upID)
	code, header, respBody, err := signedPutStreamQuery(r.Context(), m.ak, m.sk, m.b.Endpoint, s3URI(m.b.Bucket, m.file.ObjKey), qs, m.b.Region, "application/octet-stream", r.Body, r.ContentLength)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if code != 200 {
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("backend UploadPart returned %d: %s", code, strings.TrimSpace(string(respBody))))
		return
	}
	// The part ETag lives in the response header (S3 returns it
	// quoted, e.g. "d41d8cd98f00b204e9800998ecf8427e"); the client
	// stores it and sends it back at Complete, which normalises
	// the quotes.
	etag := header.Get("ETag")
	if etag == "" {
		writeErr(w, http.StatusBadGateway, "backend UploadPart returned 200 without an ETag")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "file_id": m.file.ID, "part_number": part, "etag": etag})
}

// handleMultipartComplete finishes a relayed multipart upload:
// POST /api/multipart/complete {file_id, upload_id,
// parts: [{part_number, etag}]}. The server calls S3
// CompleteMultipartUpload against the backend, then publishes
// through completeUpload (HEAD size-verify, same as /api/complete).
// A failed complete (wrong ETag, missing part, backend error)
// publishes nothing and leaves the row multipart for a retry.
func handleMultipartComplete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !requireAuth(w, r) {
		return
	}
	if !requireNotFrozen(w) {
		return
	}
	data, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad json")
		return
	}
	m, ierr := loadMultipartRow(strField(data, "file_id"), strField(data, "upload_id"))
	if ierr != nil {
		writeErr(w, ierr.status, ierr.msg)
		return
	}
	rawParts, _ := data["parts"].([]any)
	if len(rawParts) == 0 {
		writeErr(w, http.StatusBadRequest, "parts required")
		return
	}
	type partETag struct {
		num  int
		etag string
	}
	parts := make([]partETag, 0, len(rawParts))
	seen := map[int]bool{}
	for _, rp := range rawParts {
		pm, _ := rp.(map[string]any)
		if pm == nil {
			writeErr(w, http.StatusBadRequest, "parts must be [{part_number, etag}]")
			return
		}
		n := int(intField(pm, "part_number"))
		etag := strings.Trim(strField(pm, "etag"), `"`)
		if n < 1 || n > 10000 || etag == "" || seen[n] {
			writeErr(w, http.StatusBadRequest, "parts must have unique part_number 1..10000 and a non-empty etag")
			return
		}
		seen[n] = true
		parts = append(parts, partETag{num: n, etag: etag})
	}
	sort.Slice(parts, func(i, j int) bool { return parts[i].num < parts[j].num })
	for i, p := range parts {
		if p.num != i+1 {
			writeErr(w, http.StatusBadRequest, "parts must be contiguous from 1")
			return
		}
	}
	var sb strings.Builder
	sb.WriteString(`<CompleteMultipartUpload>`)
	for _, p := range parts {
		fmt.Fprintf(&sb, `<Part><PartNumber>%d</PartNumber><ETag>"%s"</ETag></Part>`, p.num, xmlEscape(p.etag))
	}
	sb.WriteString(`</CompleteMultipartUpload>`)
	code, _, body, err := signedRequest(m.ak, m.sk, "POST", m.b.Endpoint, s3URI(m.b.Bucket, m.file.ObjKey), "uploadId="+url.QueryEscape(m.upID), m.b.Region, []byte(sb.String()), "application/xml")
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	if code != 200 {
		writeErr(w, http.StatusBadGateway, fmt.Sprintf("backend CompleteMultipartUpload returned %d: %s", code, strings.TrimSpace(string(body))))
		return
	}
	already, ierr2 := completeUpload(r, restEndpoint(r), m.file.ID)
	if ierr2 != nil {
		writeErr(w, ierr2.status, ierr2.msg)
		return
	}
	recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "multipart-complete", FileID: m.file.ID, Name: displayName(FileRow{ID: m.file.ID, Name: m.file.Name, FolderID: m.file.FolderID}),
		Backend: m.file.Backend, ObjKey: m.file.ObjKey, Result: "ok",
		Detail: fmt.Sprintf(`{"size":%d,"parts":%d}`, m.file.Size, len(parts))})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "file_id": m.file.ID, "already_completed": already})
}

// handleMultipartAbort aborts a relayed multipart upload and expires
// its row (reservation released): POST /api/multipart/abort
// {file_id, upload_id?}. When upload_id is given, the backend
// multipart upload is aborted first (a 404 there means it is
// already gone and is not an error); without it, only the row is
// expired and the backend parts linger until the backend's own
// cleanup. The row must be multipart. Aborting an overwrite
// restores the previous file (ExpireFile rolls a row carrying an
// overwrite snapshot back instead of expiring it).
func handleMultipartAbort(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !requireAuth(w, r) {
		return
	}
	if !requireNotFrozen(w) {
		return
	}
	data, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad json")
		return
	}
	fid := strField(data, "file_id")
	upID := strField(data, "upload_id")
	if fid == "" {
		writeErr(w, http.StatusBadRequest, "file_id required")
		return
	}
	f, err := store.GetFile(fid)
	if err != nil {
		writeErr(w, http.StatusNotFound, "file not found")
		return
	}
	if f.Status != "multipart" {
		writeErr(w, http.StatusConflict, "file is not a multipart upload")
		return
	}
	if upID != "" {
		b, err := store.BackendByName(f.Backend)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		ak, sk := backendCreds(f.Backend)
		if ak == "" {
			writeErr(w, http.StatusInternalServerError, "no credentials for "+f.Backend)
			return
		}
		code, _, body, err := signedRequest(ak, sk, "DELETE", b.Endpoint, s3URI(b.Bucket, f.ObjKey), "uploadId="+url.QueryEscape(upID), b.Region, nil, "")
		if err != nil {
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		if code != 200 && code != 204 && code != 404 {
			writeErr(w, http.StatusBadGateway, fmt.Sprintf("backend AbortMultipartUpload returned %d: %s", code, strings.TrimSpace(string(body))))
			return
		}
	}
	if err := store.ExpireFile(fid); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "multipart-abort", FileID: fid, Name: displayName(FileRow{ID: fid, Name: f.Name, FolderID: f.FolderID}),
		Backend: f.Backend, ObjKey: f.ObjKey, Result: "ok"})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "file_id": fid})
}

// handleUploadsPending lists the caller's unfinished uploads —
// unexpired initiated (single-PUT) and multipart rows — so the web
// UI can show them with Resume / Discard instead of leaving a
// failed large upload invisible. Expired rows are dead (reconcile
// sweeps them) and are not listed. Nothing is auto-expired or
// auto-completed here.
func handleUploadsPending(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !requireAuth(w, r) {
		return
	}
	now := time.Now().Unix()
	rows, err := store.ListAllFiles()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	type pendingUpload struct {
		ID        string `json:"id"`
		Name      string `json:"name"`
		Size      int64  `json:"size"`
		Backend   string `json:"backend"`
		Status    string `json:"status"`
		FolderID  string `json:"folder_id"`
		CreatedAt int64  `json:"created_at"`
		ExpiresAt int64  `json:"expires_at"`
	}
	out := make([]pendingUpload, 0)
	for _, f := range rows {
		if f.Status != "initiated" && f.Status != "multipart" {
			continue
		}
		rec, err := store.GetFile(f.ID)
		if err != nil || rec.ExpiresAt == nil || *rec.ExpiresAt <= now {
			continue
		}
		out = append(out, pendingUpload{ID: f.ID, Name: f.Name, Size: f.Size, Backend: f.Backend,
			Status: f.Status, FolderID: f.FolderID, CreatedAt: f.CreatedAt, ExpiresAt: *rec.ExpiresAt})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt > out[j].CreatedAt })
	writeJSON(w, http.StatusOK, map[string]any{"uploads": out})
}

// handleUploadDiscard expires one unfinished single-PUT intent,
// releasing its reservation: POST /api/uploads/discard {file_id}.
// Only initiated rows are discarded here — multipart rows go
// through /api/multipart/abort, which also aborts the backend
// upload. A completed or already-expired row reports 409.
// Discarding an overwrite restores the previous file (ExpireFile
// rolls a row carrying an overwrite snapshot back instead of
// expiring it).
func handleUploadDiscard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !requireAuth(w, r) {
		return
	}
	if !requireNotFrozen(w) {
		return
	}
	data, err := readBody(r)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "bad json")
		return
	}
	fid := strField(data, "file_id")
	if fid == "" {
		writeErr(w, http.StatusBadRequest, "file_id required")
		return
	}
	f, err := store.GetFile(fid)
	if err != nil {
		writeErr(w, http.StatusNotFound, "file not found")
		return
	}
	if f.Status != "initiated" {
		writeErr(w, http.StatusConflict, "only an unfinished single upload can be discarded here; multipart uploads use /api/multipart/abort")
		return
	}
	if err := store.ExpireFile(fid); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "upload-discard", FileID: fid, Name: displayName(FileRow{ID: fid, Name: f.Name, FolderID: f.FolderID}),
		Backend: f.Backend, ObjKey: f.ObjKey, Result: "ok"})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "file_id": fid})
}

// purgeOne permanently deletes one trashed file, in the order that
// cannot lose track of it:
//
//  1. ClaimForPurge atomically moves deleted -> purging (exactly one
//     concurrent claimer wins; the losers see ErrWrongState).
//  2. DELETE the remote object (200/204/404 all count as gone).
//  3. HEAD the object, up to 3 tries 1s apart (U3's eventual
//     consistency), and require 404 before proceeding.
//  4. FinishPurge deletes the DB row and writes the audit entry in
//     one transaction, then the entry goes to the audit file too.
//
// Any failure rolls the row back to 'deleted' (UnclaimPurge) so the
// file stays in trash and the purge can be retried — the row is
// never deleted while the object might still exist, and the object
// is never deleted without a row tracking it.
func purgeOne(r *http.Request, endpoint string, id string) (fileRecord, error) {
	var zero fileRecord
	f, err := store.ClaimForPurge(id)
	if err != nil {
		return zero, err
	}
	// A panic (not just an error return) would otherwise strand
	// the row in 'purging': invisible in every list and never
	// re-driven. Roll it back to trash first, then re-panic so
	// net/http still logs it. UnclaimPurge is a no-op once the
	// row is finished or gone, so this is safe at any point.
	defer func() {
		if rec := recover(); rec != nil {
			store.UnclaimPurge(id)
			panic(rec)
		}
	}()
	fail := func(err error) (fileRecord, error) {
		store.UnclaimPurge(id)
		recordAuditReq(r, endpoint, AuditEntry{Action: "purge", FileID: id, Name: displayName(f.FileRow),
			Backend: f.Backend, ObjKey: f.ObjKey, Result: "failed", Error: err.Error()})
		return zero, err
	}
	b, err := store.BackendByName(f.Backend)
	backendMissing := false
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			// The backend was retired from the config (e.g. Garage,
			// retired 2026-12-17 with its bucket verified empty).
			// There is no endpoint to delete from or verify against,
			// so the object is unreachable through FreePool; the
			// purge finishes the bookkeeping and records that the
			// backend was missing, so it stays visible in the audit
			// log. This only triggers when the backend is entirely
			// absent from the config — a backend that merely
			// answers slowly still goes through DELETE + HEAD.
			backendMissing = true
		} else {
			return fail(err)
		}
	}
	if !backendMissing {
		ak, sk := backendCreds(f.Backend)
		if ak == "" {
			return fail(fmt.Errorf("no credentials for %s", f.Backend))
		}
		code, _, _, err := signedRequest(ak, sk, "DELETE", b.Endpoint, s3URI(f.Bucket, f.ObjKey), "", b.Region, nil, "")
		if err != nil {
			return fail(err)
		}
		if code != 200 && code != 204 && code != 404 {
			return fail(fmt.Errorf("DELETE on %s returned %d", f.Backend, code))
		}
		gone := false
		for i := 0; i < 3; i++ {
			code, _, _, err := signedRequest(ak, sk, "HEAD", b.Endpoint, s3URI(f.Bucket, f.ObjKey), "", b.Region, nil, "")
			if err == nil && code == 404 {
				gone = true
				break
			}
			time.Sleep(time.Second)
		}
		if !gone {
			return fail(fmt.Errorf("object still present on %s after DELETE", f.Backend))
		}
	}
	detail := fmt.Sprintf(`{"size":%d}`, f.Size)
	if backendMissing {
		detail = fmt.Sprintf(`{"size":%d,"backend_missing":true}`, f.Size)
	}
	entry := AuditEntry{Action: "purge", FileID: id, Name: displayName(f.FileRow),
		Backend: f.Backend, ObjKey: f.ObjKey, Result: "ok", Detail: detail}
	// The audit row is written by FinishPurge in the same
	// transaction as the row delete, so the source fields are
	// filled here with the same helper recordAuditReq uses — and
	// the same entry goes to the audit file below, so the file
	// copy carries the new fields too.
	fillAuditSource(r, endpoint, &entry)
	if err := store.FinishPurge(id, entry); err != nil {
		// The object is already gone but the row is still tracked
		// as 'purging': roll it back to trash rather than lose the
		// record — reconcile will surface it as a missing object
		// and the purge can be retried (DELETE is idempotent).
		store.UnclaimPurge(id)
		recordAuditReq(r, endpoint, AuditEntry{Action: "purge", FileID: id, Name: displayName(f.FileRow),
			Backend: f.Backend, ObjKey: f.ObjKey, Result: "failed",
			Error: "FinishPurge: " + err.Error()})
		return zero, err
	}
	writeAuditFile(entry)
	return *f, nil
}

type purgeResult struct {
	ID    string `json:"id"`
	Name  string `json:"name,omitempty"`
	Error string `json:"error,omitempty"`
}

// purgeExpiredTrash expires stale upload intents and physically
// purges trash older than the retention, with the same purgeOne
// safety sequence reconcile uses (claim, backend DELETE, HEAD
// verify, row delete + audit). It takes reconcileMu, so it never
// runs against a manual reconcile or purge-all.
func purgeExpiredTrash() (purged, failed int) {
	reconcileMu.Lock()
	defer reconcileMu.Unlock()
	now := time.Now().Unix()
	if _, err := store.ExpireIntents(now); err != nil {
		log.Printf("trash purge: ExpireIntents: %v", err)
		return 0, 0
	}
	cands, err := store.TrashCandidates(now - trashRetentionSeconds())
	if err != nil {
		log.Printf("trash purge: TrashCandidates: %v", err)
		return 0, 0
	}
	for _, c := range cands {
		if _, err := purgeOne(nil, "background trash purge", c.ID); err != nil {
			failed++
			continue
		}
		purged++
	}
	return purged, failed
}

// reclaimStalePurging rolls every row stuck in 'purging' back to
// trash. A row only sits in 'purging' while a purge is in flight,
// so one left behind means the process died (or panicked) between
// ClaimForPurge and FinishPurge — the row was invisible in every
// list, unclaimable by any API, and skipped by every cleanup pass.
// This runs once at startup, when no purge can possibly be in
// flight, so unclaiming is always safe; the next purge (manual or
// the hourly sweep) retries the file, and the backend DELETE is
// idempotent (a 404 counts as gone).
func reclaimStalePurging() {
	rows, err := store.ListPurging()
	if err != nil {
		log.Printf("reclaim purging rows: ListPurging: %v", err)
		return
	}
	reclaimed := 0
	for _, f := range rows {
		if err := store.UnclaimPurge(f.ID); err != nil {
			log.Printf("reclaim purging row %s: %v", f.ID, err)
			continue
		}
		reclaimed++
	}
	if reclaimed > 0 {
		log.Printf("reclaimed %d stale purging row(s) back to trash", reclaimed)
	}
}

// trashPurgeInterval is the background trash sweep cadence.
const trashPurgeInterval = time.Hour

// startTrashPurgeLoop sweeps expired trash (and stale intents) in
// the background: the 7-day purge used to run only inside a manual
// POST /api/reconcile, and the last manual run was 2026-12-17 — a
// file deleted Dec 18 was still restorable Dec 26. The first run
// is 1 minute after startup so a deploy clears the backlog
// promptly, then hourly. It never runs during a migration
// (freezeActive) and never fails startup: a failed sweep is
// logged and retried next hour.
func startTrashPurgeLoop() {
	go func() {
		timer := time.NewTimer(time.Minute)
		defer timer.Stop()
		for {
			<-timer.C
			timer.Reset(trashPurgeInterval)
			if _, ok := freezeActive(); ok {
				continue
			}
			purged, failed := purgeExpiredTrash()
			if purged > 0 || failed > 0 {
				log.Printf("trash purge: purged=%d failed=%d", purged, failed)
			}
		}
	}()
}

// purgeAll purges every trashed file, one by one, and returns the
// per-file outcome. Failures stay in trash.
// purgeAll physically purges at most trashBatchLimit trashed
// files per call and reports how many remain in trash, so the UI
// can re-call until the trash is empty instead of one unbounded
// run (each purgeOne does a backend DELETE plus HEAD verification).
func purgeAll(r *http.Request, endpoint string) (purged []purgeResult, failed []purgeResult, remaining int) {
	trash, err := store.ListFiles(true)
	if err != nil {
		return nil, []purgeResult{{Error: err.Error()}}, 0
	}
	if len(trash) > trashBatchLimit {
		trash = trash[:trashBatchLimit]
	}
	for _, f := range trash {
		rec, err := purgeOne(r, endpoint, f.ID)
		if err != nil {
			failed = append(failed, purgeResult{ID: f.ID, Name: f.Name, Error: err.Error()})
			continue
		}
		purged = append(purged, purgeResult{ID: rec.ID, Name: rec.Name})
	}
	if purged == nil {
		purged = []purgeResult{}
	}
	if failed == nil {
		failed = []purgeResult{}
	}
	return purged, failed, trashRemaining(len(failed))
}

// trashRemaining returns how many files are still in trash after a
// capped batch call. On a count error it falls back to failed, the
// files this batch definitely left behind.
func trashRemaining(failed int) int {
	if n, err := store.TrashCount(); err == nil {
		return n
	} else {
		log.Printf("trashRemaining: TrashCount: %v", err)
	}
	return failed
}

// conflictExisting is the live file an overwrite prompt names:
// the file an upload or a restore would overwrite.
type conflictExisting struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	CreatedAt int64  `json:"created_at,omitempty"`
}

// restoreResult is one file restore-all brought back. Overwrote is
// the live file id displaced to trash when the restore overwrote
// it (only with overwrite=true).
type restoreResult struct {
	ID        string `json:"id"`
	Name      string `json:"name,omitempty"`
	Overwrote string `json:"overwrote,omitempty"`
}

// restoreSkipped is one trashed file restore-all deliberately left
// in trash: Reason names why ("duplicate": a newer trashed copy of
// the same path was restored instead).
type restoreSkipped struct {
	ID     string `json:"id"`
	Name   string `json:"name,omitempty"`
	Reason string `json:"reason"`
}

// restoreConflict is one trashed file whose target path already
// holds a live file. Path is the virtual target path the UI lists
// in the overwrite prompt; Existing is the live file.
type restoreConflict struct {
	ID       string           `json:"id"`
	Name     string           `json:"name,omitempty"`
	Path     string           `json:"path"`
	Existing conflictExisting `json:"existing"`
}

// checkConflict is one entry of POST /api/files/check-conflicts: a
// target (folder_id, name) that already holds a live file. Path is
// the virtual path of the live file, for the prompt.
type checkConflict struct {
	FolderID string           `json:"folder_id"`
	Name     string           `json:"name"`
	Path     string           `json:"path"`
	Existing conflictExisting `json:"existing"`
}

// restoreAll restores every trashed file, one by one, and returns
// the per-file outcome. A trashed file whose folder was deleted
// while it sat in trash comes back to the root, like the
// single-file restore. Two rules keep a restore from ever
// manufacturing a second live file at one path (v0.14.6):
//
//   - Within the trash, only the newest copy of each (folder,
//     name) comes back; older copies stay in trash (skipped).
//   - A target path that already holds a live file blocks the
//     whole batch unless overwrite is true: the call returns the
//     conflicts and restores nothing, so the UI can prompt once
//     and retry with overwrite=true. With overwrite, the live
//     file is soft-deleted to trash first (the displaced version
//     stays recoverable), then the trashed file is restored.
//
// Failures stay in trash. All four lists are non-nil.
func restoreAll(overwrite bool) (restored []restoreResult, skipped []restoreSkipped, failed []purgeResult, conflicts []restoreConflict, remaining int) {
	restored = []restoreResult{}
	skipped = []restoreSkipped{}
	failed = []purgeResult{}
	trash, err := store.ListFiles(true)
	if err != nil {
		return restored, skipped, []purgeResult{{Error: err.Error()}}, nil, 0
	}
	// Newest first: the newest trashed copy of a path is the one
	// that comes back (it was deleted last, so it is the latest
	// version that existed).
	sort.Slice(trash, func(i, j int) bool {
		di, dj := trash[i].DeletedAt, trash[j].DeletedAt
		if di != nil && dj != nil && *di != *dj {
			return *di > *dj
		}
		if trash[i].CreatedAt != trash[j].CreatedAt {
			return trash[i].CreatedAt > trash[j].CreatedAt
		}
		return trash[i].ID > trash[j].ID
	})
	// Cap the batch before conflict detection, so the 200-file
	// batch keeps its all-or-nothing conflict semantics and the
	// remainder stays in trash for the next call.
	if len(trash) > trashBatchLimit {
		trash = trash[:trashBatchLimit]
	}
	// Resolve each item's target folder (dangling -> root) and
	// detect live conflicts + intra-trash duplicates before
	// restoring anything.
	seen := map[string]bool{}
	type item struct {
		f      FileRow
		target string
		live   *fileRecord
	}
	var items []item
	for _, f := range trash {
		target := f.FolderID
		if target != "" {
			if _, err := store.GetFolder(target); err != nil {
				target = ""
			}
		}
		key := target + "\x00" + f.Name
		if seen[key] {
			skipped = append(skipped, restoreSkipped{ID: f.ID, Name: f.Name, Reason: "duplicate"})
			continue
		}
		seen[key] = true
		var live *fileRecord
		if l, err := store.LiveFileByPath(target, f.Name); err == nil {
			live = l
		}
		items = append(items, item{f: f, target: target, live: live})
	}
	for _, it := range items {
		if it.live == nil {
			continue
		}
		conflicts = append(conflicts, restoreConflict{
			ID: it.f.ID, Name: it.f.Name, Path: displayName(it.f),
			Existing: conflictExisting{ID: it.live.ID, Name: it.live.Name, Size: it.live.Size, CreatedAt: it.live.CreatedAt},
		})
	}
	if !overwrite && len(conflicts) > 0 {
		// Nothing restored: the retry after the prompt sees the
		// same trash.
		return []restoreResult{}, []restoreSkipped{}, []purgeResult{}, conflicts, trashRemaining(0)
	}
	now := time.Now().Unix()
	for _, it := range items {
		f := it.f
		if it.target != f.FolderID {
			store.MoveFile(f.ID, it.target)
		}
		overwrote := ""
		if it.live != nil {
			// The live file is displaced to trash first, so a
			// crash between the two writes leaves both versions
			// in trash — never two live files at one path.
			if err := store.SoftDelete(it.live.ID, now); err != nil {
				failed = append(failed, purgeResult{ID: f.ID, Name: f.Name, Error: err.Error()})
				continue
			}
			overwrote = it.live.ID
		}
		if err := store.Restore(f.ID); err != nil {
			failed = append(failed, purgeResult{ID: f.ID, Name: f.Name, Error: err.Error()})
			continue
		}
		restored = append(restored, restoreResult{ID: f.ID, Name: f.Name, Overwrote: overwrote})
	}
	return restored, skipped, failed, nil, trashRemaining(len(failed))
}

// handleReconcile now does real reconciliation work (serialized by
// reconcileMu, shared with purge-all):
//
//  1. Expire stale intents, recount usage.
//  2. HEAD-check every completed row's object; missing objects are
//     reported, never deleted.
//  3. Physically purge trash older than 7 days via purgeOne, with
//     the full safety sequence and audit entries.
//  4. List every backend's objects; keys no DB row references are
//     orphans — reported only, never auto-deleted.
//  5. Report live files whose folder_id points at a missing folder
//     row ("dangling_folders") — report-only, like missing objects.
func handleReconcile(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || !requireAuth(w, r) {
		return
	}
	// Freeze before taking the mutex: a migration that starts while
	// reconcile runs is refused by the lock, and a reconcile that
	// arrives during a migration is refused here.
	if !requireNotFrozen(w) {
		return
	}
	reconcileMu.Lock()
	defer reconcileMu.Unlock()
	now := time.Now().Unix()
	expired, err := store.ExpireIntents(now)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Redis keeps usage in counters; re-derive them from the rows so
	// any drift self-heals. SQL stores treat this as a no-op.
	store.RecountUsage()

	type missingEntry struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Backend string `json:"backend"`
		Key     string `json:"key"`
	}
	type orphanEntry struct {
		Backend string `json:"backend"`
		Key     string `json:"key"`
	}
	type danglingEntry struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		FolderID string `json:"folder_id"`
	}
	var missing []missingEntry
	var orphans []orphanEntry
	var dangling []danglingEntry
	backends, err := store.ListBackends()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	for _, b := range backends {
		rows, err := store.ListBackendFiles(b.Name)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		known := map[string]bool{}
		for _, f := range rows {
			known[f.ObjKey] = true
			if f.Status != "completed" {
				continue
			}
			ak, sk := backendCreds(b.Name)
			if ak == "" {
				missing = append(missing, missingEntry{ID: f.ID, Name: displayName(f), Backend: b.Name, Key: f.ObjKey})
				continue
			}
			code, _, _, err := signedRequest(ak, sk, "HEAD", b.Endpoint, s3URI(f.Bucket, f.ObjKey), "", b.Region, nil, "")
			if err != nil || code != 200 {
				missing = append(missing, missingEntry{ID: f.ID, Name: displayName(f), Backend: b.Name, Key: f.ObjKey})
			}
		}
		keys, err := listBackendObjects(b)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		for _, k := range keys {
			if !known[k] {
				orphans = append(orphans, orphanEntry{Backend: b.Name, Key: k})
			}
		}
	}
	// Dangling folders: live files whose folder_id points at a
	// folder row that no longer exists. The folder was deleted
	// while the file was in trash (files restore to the root), or a
	// concurrent delete interleaved. Report-only, like missing
	// objects: the files still show at the root, and the next
	// restore or move re-parents them.
	allFolders, err := store.ListAllFolders()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	folderExists := map[string]bool{}
	for _, f := range allFolders {
		folderExists[f.ID] = true
	}
	allFiles, err := store.ListAllFiles()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	for _, f := range allFiles {
		if f.Status != "completed" || f.DeletedAt != nil {
			continue
		}
		if f.FolderID != "" && !folderExists[f.FolderID] {
			dangling = append(dangling, danglingEntry{
				ID: f.ID, Name: displayName(f), FolderID: f.FolderID})
		}
	}
	cands, err := store.TrashCandidates(now - trashRetentionSeconds())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	var purged, purgeFailed []purgeResult
	for _, c := range cands {
		rec, err := purgeOne(r, restEndpoint(r), c.ID)
		if err != nil {
			purgeFailed = append(purgeFailed, purgeResult{ID: c.ID, Name: c.Name, Error: err.Error()})
			continue
		}
		purged = append(purged, purgeResult{ID: rec.ID, Name: rec.Name})
	}
	if missing == nil {
		missing = []missingEntry{}
	}
	if orphans == nil {
		orphans = []orphanEntry{}
	}
	if dangling == nil {
		dangling = []danglingEntry{}
	}
	if purged == nil {
		purged = []purgeResult{}
	}
	if purgeFailed == nil {
		purgeFailed = []purgeResult{}
	}
	recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "reconcile", Result: "ok",
		Detail: fmt.Sprintf(`{"expired_intents":%d,"missing":%d,"orphans":%d,"dangling_folders":%d,"purged":%d,"purge_failed":%d}`,
			expired, len(missing), len(orphans), len(dangling), len(purged), len(purgeFailed))})
	writeJSON(w, http.StatusOK, map[string]any{
		"expired_intents":  expired,
		"missing":          missing,
		"orphans":          orphans,
		"dangling_folders": dangling,
		"purged":           purged,
		"purge_failed":     purgeFailed,
		"note":             fmt.Sprintf("missing objects are reported, never deleted; orphan objects are reported, never auto-deleted; trash older than %d days is physically purged", getSettings().TrashRetentionDays)})
}

// handleAudit serves GET /api/audit?limit=100&action=purge — the
// newest audit entries first. limit defaults to 100, clamped to
// 1..500. Filters (all optional, combined with AND):
//   - action: exact action name (e.g. purge, login, star)
//   - q: case-insensitive substring over action, name (virtual
//     path), detail and error message
//   - backend: exact backend name
//   - result: ok | failed
//   - client: exact derived client label (e.g. floccus, Web界面, curl)
func handleAudit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !requireAuth(w, r) {
		return
	}
	limit := 100
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 500 {
		limit = 500
	}
	entries, err := store.ListAudit(limit, AuditFilter{
		Action:  r.URL.Query().Get("action"),
		Query:   r.URL.Query().Get("q"),
		Backend: r.URL.Query().Get("backend"),
		Result:  r.URL.Query().Get("result"),
		Client:  r.URL.Query().Get("client"),
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if entries == nil {
		entries = []AuditEntry{}
	}
	// total is the real count behind the filter, ignoring the page
	// limit — the UI needs it to page through the audit log.
	total, err := store.CountAudit(AuditFilter{
		Action:  r.URL.Query().Get("action"),
		Query:   r.URL.Query().Get("q"),
		Backend: r.URL.Query().Get("backend"),
		Result:  r.URL.Query().Get("result"),
		Client:  r.URL.Query().Get("client"),
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries, "limit": limit, "total": total})
}

// searchResult is one hit of GET /api/files/search. Path is the
// full virtual path ("照片/2026/a.jpg"); folder_id is the
// containing folder ("" = root), so the UI can open the folder and
// select the item. For files updated_at is the last upload time
// (it equals created_at until the file is overwritten).
type searchResult struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Type      string `json:"type"` // "file" | "folder"
	Backend   string `json:"backend,omitempty"`
	Size      int64  `json:"size"`
	FolderID  string `json:"folder_id"`
	Path      string `json:"path"`
	Starred   bool   `json:"starred"`
	Status    string `json:"status,omitempty"` // files only: completed | deleted
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}

// handleFileSearch serves GET /api/files/search?q=<query>
// (&backend=<name>&starred=true&limit=<n>): a case-insensitive
// substring match on name across ALL files and folders on ALL
// backends, from the metadata store (real data only — never the
// backend buckets). Files in any status that has an object or a
// trash row count (completed + deleted); unfinished intents and
// expired rows do not. A ?backend= filter matches files on that
// backend only and excludes folders (they are backend-independent).
// A ?starred=true|false filter matches only starred / unstarred
// items. An empty q is NOT an error: it returns the most recently
// updated items first (the 最近使用 page, the 已加星标 page with
// ?starred=true, and the search box's empty state all read from
// this); with an empty q, deleted files are excluded. Limit
// defaults to 50, clamped to 1..200.
func handleFileSearch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet || !requireAuth(w, r) {
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	backend := r.URL.Query().Get("backend")
	starredFilter, starredSet := false, false
	if v := r.URL.Query().Get("starred"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil {
			starredFilter, starredSet = b, true
		}
	}
	limit := 50
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 200 {
		limit = 200
	}
	needle := strings.ToLower(q)
	allFolders, err := store.ListAllFolders()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	allFiles, err := store.ListAllFiles()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Folder paths and recursive sizes, in memory (one pass each).
	parentOf := map[string]string{}
	byID := map[string]Folder{}
	for _, f := range allFolders {
		parentOf[f.ID] = f.ParentID
		byID[f.ID] = f
	}
	folderPathOf := func(id string) string {
		var segs []string
		for cur := id; cur != ""; {
			f, ok := byID[cur]
			if !ok {
				break
			}
			segs = append([]string{f.Name}, segs...)
			cur = f.ParentID
		}
		return strings.Join(segs, "/")
	}
	sizes := map[string]int64{}
	for _, f := range allFiles {
		if f.Status != "completed" || f.DeletedAt != nil {
			continue
		}
		for cur := f.FolderID; cur != ""; {
			sizes[cur] += f.Size
			cur = parentOf[cur]
		}
	}
	var out []searchResult
	for _, f := range allFiles {
		if f.Status != "completed" && f.Status != "deleted" {
			continue
		}
		if q == "" && (f.Status == "deleted" || f.DeletedAt != nil) {
			continue
		}
		if backend != "" && f.Backend != backend {
			continue
		}
		if starredSet && f.Starred != starredFilter {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(f.Name), needle) {
			continue
		}
		path := f.Name
		if fp := folderPathOf(f.FolderID); fp != "" {
			path = fp + "/" + f.Name
		}
		out = append(out, searchResult{
			ID: f.ID, Name: f.Name, Type: "file", Backend: f.Backend,
			Size: f.Size, FolderID: f.FolderID, Path: path,
			Starred: f.Starred, Status: f.Status,
			CreatedAt: f.CreatedAt, UpdatedAt: f.UpdatedAt})
	}
	if backend == "" {
		for _, f := range allFolders {
			if starredSet && f.Starred != starredFilter {
				continue
			}
			if q != "" && !strings.Contains(strings.ToLower(f.Name), needle) {
				continue
			}
			out = append(out, searchResult{
				ID: f.ID, Name: f.Name, Type: "folder",
				Size: sizes[f.ID], FolderID: f.ParentID,
				Path: folderPathOf(f.ID), Starred: f.Starred,
				CreatedAt: f.CreatedAt, UpdatedAt: f.UpdatedAt})
		}
	}
	if q == "" {
		// Empty q: most recently updated first (the 最近使用 view).
		sort.Slice(out, func(i, j int) bool {
			if out[i].UpdatedAt != out[j].UpdatedAt {
				return out[i].UpdatedAt > out[j].UpdatedAt
			}
			li, lj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
			if li != lj {
				return li < lj
			}
			return out[i].ID < out[j].ID
		})
	} else {
		sort.Slice(out, func(i, j int) bool {
			li, lj := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
			if li != lj {
				return li < lj
			}
			return out[i].ID < out[j].ID
		})
	}
	if len(out) > limit {
		out = out[:limit]
	}
	if out == nil {
		out = []searchResult{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": out, "q": q, "limit": limit})
}

// readStarredBody parses a {"starred": bool} body for the star
// endpoints. ok=false means the field is missing or not a boolean.
func readStarredBody(r *http.Request) (bool, bool, error) {
	data, err := readBody(r)
	if err != nil {
		return false, false, err
	}
	v, ok := starredFromData(data)
	return v, ok, nil
}

// starredFromData reads the starred flag from an already-parsed
// body (handleFolderByID reads the body once, before its switch).
func starredFromData(data map[string]any) (bool, bool) {
	v, ok := data["starred"].(bool)
	return v, ok
}

// handleFileByID serves /api/files/<id> (DELETE = soft-delete),
// /api/files/<id>/restore (POST), /api/files/<id>/purge (POST =
// permanent delete, trash only), /api/files/<id>/move (POST = move
// to another folder) and /api/files/purge-all (POST = empty the
// trash).
// validateFileName checks a file basename: non-empty, no "/", no
// "." or "..", no NUL. Renaming a file changes only its metadata
// name; the stored object key never changes.
func validateFileName(name string) error {
	if name == "" {
		return errors.New("file name required")
	}
	if strings.ContainsRune(name, 0) {
		return errors.New("file name contains NUL")
	}
	if strings.Contains(name, "/") {
		return errors.New("file name must not contain /")
	}
	if name == ".." || name == "." {
		return errors.New("file name must not be . or ..")
	}
	return nil
}

func handleFileByID(w http.ResponseWriter, r *http.Request) {
	if !requireAuth(w, r) {
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/files/")
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	// GET /api/files/search is a read, not a file id: it must not
	// be blocked by the migration freeze below (file ids are
	// 16-hex, so "search" can never be one).
	if len(parts) == 1 && parts[0] == "search" && r.Method == http.MethodGet {
		handleFileSearch(w, r)
		return
	}
	// Every branch below is a write (purge-all, purge, delete,
	// restore, move, star); there is no GET on this route.
	if !requireNotFrozen(w) {
		return
	}
	// Star a file or a folder: POST /api/files/<id>/star
	// {"starred": true|false}. File ids and folder ids live in
	// different tables, so resolve by trying both.
	if len(parts) == 2 && parts[1] == "star" && r.Method == http.MethodPost {
		fid := parts[0]
		starred, ok, err := readStarredBody(r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "bad json")
			return
		}
		if !ok {
			writeErr(w, http.StatusBadRequest, "starred must be true or false")
			return
		}
		if _, err := store.GetFile(fid); err == nil {
			if err := store.SetFileStarred(fid, starred); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "star", FileID: fid, Result: "ok",
				Detail: fmt.Sprintf(`{"type":"file","starred":%v}`, starred)})
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": true, "id": fid, "type": "file", "starred": starred})
			return
		} else if !errors.Is(err, ErrNotFound) {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if _, err := store.GetFolder(fid); err == nil {
			if err := store.SetFolderStarred(fid, starred); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "star", FileID: fid, Result: "ok",
				Detail: fmt.Sprintf(`{"type":"folder","starred":%v}`, starred)})
			writeJSON(w, http.StatusOK, map[string]any{
				"ok": true, "id": fid, "type": "folder", "starred": starred})
			return
		} else if !errors.Is(err, ErrNotFound) {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeErr(w, http.StatusNotFound, "file or folder not found")
		return
	}
	// Overwrite pre-check for the web UI (v0.14.6): which of these
	// (folder_id, name) targets already hold a live file. The UI
	// calls it before an upload batch, lists the conflicts once,
	// and only uploads the rest when the user cancels. POST
	// /api/files/check-conflicts {"files":[{"folder_id","name"}]}.
	if len(parts) == 1 && parts[0] == "check-conflicts" && r.Method == http.MethodPost {
		data, err := readBody(r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "bad json")
			return
		}
		rawFiles, _ := data["files"].([]any)
		conflicts := []checkConflict{}
		for _, rf := range rawFiles {
			m, _ := rf.(map[string]any)
			if m == nil {
				writeErr(w, http.StatusBadRequest, "files must be [{folder_id, name}]")
				return
			}
			folderID := strings.TrimSpace(strField(m, "folder_id"))
			name := strings.TrimSpace(strField(m, "name"))
			if err := validateFileName(name); err != nil {
				writeErr(w, http.StatusBadRequest, err.Error())
				return
			}
			if folderID != "" {
				if _, err := store.GetFolder(folderID); err != nil {
					writeErr(w, http.StatusBadRequest, "folder not found")
					return
				}
			}
			if live, err := store.LiveFileByPath(folderID, name); err == nil {
				conflicts = append(conflicts, checkConflict{
					FolderID: folderID, Name: name, Path: displayName(live.FileRow),
					Existing: conflictExisting{ID: live.ID, Name: live.Name, Size: live.Size, CreatedAt: live.CreatedAt},
				})
			} else if !errors.Is(err, ErrNotFound) {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"conflicts": conflicts})
		return
	}
	// Empty the trash: purge every trashed file, report per-file
	// outcomes. Serialized with reconcile by the same mutex.
	if len(parts) == 1 && parts[0] == "purge-all" && r.Method == http.MethodPost {
		reconcileMu.Lock()
		purged, failed, remaining := purgeAll(r, restEndpoint(r))
		reconcileMu.Unlock()
		recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "purge-all", Result: "ok",
			Detail: fmt.Sprintf(`{"purged":%d,"failed":%d,"remaining":%d}`, len(purged), len(failed), remaining)})
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "purged": purged, "failed": failed, "remaining": remaining, "has_more": remaining > 0})
		return
	}
	// Restore the whole trash: every trashed file back to completed,
	// dangling folders re-parented to the root. Serialized with
	// reconcile by the same mutex. A target path that already holds
	// a live file is a 409 with the conflict list (nothing
	// restored) unless the body carries {"overwrite": true} — the
	// UI prompts on the 409 and retries with the flag.
	if len(parts) == 1 && parts[0] == "restore-all" && r.Method == http.MethodPost {
		overwrite := false
		if data, err := readBody(r); err == nil {
			if v, ok := data["overwrite"].(bool); ok {
				overwrite = v
			}
		}
		reconcileMu.Lock()
		restored, skipped, failed, conflicts, remaining := restoreAll(overwrite)
		reconcileMu.Unlock()
		if len(conflicts) > 0 {
			recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "restore-all", Result: "failed",
				Error:   "target already has a live file with this name",
				Detail:  fmt.Sprintf(`{"conflicts":%d,"remaining":%d}`, len(conflicts), remaining)})
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":     "some files already exist at their target location",
				"conflicts": conflicts, "remaining": remaining, "has_more": remaining > 0})
			return
		}
		overwritten := 0
		for _, r := range restored {
			if r.Overwrote != "" {
				overwritten++
			}
		}
		recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "restore-all", Result: "ok",
			Detail: fmt.Sprintf(`{"restored":%d,"skipped":%d,"failed":%d,"overwritten":%d,"remaining":%d}`, len(restored), len(skipped), len(failed), overwritten, remaining)})
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "restored": restored, "skipped": skipped, "failed": failed, "remaining": remaining, "has_more": remaining > 0})
		return
	}
	if len(parts) == 2 && parts[1] == "purge" && r.Method == http.MethodPost {
		fid := parts[0]
		// A live file is a 409 up front. A missing row is NOT a 404
		// here: it means the file was already purged (the row is
		// deleted by a successful purge), so purgeOne runs and its
		// ErrNotFound maps to 409 already_purged below.
		if f, err := store.GetFile(fid); err == nil && f.Status != "deleted" {
			writeErr(w, http.StatusConflict, "file is not in trash")
			return
		}
		rec, err := purgeOne(r, restEndpoint(r), fid)
		if err != nil {
			if errors.Is(err, ErrNotFound) || errors.Is(err, ErrWrongState) {
				// Lost the race: re-read to say what happened.
				if _, gerr := store.GetFile(fid); gerr != nil {
					writeJSON(w, http.StatusConflict, map[string]any{
						"error": "already purged", "already_purged": true})
					return
				}
				writeErr(w, http.StatusConflict, "purge no longer applies (state changed)")
				return
			}
			writeErr(w, http.StatusBadGateway, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "file_id": rec.ID, "purged": true})
		return
	}
	if len(parts) == 1 && r.Method == http.MethodDelete {
		fid := parts[0]
		f, err := store.GetFile(fid)
		if err != nil {
			writeErr(w, http.StatusNotFound, "file not found")
			return
		}
		if f.Status == "deleted" {
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "already_deleted": true})
			return
		}
		if err := store.SoftDelete(fid, time.Now().Unix()); err != nil {
			if errors.Is(err, ErrWrongState) {
				writeErr(w, http.StatusConflict, "only completed files can be deleted")
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "delete", FileID: fid, Name: displayName(f.FileRow),
			Backend: f.Backend, ObjKey: f.ObjKey, Result: "ok"})
		writeJSON(w, http.StatusOK, map[string]any{
			"ok": true, "file_id": fid, "trashed": true,
			"note": fmt.Sprintf("remote object kept for %d days; restore via POST /api/files/<id>/restore", getSettings().TrashRetentionDays)})
		return
	}
	if len(parts) == 2 && parts[1] == "restore" && r.Method == http.MethodPost {
		fid := parts[0]
		f, err := store.GetFile(fid)
		if err != nil {
			writeErr(w, http.StatusNotFound, "file not found")
			return
		}
		if f.Status != "deleted" {
			writeErr(w, http.StatusConflict, "file is not in trash")
			return
		}
		overwrite := false
		if data, err := readBody(r); err == nil {
			if v, ok := data["overwrite"].(bool); ok {
				overwrite = v
			}
		}
		// A trashed file whose folder was deleted while it sat in
		// trash comes back to the root: its folder_id would dangle
		// otherwise (folders have no trash state of their own).
		// Resolve the target folder first: the same-name check
		// below must look at the folder the file will actually
		// land in, not the deleted folder it came from — checking
		// the stale folder id let a second live file with the
		// same name appear in root.
		target := f.FolderID
		if target != "" {
			if _, err := store.GetFolder(target); err != nil {
				target = ""
			}
		}
		// Restoring onto a live file at the same path would make
		// two live files (v0.14.6): without {"overwrite": true}
		// it is a 409 with the conflict, and the UI prompts and
		// retries; with it, the live file is displaced to trash
		// first, so the displaced version stays recoverable.
		now := time.Now().Unix()
		overwrote := ""
		if live, err := store.LiveFileByPath(target, f.Name); err == nil && live.ID != fid {
			if !overwrite {
				writeJSON(w, http.StatusConflict, map[string]any{
					"error": "target already has a live file with this name",
					"conflict": map[string]any{
						"file_id": live.ID, "name": live.Name, "size": live.Size,
						"path": displayName(live.FileRow)},
				})
				return
			}
			if err := store.SoftDelete(live.ID, now); err != nil {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
			overwrote = live.ID
		} else if err != nil && !errors.Is(err, ErrNotFound) {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if target != f.FolderID {
			store.MoveFile(fid, target)
		}
		if err := store.Restore(fid); err != nil {
			if errors.Is(err, ErrWrongState) {
				writeErr(w, http.StatusConflict, "file is not in trash")
				return
			}
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		detail := ""
		if overwrote != "" {
			detail = fmt.Sprintf(`{"overwrote":%q}`, overwrote)
		}
		recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "restore", FileID: fid, Name: displayName(f.FileRow),
			Backend: f.Backend, ObjKey: f.ObjKey, Result: "ok", Detail: detail})
		resp := map[string]any{"ok": true, "file_id": fid}
		if overwrote != "" {
			resp["overwrote"] = overwrote
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if len(parts) == 2 && parts[1] == "rename" && r.Method == http.MethodPost {
		fid := parts[0]
		f, err := store.GetFile(fid)
		if err != nil {
			writeErr(w, http.StatusNotFound, "file not found")
			return
		}
		if f.Status != "completed" {
			writeErr(w, http.StatusConflict, "only completed files can be renamed")
			return
		}
		data, err := readBody(r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "bad json")
			return
		}
		name := strings.TrimSpace(strField(data, "name"))
		if err := validateFileName(name); err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		oldName := f.Name
		// Renaming onto a live file at the same path would make
		// two live files (v0.14.6): the rename is a 409 instead.
		if live, err := store.LiveFileByPath(f.FolderID, name); err == nil && live.ID != fid {
			writeErr(w, http.StatusConflict, "a file with this name already exists here")
			return
		} else if err != nil && !errors.Is(err, ErrNotFound) {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if err := store.SetFileFolderAndName(fid, f.FolderID, name); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "file-rename", FileID: fid, Name: displayName(f.FileRow),
			Backend: f.Backend, ObjKey: f.ObjKey, Result: "ok",
			Detail: fmt.Sprintf(`{"old_name":%q,"name":%q}`, oldName, name)})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "file_id": fid, "name": name})
		return
	}
	if len(parts) == 2 && parts[1] == "move" && r.Method == http.MethodPost {
		fid := parts[0]
		f, err := store.GetFile(fid)
		if err != nil {
			writeErr(w, http.StatusNotFound, "file not found")
			return
		}
		data, err := readBody(r)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "bad json")
			return
		}
		folderID := strings.TrimSpace(strField(data, "folder_id"))
		if folderID != "" {
			if _, err := store.GetFolder(folderID); err != nil {
				writeErr(w, http.StatusBadRequest, "target folder not found")
				return
			}
		}
		// Moving a live file onto a live file at the same path
		// would make two live files (v0.14.6): the move is a 409
		// instead. (DAV MOVE is unaffected: it soft-deletes the
		// destination first, like a replace.)
		if f.Status == "completed" {
			if live, err := store.LiveFileByPath(folderID, f.Name); err == nil && live.ID != fid {
				writeErr(w, http.StatusConflict, "a file with this name already exists in the target folder")
				return
			} else if err != nil && !errors.Is(err, ErrNotFound) {
				writeErr(w, http.StatusInternalServerError, err.Error())
				return
			}
		}
		applied, err := store.MoveFile(fid, folderID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if !applied {
			// Lost a race with another move: re-read to report.
			if _, err := store.GetFile(fid); err != nil {
				writeErr(w, http.StatusNotFound, "file not found")
				return
			}
			writeErr(w, http.StatusConflict, "file was moved concurrently; retry")
			return
		}
		recordAuditReq(r, restEndpoint(r), AuditEntry{Action: "file-move", FileID: fid, Name: displayName(f.FileRow),
			Backend: f.Backend, ObjKey: f.ObjKey, Result: "ok",
			Detail: fmt.Sprintf(`{"old_folder_id":%q,"folder_id":%q}`, f.FolderID, folderID)})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "file_id": fid, "folder_id": folderID})
		return
	}
	writeErr(w, http.StatusNotFound, "not found")
}
