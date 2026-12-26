// WebDAV (v0.6.0) — native DAV mount inside the freepool binary,
// sharing the store, audit system and settings with the REST API.
//
// Mounted at the fixed path /dav (v0.6.2: not user-configurable)
// on the existing host, e.g. https://files.xpro.wang/dav/. No new subdomain.
//
// Design notes (see MVP-DESIGN.md for the full spec):
//   - Folders are metadata entities (v0.5.0); DAV paths resolve
//     through GetFolderByParentAndName, files by (folder_id, name),
//     newest completed row wins when duplicates exist.
//   - PUT never auto-creates intermediate folders: missing parent
//     is 409, like the REST API's folder_id requirement.
//   - Relay PUT (default) streams the body through FreePool to the
//     backend with the shared intent -> PUT -> complete flow. The
//     upload is signed with UNSIGNED-PAYLOAD so the body streams
//     without buffering (both U3 and pool-agent accept it; see
//     pool-agent/verify.go and s3.go).
//   - PUT always relays through FreePool (v0.9.2: redirect mode
//     removed): the body streams to the backend with the shared
//     intent -> PUT -> complete flow. Redirecting a PUT with 307
//     broke real clients — floccus aborts the whole sync with
//     E033 (redirect detected) on its lock-file PUT, and Finder
//     does not resend the body on a 307 — so there is no redirect
//     path anymore. A REST client that PUT directly to a presigned
//     URL without calling /complete is still published lazily on
//     next DAV access (see davLazyComplete).
//   - Locks are in-memory only: they do not survive a restart.
//     That is the documented v1 limit.
//   - Dead properties live in the dav_props table / Redis hash
//     (Store.SetProp et al.), keyed by file id or folder id
//     ("" = the root collection).
//   - GET on a collection renders a plain HTML directory listing
//     (v0.6.3): browsers speak GET, not PROPFIND, so opening /dav/
//     in a browser used to hit 405 "GET on a collection is not
//     supported". Folder links open the sub-collection, file links
//     download through the normal GET flow (302 to presigned URL,
//     except files under 100 MiB, which are relayed — see
//     davRelayDownloadThreshold — because floccus treats any 3xx
//     as E033).
//   - XML bodies are capped at 1 MiB and rejected when they
//     contain <!DOCTYPE or <!ENTITY (XXE/entity-expansion guard;
//     Go's encoding/xml never fetches external entities either).
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// davMaxXMLBody caps PROPFIND/PROPPATCH/LOCK request bodies.
const davMaxXMLBody = 1 << 20

// davRealm is the Basic-auth realm shown to clients.
const davRealm = "FreePool WebDAV"

// davNotFound is the sentinel for "no such DAV resource".
var davNotFound = errors.New("not found")

// ---------------------------------------------------------------------------
// locks
// ---------------------------------------------------------------------------

// davLock is one exclusive write lock. Depth "infinity" covers the
// whole subtree; "0" covers only the locked resource itself.
type davLock struct {
	Token     string
	Path      string // virtual path, e.g. "/a/b.txt" ("" = root)
	Depth     string // "0" or "infinity"
	Owner     string
	ExpiresAt time.Time
}

// davLockStore is the in-memory lock table. Locks do not survive a
// restart (documented v1 limit); expired locks are dropped lazily
// on every lock operation.
type davLockStore struct {
	mu      sync.Mutex
	byToken map[string]*davLock
}

var davLocks = &davLockStore{byToken: map[string]*davLock{}}

// davLocksReset clears all locks. Tests only.
func davLocksReset() {
	davLocks.mu.Lock()
	defer davLocks.mu.Unlock()
	davLocks.byToken = map[string]*davLock{}
}

func (s *davLockStore) cleanupLocked() {
	now := time.Now()
	for tok, l := range s.byToken {
		if !l.ExpiresAt.After(now) {
			delete(s.byToken, tok)
		}
	}
}

// acquire creates a lock, or reports the conflicting lock. A refresh
// (same token presented for the same path) is handled by refresh().
func (s *davLockStore) acquire(path, depth, owner string, timeout time.Duration) (*davLock, *davLock) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cleanupLocked()
	if c := s.conflictingLocked(path, depth); c != nil {
		return nil, c
	}
	b := make([]byte, 16)
	rand.Read(b)
	l := &davLock{
		Token:     "opaquelocktoken:" + hex.EncodeToString(b),
		Path:      path,
		Depth:     depth,
		Owner:     owner,
		ExpiresAt: time.Now().Add(timeout),
	}
	s.byToken[l.Token] = l
	return l, nil
}

// refresh extends a lock's expiry. ok=false when the token is unknown.
func (s *davLockStore) refresh(token string, timeout time.Duration) (*davLock, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cleanupLocked()
	l, ok := s.byToken[token]
	if !ok {
		return nil, false
	}
	l.ExpiresAt = time.Now().Add(timeout)
	return l, true
}

// release drops a lock. ok=false when the token is unknown.
func (s *davLockStore) release(token string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cleanupLocked()
	if _, ok := s.byToken[token]; !ok {
		return false
	}
	delete(s.byToken, token)
	return true
}

// get returns a live lock by token.
func (s *davLockStore) get(token string) (*davLock, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cleanupLocked()
	l, ok := s.byToken[token]
	return l, ok
}

// locksOn returns the live locks directly on a path.
func (s *davLockStore) locksOn(path string) []*davLock {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cleanupLocked()
	var out []*davLock
	for _, l := range s.byToken {
		if l.Path == path {
			out = append(out, l)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Token < out[j].Token })
	return out
}

// conflictingLocked reports a lock that would block a NEW lock on
// path with depth: any lock on the path itself, any infinity lock
// on an ancestor, and (for a depth-infinity lock) any lock in the
// subtree. Caller must hold s.mu (acquire does).
func (s *davLockStore) conflictingLocked(path, depth string) *davLock {
	for _, l := range s.byToken {
		if l.Path == path {
			return l
		}
		if l.Depth == "infinity" && davIsAncestor(l.Path, path) {
			return l
		}
		if depth == "infinity" && davIsAncestor(path, l.Path) {
			return l
		}
	}
	return nil
}

// lockedBy reports the lock blocking a WRITE to path, if any:
// a lock on the path itself, an infinity lock on an ancestor, or
// (when descendants matter — DELETE/MOVE of a collection) any lock
// in the subtree. hasToken reports whether the request presented a
// token that unlocks the resource (the If header): a presented
// token that matches the blocking lock lifts the block.
func (s *davLockStore) lockedBy(path string, includeDescendants bool, hasToken func(string) bool) *davLock {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cleanupLocked()
	for _, l := range s.byToken {
		if hasToken != nil && hasToken(l.Token) {
			continue
		}
		if l.Path == path {
			return l
		}
		if l.Depth == "infinity" && davIsAncestor(l.Path, path) {
			return l
		}
		if includeDescendants && davIsAncestor(path, l.Path) {
			return l
		}
	}
	return nil
}

// davIsAncestor reports whether ancestor is a strict ancestor of
// path (both virtual paths, "" = root, which is an ancestor of
// everything except itself).
func davIsAncestor(ancestor, path string) bool {
	if ancestor == path {
		return false
	}
	if ancestor == "" {
		return true
	}
	return strings.HasPrefix(path, ancestor+"/")
}

// davLockTimeout parses a Timeout header ("Second-N" or
// "Infinite") into a duration, clamped to the configured lock
// timeout. An unparseable header yields the configured default.
func davLockTimeout(header string, def time.Duration) time.Duration {
	for _, part := range strings.Split(header, ",") {
		part = strings.TrimSpace(part)
		if strings.EqualFold(part, "Infinite") {
			return def
		}
		if strings.HasPrefix(part, "Second-") {
			if n, err := strconv.ParseInt(strings.TrimPrefix(part, "Second-"), 10, 64); err == nil && n > 0 {
				d := time.Duration(n) * time.Second
				if d > def {
					return def
				}
				return d
			}
		}
	}
	return def
}

// ---------------------------------------------------------------------------
// If header
// ---------------------------------------------------------------------------

// davIfCondition is one condition inside a parenthesised group:
// either a lock-token condition or an etag condition, optionally
// negated with Not.
type davIfCondition struct {
	token string // opaquelocktoken:... ("" for an etag condition)
	etag  string // etag value without quotes ("" for a token condition)
	not   bool
}

// davParseIf parses an If header into groups; conditions inside a
// group are ANDed, groups are ORed. Resource tags (<uri> before a
// group) are accepted and ignored — DAV paths here are always the
// request target. Returns nil groups for an empty header (no
// condition). Unparseable input yields a single group with a
// condition that never matches (fail closed).
func davParseIf(header string) [][]davIfCondition {
	header = strings.TrimSpace(header)
	if header == "" {
		return nil
	}
	var groups [][]davIfCondition
	i := 0
	for i < len(header) {
		// Skip whitespace and resource tags <...>.
		for i < len(header) && (header[i] == ' ' || header[i] == '\t') {
			i++
		}
		if i >= len(header) {
			break
		}
		if header[i] == '<' {
			end := strings.IndexByte(header[i:], '>')
			if end < 0 {
				return [][]davIfCondition{{{token: "DAV:no-lock"}}}
			}
			i += end + 1
			continue
		}
		if header[i] != '(' {
			return [][]davIfCondition{{{token: "DAV:no-lock"}}}
		}
		end := strings.IndexByte(header[i:], ')')
		if end < 0 {
			return [][]davIfCondition{{{token: "DAV:no-lock"}}}
		}
		inner := strings.TrimSpace(header[i+1 : i+end])
		i += end + 1
		var group []davIfCondition
		// "Not" applies to the token that follows it.
		neg := false
		for _, tok := range strings.Fields(inner) {
			if strings.EqualFold(tok, "Not") {
				neg = true
				continue
			}
			c := davIfCondition{not: neg}
			neg = false
			if strings.HasPrefix(tok, "<") && strings.HasSuffix(tok, ">") {
				c.token = tok[1 : len(tok)-1]
			} else if strings.HasPrefix(tok, "[") && strings.HasSuffix(tok, "]") {
				c.etag = strings.Trim(tok[1:len(tok)-1], `"`)
				c.etag = strings.TrimPrefix(c.etag, "W/")
				c.etag = strings.Trim(c.etag, `"`)
			} else {
				c.token = tok
			}
			group = append(group, c)
		}
		groups = append(groups, group)
	}
	return groups
}

// davEvalIf reports whether the request's If header is satisfied.
// targetEtag is the etag of the resource being written ("" when
// unknown — etag conditions then fail). hasLock reports whether the
// given token is a live lock covering the target.
func davEvalIf(header, targetEtag string, hasLock func(string) bool) bool {
	groups := davParseIf(header)
	if groups == nil {
		return true
	}
	for _, group := range groups {
		ok := true
		for _, c := range group {
			var match bool
			switch {
			case c.token != "":
				if c.token == "DAV:no-lock" {
					match = false
				} else {
					match = hasLock(c.token)
				}
			case c.etag != "":
				match = targetEtag != "" && c.etag == targetEtag
			default:
				match = false
			}
			if c.not {
				match = !match
			}
			if !match {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// davPresentedTokens extracts the lock tokens named in the If
// header (used to lift a lock block for PUT/DELETE/MOVE).
func davPresentedTokens(header string) map[string]bool {
	out := map[string]bool{}
	for _, group := range davParseIf(header) {
		for _, c := range group {
			if c.token != "" {
				out[c.token] = true
			}
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// path parsing and resolution
// ---------------------------------------------------------------------------

// davParsedPath is a DAV request path split into segments.
type davParsedPath struct {
	segments      []string
	trailingSlash bool
}

// davParsePath splits an escaped DAV path (after the mount prefix)
// into segments, unescaping each one. %2F inside a segment stays a
// literal slash in the name, never a separator. It rejects empty
// interior segments, "." / ".." after unescaping, and NUL.
func davParsePath(rest string) (davParsedPath, error) {
	var p davParsedPath
	rest = strings.TrimPrefix(rest, "/")
	if rest == "" {
		return p, nil
	}
	if strings.HasSuffix(rest, "/") {
		p.trailingSlash = true
		rest = strings.TrimSuffix(rest, "/")
		if rest == "" {
			return p, nil
		}
	}
	for _, raw := range strings.Split(rest, "/") {
		if raw == "" {
			return p, fmt.Errorf("empty path segment")
		}
		seg, err := url.PathUnescape(raw)
		if err != nil {
			return p, fmt.Errorf("bad percent-encoding in path segment %q", raw)
		}
		if seg == "" || seg == "." || seg == ".." || strings.ContainsRune(seg, 0) {
			return p, fmt.Errorf("invalid path segment %q", seg)
		}
		p.segments = append(p.segments, seg)
	}
	return p, nil
}

// davTarget is a resolved DAV path.
type davTarget struct {
	isRoot   bool
	isFile   bool
	folder   *Folder     // set when a folder (nil for root)
	file     *fileRecord // set when a file
	folderID string      // folder id when a folder ("" = root); parent folder id when a file
	name     string      // basename (file) or folder name
	vpath    string      // display path, e.g. "/a/b.txt"
}

func (t *davTarget) ownerType() string {
	if t.isFile {
		return "file"
	}
	return "folder"
}

func (t *davTarget) ownerID() string {
	if t.isFile {
		return t.file.ID
	}
	if t.folder == nil {
		return ""
	}
	return t.folder.ID
}

// davNewestCompletedFile returns the newest completed file with the
// given (folder_id, name), or nil. Duplicate completed names can
// coexist in the metadata model; DAV paths pick the newest.
func davNewestCompletedFile(folderID, name string) (*fileRecord, error) {
	all, err := store.ListAllFiles()
	if err != nil {
		return nil, err
	}
	var best *fileRecord
	for _, f := range all {
		if f.FolderID != folderID || f.Name != name || f.Status != "completed" {
			continue
		}
		fr := f
		if best == nil || fr.CreatedAt > best.CreatedAt ||
			(fr.CreatedAt == best.CreatedAt && fr.ID > best.ID) {
			c := fr
			best = &fileRecord{FileRow: c}
		}
	}
	return best, nil
}

// davLazyComplete publishes a direct upload that was never
// completed: if no completed file exists at (folderID, name) but an
// unexpired initiated row does, HEAD-check the backend object and
// complete it in place. This covers REST API intents whose client
// PUT to the presigned URL but never called /complete — the upload
// becomes visible on next DAV access instead of being swept as an
// expired intent. With row reuse (v0.14.6) the initiated row IS the
// live row, so there is normally no older completed file; the
// soft-delete below only fires for duplicate rows created before
// v0.14.6, when an upload still made a second row.
func davLazyComplete(folderID, name string) (*fileRecord, error) {
	all, err := store.ListAllFiles()
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	var best *fileRecord
	for _, f := range all {
		if f.FolderID != folderID || f.Name != name || f.Status != "initiated" {
			continue
		}
		// ListAllFiles rows carry no lease; fetch the full row to
		// check expiry (an expired intent must never publish).
		fr, err := store.GetFile(f.ID)
		if err != nil {
			continue
		}
		if fr.ExpiresAt == nil || *fr.ExpiresAt < now {
			continue
		}
		if best == nil || fr.CreatedAt > best.CreatedAt {
			best = fr
		}
	}
	if best == nil {
		return nil, nil
	}
	if verifyOnCompleteEnabled() {
		b, err := store.BackendByName(best.Backend)
		if err != nil {
			return nil, err
		}
		ak, sk := backendCreds(best.Backend)
		code, headers, _, err := signedRequest(ak, sk, "HEAD", b.Endpoint, s3URI(best.Bucket, best.ObjKey), "", b.Region, nil, "")
		if err != nil || code != 200 {
			return nil, nil
		}
		if cl := headers.Get("Content-Length"); cl != "" {
			if n, _ := strconv.ParseInt(cl, 10, 64); n != best.Size {
				return nil, nil
			}
		}
	}
	// No request in scope here (davResolve has none): the entry
	// is written without source fields, like the migration worker.
	if _, ierr := completeUpload(nil, "", best.ID); ierr != nil {
		return nil, nil
	}
	// Overwrite: an older completed file at this path is trashed.
	if old, err := davNewestCompletedFile(folderID, name); err == nil && old != nil && old.ID != best.ID {
		store.SoftDelete(old.ID, now)
	}
	f, err := store.GetFile(best.ID)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// davResolve resolves DAV path segments to a target. A trailing
// slash means the path names a collection: a file of that name
// does not match. Missing resources return davNotFound.
func davResolve(segs []string, trailingSlash bool) (*davTarget, error) {
	vpath := "/" + strings.Join(segs, "/")
	if len(segs) == 0 {
		return &davTarget{isRoot: true, folderID: "", vpath: "/"}, nil
	}
	parentID := ""
	for i, seg := range segs {
		last := i == len(segs)-1
		folder, err := store.GetFolderByParentAndName(parentID, seg)
		if err == nil {
			if last {
				if trailingSlash {
					return &davTarget{folder: folder, folderID: folder.ID, name: seg, vpath: vpath}, nil
				}
				// A folder and a file may share a name; the folder
				// wins for PROPFIND/GET, so the path is the folder.
				return &davTarget{folder: folder, folderID: folder.ID, name: seg, vpath: vpath}, nil
			}
			parentID = folder.ID
			continue
		}
		if !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		if !last {
			return nil, davNotFound
		}
		if trailingSlash {
			return nil, davNotFound
		}
		f, err := davNewestCompletedFile(parentID, seg)
		if err != nil {
			return nil, err
		}
		if f == nil {
			f, err = davLazyComplete(parentID, seg)
			if err != nil {
				return nil, err
			}
			if f == nil {
				return nil, davNotFound
			}
		}
		return &davTarget{isFile: true, file: f, folderID: parentID, name: seg, vpath: vpath}, nil
	}
	return nil, davNotFound
}

// davResolveParent resolves all but the last segment to a folder
// id ("" = root). Missing intermediate folders return davNotFound.
func davResolveParent(segs []string) (string, error) {
	if len(segs) <= 1 {
		return "", nil
	}
	parentID := ""
	for _, seg := range segs[:len(segs)-1] {
		folder, err := store.GetFolderByParentAndName(parentID, seg)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return "", davNotFound
			}
			return "", err
		}
		parentID = folder.ID
	}
	return parentID, nil
}

// davEtag is the etag of a target: sha256-based for files, id-based
// for folders.
func davEtag(t *davTarget) string {
	if t.isFile {
		if t.file.SHA256 != "" {
			return `"` + t.file.SHA256 + `"`
		}
		return fmt.Sprintf(`"%s-%d"`, t.file.ID, t.file.Version)
	}
	if t.folder != nil {
		return fmt.Sprintf(`"%s-%d"`, t.folder.ID, t.folder.UpdatedAt)
	}
	return `"root"`
}

// ---------------------------------------------------------------------------
// auth and entry point
// ---------------------------------------------------------------------------

// davAuthenticate checks, in order: Basic auth against the DAV
// username/password (constant-time), the Bearer API token, and the
// OAuth session cookie.
func davAuthenticate(r *http.Request, st Settings) bool {
	if user, pass, ok := r.BasicAuth(); ok && st.DavUsername != "" {
		if subtle.ConstantTimeCompare([]byte(user), []byte(st.DavUsername)) == 1 &&
			subtle.ConstantTimeCompare([]byte(pass), []byte(st.DavPassword)) == 1 {
			return true
		}
	}
	if authed(r) {
		return true
	}
	if _, _, ok := authedSession(r); ok {
		return true
	}
	return false
}

// davError writes a plain-text DAV error. 401 adds the Basic
// challenge.
func davError(w http.ResponseWriter, code int, msg string) {
	if code == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Basic realm="`+davRealm+`"`)
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(code)
	fmt.Fprint(w, msg)
}

// davPrefix is the fixed WebDAV mount path (v0.6.2): /dav, not
// user-configurable. The mount is a plain URL prefix under the
// existing host; /dav/ is the WebDAV root.
const davPrefix = "/dav"

// handleDav is the WebDAV entry point, mounted at /dav and /dav/
// (see main.go). When DAV is disabled it is a clean 404, like any
// unmapped path.
func handleDav(w http.ResponseWriter, r *http.Request) {
	// Never cacheable: a cached 302/206 would serve stale redirects
	// or byte ranges, and an intermediate cache that "fetches the
	// full object" for a Range request would drop Range and turn
	// the request into a plain GET -> 302 here.
	w.Header().Set("Cache-Control", "no-store")
	st := getSettings()
	if !st.DavEnabled {
		http.NotFound(w, r)
		return
	}
	prefix := davPrefix
	escaped := r.URL.EscapedPath()
	if !strings.HasPrefix(escaped, prefix) {
		http.NotFound(w, r)
		return
	}
	rest := strings.TrimPrefix(escaped, prefix)
	parsed, err := davParsePath(rest)
	if err != nil {
		davError(w, http.StatusBadRequest, err.Error())
		return
	}
	if !davAuthenticate(r, st) {
		davError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	// WebDAV mutations are frozen while a migration runs (the same
	// 503 as the JSON API, in DAV error form). UNLOCK stays allowed
	// — releasing a lock never changes a file — and reads
	// (OPTIONS/PROPFIND/GET/HEAD) are unaffected.
	switch r.Method {
	case "PUT", "DELETE", "MKCOL", "MOVE", "COPY", "LOCK", "PROPPATCH":
		if id, ok := freezeActive(); ok {
			davError(w, http.StatusServiceUnavailable, "migration in progress, read-only (job "+id+")")
			return
		}
	}
	switch r.Method {
	case "OPTIONS":
		davHandleOptions(w, r, parsed)
	case "PROPFIND":
		davHandlePropfind(w, r, parsed, st)
	case "GET":
		davHandleGet(w, r, parsed, st, false)
	case "HEAD":
		davHandleGet(w, r, parsed, st, true)
	case "PUT":
		davHandlePut(w, r, parsed, st)
	case "DELETE":
		davHandleDelete(w, r, parsed, st)
	case "MKCOL":
		davHandleMkcol(w, r, parsed, st)
	case "MOVE":
		davHandleMove(w, r, parsed, st, false)
	case "COPY":
		davHandleMove(w, r, parsed, st, true)
	case "LOCK":
		davHandleLock(w, r, parsed, st)
	case "UNLOCK":
		davHandleUnlock(w, r, parsed, st)
	case "PROPPATCH":
		davHandleProppatch(w, r, parsed, st)
	default:
		davError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func davHandleOptions(w http.ResponseWriter, r *http.Request, p davParsedPath) {
	w.Header().Set("DAV", "1, 2")
	w.Header().Set("Allow", "OPTIONS, PROPFIND, GET, HEAD, PUT, DELETE, MKCOL, MOVE, COPY, LOCK, UNLOCK, PROPPATCH")
	w.Header().Set("MS-Author-Via", "DAV")
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusOK)
}

// davCheckLock enforces locks on a write to path: 423 when a
// blocking lock exists and the request's If header does not present
// its token. includeDescendants is true for collection deletes and
// moves (a lock anywhere in the subtree blocks them).
func davCheckLock(w http.ResponseWriter, r *http.Request, path string, includeDescendants bool) bool {
	presented := davPresentedTokens(r.Header.Get("If"))
	hasToken := func(tok string) bool { return presented[tok] }
	if l := davLocks.lockedBy(path, includeDescendants, hasToken); l != nil {
		davError(w, 423, "locked by "+l.Token)
		return false
	}
	return true
}

// davCheckIf enforces the If header against the target's etag and
// live locks: 412 when the condition fails.
func davCheckIf(w http.ResponseWriter, r *http.Request, t *davTarget) bool {
	hdr := r.Header.Get("If")
	if hdr == "" {
		return true
	}
	hasLock := func(tok string) bool {
		_, ok := davLocks.get(tok)
		return ok
	}
	if !davEvalIf(hdr, davEtag(t), hasLock) {
		davError(w, http.StatusPreconditionFailed, "If header precondition failed")
		return false
	}
	return true
}

// ---------------------------------------------------------------------------
// PROPFIND
// ---------------------------------------------------------------------------

// xNode is a generic XML element tree for PROPFIND / PROPPATCH /
// LOCK request bodies. Namespace matching is by local name only:
// clients vary the prefix, the DAV namespace URL is always "DAV:".
type xNode struct {
	XMLName  xml.Name
	Attrs    []xml.Attr `xml:",any,attr"`
	Children []*xNode   `xml:",any"`
	Text     string     `xml:",chardata"`
}

func (n *xNode) child(local string) *xNode {
	for _, c := range n.Children {
		if c.XMLName.Local == local {
			return c
		}
	}
	return nil
}

// davReadXMLBody reads a DAV XML request body, capped, with the
// XXE/entity-expansion guard: any DOCTYPE or ENTITY declaration is
// rejected before parsing (Go's encoding/xml never fetches external
// entities, but the explicit check makes the policy visible).
func davReadXMLBody(r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, davMaxXMLBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > davMaxXMLBody {
		return nil, fmt.Errorf("request body too large")
	}
	lower := bytes.ToLower(body)
	if bytes.Contains(lower, []byte("<!doctype")) || bytes.Contains(lower, []byte("<!entity")) {
		return nil, fmt.Errorf("DOCTYPE/ENTITY declarations are not allowed")
	}
	return body, nil
}

func davParseXML(body []byte) (*xNode, error) {
	var root xNode
	dec := xml.NewDecoder(bytes.NewReader(body))
	dec.Strict = true
	if err := dec.Decode(&root); err != nil {
		return nil, err
	}
	return &root, nil
}

// davClark splits a Clark-notation name "{namespace}local" into its
// parts.
func davClark(name string) (ns, local string, ok bool) {
	if !strings.HasPrefix(name, "{") {
		return "", name, false
	}
	end := strings.Index(name, "}")
	if end < 0 {
		return "", name, false
	}
	return name[1:end], name[end+1:], true
}

// davPropName renders a requested property name as it appears in a
// PROPFIND <prop> element: Clark notation for namespaced props,
// the bare local name for DAV: props.
func davPropName(n xml.Name) string {
	if n.Space == "" || n.Space == "DAV:" {
		return n.Local
	}
	return "{" + n.Space + "}" + n.Local
}

// davPropRequest describes one property a PROPFIND asked for.
type davPropRequest struct {
	name  string // Clark notation, or bare local name for DAV: props
	ns    string
	local string
}

// davLiveProp is a known live property with a value renderer.
type davLiveProp struct {
	ns, local string
	// render returns the inner XML of the property value, or "" when
	// the property does not apply to this resource (it is then
	// omitted from allprop, and 404 in a prop request).
	render func(t *davTarget, st Settings) string
}

func davLiveProps() []davLiveProp {
	esc := func(s string) string {
		var b strings.Builder
		xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	httpTime := func(ts int64) string {
		return time.Unix(ts, 0).UTC().Format(http.TimeFormat)
	}
	isoTime := func(ts int64) string {
		return time.Unix(ts, 0).UTC().Format("2006-01-02T15:04:05Z")
	}
	return []davLiveProp{
		{ns: "DAV:", local: "displayname", render: func(t *davTarget, st Settings) string {
			if t.isRoot {
				return esc("FreePool")
			}
			return esc(t.name)
		}},
		{ns: "DAV:", local: "resourcetype", render: func(t *davTarget, st Settings) string {
			if t.isFile {
				return ""
			}
			return "<D:collection/>"
		}},
		{ns: "DAV:", local: "getcontentlength", render: func(t *davTarget, st Settings) string {
			if !t.isFile {
				return ""
			}
			return strconv.FormatInt(t.file.Size, 10)
		}},
		{ns: "DAV:", local: "getcontenttype", render: func(t *davTarget, st Settings) string {
			if !t.isFile {
				return ""
			}
			return esc(davGuessContentType(t.file.Name, t.file.ContentType))
		}},
		{ns: "DAV:", local: "getlastmodified", render: func(t *davTarget, st Settings) string {
			if t.isFile {
				return esc(httpTime(t.file.CreatedAt))
			}
			if t.folder != nil {
				return esc(httpTime(t.folder.UpdatedAt))
			}
			return esc(httpTime(time.Now().Unix()))
		}},
		{ns: "DAV:", local: "creationdate", render: func(t *davTarget, st Settings) string {
			if t.isFile {
				return esc(isoTime(t.file.CreatedAt))
			}
			if t.folder != nil {
				return esc(isoTime(t.folder.CreatedAt))
			}
			return esc(isoTime(time.Now().Unix()))
		}},
		{ns: "DAV:", local: "getetag", render: func(t *davTarget, st Settings) string {
			// Not escaped: an etag is quotes + hex/id/digits only,
			// and quotes are legal unescaped in element content.
			return davEtag(t)
		}},
		{ns: "DAV:", local: "supportedlock", render: func(t *davTarget, st Settings) string {
			return "<D:lockentry><D:lockscope><D:exclusive/></D:lockscope><D:locktype><D:write/></D:locktype></D:lockentry>"
		}},
		{ns: "DAV:", local: "lockdiscovery", render: func(t *davTarget, st Settings) string {
			return davLockDiscoveryXML(t.vpath)
		}},
	}
}

// davLockDiscoveryXML renders the <lockdiscovery> value (inner XML)
// for the live locks on a path.
func davLockDiscoveryXML(vpath string) string {
	var b strings.Builder
	for _, l := range davLocks.locksOn(vpath) {
		b.WriteString("<D:activelock><D:locktype><D:write/></D:locktype>" +
			"<D:lockscope><D:exclusive/></D:lockscope>" +
			"<D:depth>" + l.Depth + "</D:depth>" +
			"<D:owner>" + xmlEscape(l.Owner) + "</D:owner>" +
			"<D:timeout>Second-" + strconv.FormatInt(int64(time.Until(l.ExpiresAt)/time.Second), 10) + "</D:timeout>" +
			"<D:locktoken><D:href>" + xmlEscape(l.Token) + "</D:href></D:locktoken>" +
			"<D:lockroot><D:href>" + xmlEscape(l.Path) + "</D:href></D:lockroot></D:activelock>")
	}
	return b.String()
}

func xmlEscape(s string) string {
	var b strings.Builder
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

// davGuessContentType returns the stored content type, or a guess
// from the file extension, or application/octet-stream.
func davGuessContentType(name, stored string) string {
	if stored != "" {
		return stored
	}
	if ct := mime.TypeByExtension(filepath.Ext(name)); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

// davHref renders a DAV href: the mount prefix plus each path
// segment percent-encoded.
func davHref(prefix string, segs []string) string {
	var b strings.Builder
	b.WriteString(prefix)
	if len(segs) == 0 {
		b.WriteString("/")
		return b.String()
	}
	for _, s := range segs {
		b.WriteString("/")
		b.WriteString(encodeSegment(s))
	}
	return b.String()
}

// davPropElement renders one property element in a multistatus
// response. ns is "" or "DAV:" for live props (rendered with the
// D: prefix); other namespaces get a generated prefix declared on
// the element itself.
func davPropElement(ns, local, inner string, nsIndex map[string]string, nsCounter *int) string {
	if ns == "" || ns == "DAV:" {
		return "<D:" + local + ">" + inner + "</D:" + local + ">"
	}
	pfx, ok := nsIndex[ns]
	if !ok {
		*nsCounter++
		pfx = fmt.Sprintf("ns%d", *nsCounter)
		nsIndex[ns] = pfx
	}
	return "<" + pfx + ":" + local + " xmlns:" + pfx + `="` + xmlEscape(ns) + `">` + inner + "</" + pfx + ":" + local + ">"
}

// davPropstat renders one <propstat> block for a resource: the
// given properties (name -> inner XML) at the given status.
func davPropstat(props map[string]string, status string, nsIndex map[string]string, nsCounter *int) string {
	var b strings.Builder
	b.WriteString("<D:propstat><D:prop>")
	names := make([]string, 0, len(props))
	for n := range props {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		ns, local, _ := davClark(n)
		b.WriteString(davPropElement(ns, local, props[n], nsIndex, nsCounter))
	}
	b.WriteString("</D:prop><D:status>" + status + "</D:status></D:propstat>")
	return b.String()
}

// davResponse renders one <response> block for a target.
func davResponse(prefix string, t *davTarget, st Settings, mode string, requested []davPropRequest) string {
	var b strings.Builder
	b.WriteString("<D:response><D:href>" + xmlEscape(davHref(prefix, davPathSegments(t))) + "</D:href>")
	nsIndex := map[string]string{}
	nsCounter := 0
	live := davLiveProps()
	dead, _ := store.GetProps(t.ownerType(), t.ownerID())
	switch mode {
	case "propname":
		// Names only: every live property that applies, plus every
		// stored dead property, as empty elements.
		var names []string
		for _, p := range live {
			if p.render(t, st) != "" || p.local == "resourcetype" || p.local == "lockdiscovery" {
				names = append(names, "{"+p.ns+"}"+p.local)
			}
		}
		for n := range dead {
			names = append(names, n)
		}
		sort.Strings(names)
		b.WriteString("<D:propstat><D:prop>")
		for _, n := range names {
			ns, local, _ := davClark(n)
			b.WriteString(davPropElement(ns, local, "", nsIndex, &nsCounter))
		}
		b.WriteString("</D:prop><D:status>HTTP/1.1 200 OK</D:status></D:propstat>")
	default:
		// "allprop" (default) and "prop": collect the 200 props
		// and the 404 props separately.
		okProps := map[string]string{}
		var missing []string
		addLive := func(p davLiveProp) {
			v := p.render(t, st)
			if p.local == "resourcetype" || p.local == "lockdiscovery" {
				okProps["{"+p.ns+"}"+p.local] = v
				return
			}
			if v != "" {
				okProps["{"+p.ns+"}"+p.local] = v
			}
		}
		if mode == "allprop" {
			for _, p := range live {
				addLive(p)
			}
			for n, v := range dead {
				okProps[n] = v
			}
		} else {
			for _, req := range requested {
				found := false
				for _, p := range live {
					if p.ns == req.ns && p.local == req.local {
						v := p.render(t, st)
						if v != "" || p.local == "resourcetype" || p.local == "lockdiscovery" {
							okProps[req.name] = v
						} else {
							missing = append(missing, req.name)
						}
						found = true
						break
					}
				}
				if found {
					continue
				}
				if v, ok := dead[req.name]; ok {
					okProps[req.name] = v
					continue
				}
				missing = append(missing, req.name)
			}
		}
		b.WriteString(davPropstat(okProps, "HTTP/1.1 200 OK", nsIndex, &nsCounter))
		if len(missing) > 0 {
			missProps := map[string]string{}
			for _, n := range missing {
				missProps[n] = ""
			}
			b.WriteString(davPropstat(missProps, "HTTP/1.1 404 Not Found", nsIndex, &nsCounter))
		}
	}
	b.WriteString("</D:response>")
	return b.String()
}

// davPathSegments returns the path segments of a target from its
// virtual path.
func davPathSegments(t *davTarget) []string {
	if t.vpath == "/" {
		return nil
	}
	return strings.Split(strings.TrimPrefix(t.vpath, "/"), "/")
}

// davChildren returns the direct children of a folder target:
// subfolders first, then files, each sorted by name.
func davChildren(t *davTarget) ([]*davTarget, error) {
	folders, err := store.ListFolders(t.folderID)
	if err != nil {
		return nil, err
	}
	sortFoldersByName(folders)
	var out []*davTarget
	for _, f := range folders {
		fl := f
		out = append(out, &davTarget{
			folder: &fl, folderID: fl.ID, name: fl.Name,
			vpath: strings.TrimSuffix(t.vpath, "/") + "/" + fl.Name,
		})
	}
	all, err := store.ListAllFiles()
	if err != nil {
		return nil, err
	}
	var files []FileRow
	for _, f := range all {
		if f.FolderID == t.folderID && f.Status == "completed" {
			files = append(files, f)
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Name < files[j].Name })
	for _, f := range files {
		fr := f
		out = append(out, &davTarget{
			isFile: true, file: &fileRecord{FileRow: fr}, folderID: t.folderID, name: fr.Name,
			vpath: strings.TrimSuffix(t.vpath, "/") + "/" + fr.Name,
		})
	}
	return out, nil
}

func davHandlePropfind(w http.ResponseWriter, r *http.Request, p davParsedPath, st Settings) {
	t, err := davResolve(p.segments, p.trailingSlash)
	if err != nil {
		if errors.Is(err, davNotFound) {
			davError(w, http.StatusNotFound, "not found")
			return
		}
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Depth: "" means infinity (RFC default); infinity is capped
	// by dav_max_depth (default 1) against Depth-infinity DoS.
	depth := 1
	switch d := strings.TrimSpace(r.Header.Get("Depth")); d {
	case "", "infinity":
		depth = st.DavMaxDepth
	case "0":
		depth = 0
	case "1":
		depth = 1
	default:
		davError(w, http.StatusBadRequest, "invalid Depth header")
		return
	}
	// Parse the body: allprop (default), propname, or a prop list.
	mode := "allprop"
	var requested []davPropRequest
	body, err := davReadXMLBody(r)
	if err != nil {
		davError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(bytes.TrimSpace(body)) > 0 {
		root, err := davParseXML(body)
		if err != nil {
			davError(w, http.StatusBadRequest, "invalid PROPFIND body: "+err.Error())
			return
		}
		if root.XMLName.Local != "propfind" {
			davError(w, http.StatusBadRequest, "expected propfind body")
			return
		}
		if root.child("propname") != nil {
			mode = "propname"
		} else if prop := root.child("prop"); prop != nil {
			mode = "prop"
			for _, c := range prop.Children {
				requested = append(requested, davPropRequest{
					name:  davPropName(c.XMLName),
					ns:    c.XMLName.Space,
					local: c.XMLName.Local,
				})
			}
		}
		// allprop is the default when neither propname nor prop
		// is present; an <allprop/> element is also accepted.
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>` +
		`<D:multistatus xmlns:D="DAV:">`)
	b.WriteString(davResponse(davPrefix, t, st, mode, requested))
	if depth >= 1 && !t.isFile {
		children, err := davChildren(t)
		if err != nil {
			davError(w, http.StatusInternalServerError, err.Error())
			return
		}
		for _, c := range children {
			b.WriteString(davResponse(davPrefix, c, st, mode, requested))
		}
	}
	b.WriteString(`</D:multistatus>`)
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(207)
	fmt.Fprint(w, b.String())
}

// ---------------------------------------------------------------------------
// GET / HEAD
// ---------------------------------------------------------------------------

// davPresignedDownloadURL builds the presigned GET URL for a file,
// exactly like /api/download: client-facing endpoint, DownloadExpires.
func davPresignedDownloadURL(f *fileRecord) (string, error) {
	b, err := store.BackendByName(f.Backend)
	if err != nil {
		return "", err
	}
	ak, sk := backendCreds(f.Backend)
	if ak == "" {
		return "", fmt.Errorf("no credentials for %s", f.Backend)
	}
	return presignURL(ak, sk, "GET", b.clientEndpoint(), s3URI(f.Bucket, f.ObjKey), b.Region, DownloadExpires, "", nil), nil
}

func davHandleGet(w http.ResponseWriter, r *http.Request, p davParsedPath, st Settings, head bool) {
	t, err := davResolve(p.segments, p.trailingSlash)
	if err != nil {
		if errors.Is(err, davNotFound) {
			davError(w, http.StatusNotFound, "not found")
			return
		}
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !t.isFile {
		// A collection has no bytes to download; browsers get a
		// plain HTML listing instead of a 405 (v0.6.3).
		davRenderCollection(w, t, head)
		return
	}
	if head {
		// HEAD answers from metadata: no redirect, no body.
		w.Header().Set("Content-Length", strconv.FormatInt(t.file.Size, 10))
		w.Header().Set("Content-Type", davGuessContentType(t.file.Name, t.file.ContentType))
		w.Header().Set("Last-Modified", time.Unix(t.file.CreatedAt, 0).UTC().Format(http.TimeFormat))
		w.Header().Set("ETag", davEtag(t))
		w.Header().Set("Accept-Ranges", "bytes")
		w.WriteHeader(http.StatusOK)
		return
	}
	if rng := r.Header.Get("Range"); rng != "" {
		// A redirect would drop the Range header, so range GETs
		// are relayed through FreePool instead.
		davRelayRange(w, r, t, rng)
		return
	}
	if t.file.Size < davRelayDownloadThreshold {
		// Small downloads are relayed, not redirected: some DAV
		// clients (notably floccus) treat any 3xx as an error.
		davRelayFull(w, r, t)
		return
	}
	url, err := davPresignedDownloadURL(t.file)
	if err != nil {
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Advertise range support on the redirect itself: a CDN in front
	// (Cloudflare) may otherwise fetch the full object for a Range
	// request, dropping Range and landing here as a plain GET.
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Location", url)
	w.Header().Set("Content-Length", "0")
	w.WriteHeader(http.StatusFound)
}

// davHumanSize formats a byte count for the HTML listing.
func davHumanSize(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KB", "MB", "GB", "TB"}
	f := float64(n)
	i := -1
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

// davRenderCollection renders a plain HTML directory listing for a
// GET (or HEAD) on a collection (v0.6.3). Children come from
// davChildren, so folders sort first, then files, each by name —
// the same order PROPFIND returns. Names and hrefs are escaped for
// the HTML context; hrefs themselves are already percent-escaped
// by davHref. The listing is read-only navigation: it never
// mutates anything and never exposes a backend URL.
func davRenderCollection(w http.ResponseWriter, t *davTarget, head bool) {
	children, err := davChildren(t)
	if err != nil {
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if head {
		w.WriteHeader(http.StatusOK)
		return
	}
	title := "FreePool WebDAV — " + t.vpath
	var b strings.Builder
	b.WriteString("<!DOCTYPE html>\n<html><head><meta charset=\"utf-8\"><title>" + html.EscapeString(title) + "</title></head><body>\n")
	b.WriteString("<h1>" + html.EscapeString(title) + "</h1>\n")
	b.WriteString("<p>WebDAV endpoint. Use a DAV client (rclone, Finder, Windows Explorer) to upload and manage files; the links below open folders or download files.</p>\n")
	b.WriteString("<table><tr><th>Name</th><th>Size</th><th>Modified</th></tr>\n")
	if segs := davPathSegments(t); len(segs) > 0 {
		parent := davHref(davPrefix, segs[:len(segs)-1])
		if !strings.HasSuffix(parent, "/") {
			parent += "/"
		}
		b.WriteString("<tr><td><a href=\"" + html.EscapeString(parent) + "\">../</a></td><td>—</td><td></td></tr>\n")
	}
	for _, c := range children {
		href := davHref(davPrefix, davPathSegments(c))
		name := c.name
		size := "—"
		mod := ""
		if c.isFile {
			size = davHumanSize(c.file.Size)
			mod = time.Unix(c.file.CreatedAt, 0).Format("2006-01-02 15:04")
		} else {
			href += "/"
			name += "/"
		}
		b.WriteString("<tr><td><a href=\"" + html.EscapeString(href) + "\">" + html.EscapeString(name) + "</a></td><td>" + size + "</td><td>" + mod + "</td></tr>\n")
	}
	b.WriteString("</table>\n</body></html>\n")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, b.String())
}

// davParseRange parses a single "bytes=start-end" range. Suffix
// ranges ("bytes=-N") and open ranges ("bytes=N-") are supported;
// multi-range requests are rejected (416).
func davParseRange(header string, size int64) (start, end int64, ok bool) {
	if !strings.HasPrefix(header, "bytes=") {
		return 0, 0, false
	}
	spec := strings.TrimPrefix(header, "bytes=")
	if strings.Contains(spec, ",") {
		return 0, 0, false
	}
	parts := strings.SplitN(spec, "-", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	if parts[0] == "" {
		// Suffix: last N bytes.
		n, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || n <= 0 {
			return 0, 0, false
		}
		if n > size {
			n = size
		}
		return size - n, size - 1, true
	}
	start, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || start < 0 {
		return 0, 0, false
	}
	if parts[1] == "" {
		end = size - 1
	} else {
		end, err = strconv.ParseInt(parts[1], 10, 64)
		if err != nil || end < start {
			return 0, 0, false
		}
	}
	if start >= size {
		return 0, 0, false
	}
	if end >= size {
		end = size - 1
	}
	return start, end, true
}

func davRelayRange(w http.ResponseWriter, r *http.Request, t *davTarget, rng string) {
	size := t.file.Size
	start, end, ok := davParseRange(rng, size)
	if !ok {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		davError(w, http.StatusRequestedRangeNotSatisfiable, "invalid range")
		return
	}
	b, err := store.BackendByName(t.file.Backend)
	if err != nil {
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	ak, sk := backendCreds(t.file.Backend)
	if ak == "" {
		davError(w, http.StatusInternalServerError, "no credentials for "+t.file.Backend)
		return
	}
	// The Range header is sent but NOT signed (extraHeaders): the
	// signature covers host + x-amz-content-sha256 only, exactly
	// like the presigned-URL rule for signed headers.
	resp, err := signedRequestStream(r.Context(), ak, sk, "GET", b.Endpoint, s3URI(t.file.Bucket, t.file.ObjKey), "", b.Region,
		map[string]string{"Range": fmt.Sprintf("bytes=%d-%d", start, end)})
	if err != nil {
		davError(w, http.StatusBadGateway, err.Error())
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		davError(w, http.StatusBadGateway, fmt.Sprintf("backend range GET returned %d", resp.StatusCode))
		return
	}
	w.Header().Set("Content-Type", davGuessContentType(t.file.Name, t.file.ContentType))
	w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
	w.Header().Set("ETag", davEtag(t))
	w.Header().Set("Accept-Ranges", "bytes")
	w.WriteHeader(http.StatusPartialContent)
	io.Copy(w, resp.Body)
}

// davRelayFull streams a whole small object through FreePool with a
// 200, instead of 302ing to the presigned URL (see
// davRelayDownloadThreshold). Used for plain GETs on small files.
func davRelayFull(w http.ResponseWriter, r *http.Request, t *davTarget) {
	size := t.file.Size
	b, err := store.BackendByName(t.file.Backend)
	if err != nil {
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	ak, sk := backendCreds(t.file.Backend)
	if ak == "" {
		davError(w, http.StatusInternalServerError, "no credentials for "+t.file.Backend)
		return
	}
	resp, err := signedRequestStream(r.Context(), ak, sk, "GET", b.Endpoint, s3URI(t.file.Bucket, t.file.ObjKey), "", b.Region, nil)
	if err != nil {
		davError(w, http.StatusBadGateway, err.Error())
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		davError(w, http.StatusBadGateway, fmt.Sprintf("backend GET returned %d", resp.StatusCode))
		return
	}
	w.Header().Set("Content-Type", davGuessContentType(t.file.Name, t.file.ContentType))
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.Header().Set("ETag", davEtag(t))
	w.Header().Set("Accept-Ranges", "bytes")
	w.WriteHeader(http.StatusOK)
	io.Copy(w, resp.Body)
}

// ---------------------------------------------------------------------------
// PUT
// ---------------------------------------------------------------------------

// davRelayDownloadThreshold: a plain DAV GET on a file smaller than
// this is relayed through FreePool instead of 302ing to the
// presigned URL. Floccus sets fetch redirect:'manual' and treats ANY
// 3xx as E033 (redirect detected), so a 302 on download breaks its
// sync the same way a 307 on upload did (v0.9.1/v0.9.2). Files under
// the threshold are cheap to proxy; larger downloads still take the
// presigned URL, keeping big files fast and off the server. A var,
// not a const, so tests can lower it to reach the 302 branch with
// small files (see withSmallRelayThreshold in dav_test.go).
var davRelayDownloadThreshold int64 = 100 << 20
// are staged before the intent + backend PUT: <db-dir>/.dav-staging
// (inside the /data volume live). FREEPOOL_DAV_STAGING overrides it
// (tests, and operators who want it elsewhere).
func davStagingDir() string {
	if d := os.Getenv("FREEPOOL_DAV_STAGING"); d != "" {
		return d
	}
	db := os.Getenv("FREEPOOL_DB")
	if db == "" {
		db = "freepool.db"
	}
	return filepath.Join(filepath.Dir(db), ".dav-staging")
}

// sweepDavStaging deletes orphaned staging files left by an
// interrupted upload. Called once at startup; never fatal.
func sweepDavStaging() {
	dir := davStagingDir()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		os.RemoveAll(filepath.Join(dir, e.Name()))
	}
	if len(entries) > 0 {
		fmt.Printf("cleaned %d orphaned WebDAV staging file(s) from %s\n", len(entries), dir)
	}
}

// davPutError maps an intentError to the DAV status: REST 500s
// (backend/store failures) become 502 Bad Gateway for DAV clients.
func davPutError(w http.ResponseWriter, ierr *intentError) {
	code := ierr.status
	if code == http.StatusInternalServerError {
		code = http.StatusBadGateway
	}
	davError(w, code, ierr.msg)
}

func davHandlePut(w http.ResponseWriter, r *http.Request, p davParsedPath, st Settings) {
	if len(p.segments) == 0 {
		davError(w, http.StatusMethodNotAllowed, "cannot PUT a collection")
		return
	}
	if p.trailingSlash {
		davError(w, http.StatusMethodNotAllowed, "cannot PUT a collection path")
		return
	}
	name := p.segments[len(p.segments)-1]
	if err := validateBasename(name); err != nil {
		davError(w, http.StatusBadRequest, err.Error())
		return
	}
	parentID, err := davResolveParent(p.segments)
	if err != nil {
		if errors.Is(err, davNotFound) {
			// No auto-creation of intermediate folders: clients
			// MKCOL parents first (rclone does).
			davError(w, http.StatusConflict, "parent collection does not exist")
			return
		}
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Existing target: a folder is 405; a file is an overwrite.
	existing, err := davResolve(p.segments, false)
	if err != nil && !errors.Is(err, davNotFound) {
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if existing != nil && !existing.isFile {
		davError(w, http.StatusMethodNotAllowed, "target is a collection")
		return
	}
	vpath := "/" + strings.Join(p.segments, "/")
	if !davCheckLock(w, r, vpath, false) {
		return
	}
	if existing != nil && !davCheckIf(w, r, existing) {
		return
	}
	size := r.ContentLength // -1 when chunked / unknown
	if size > st.DavMaxUploadBytes {
		davError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("over WebDAV max upload size (%d bytes)", st.DavMaxUploadBytes))
		return
	}
	// All DAV uploads relay through FreePool (v0.9.2: the redirect
	// path is gone — a 307 on PUT broke floccus with E033).
	davHandlePutRelay(w, r, p, st, parentID, name, existing, size)
}

// davRequestContentType is the Content-Type for an upload: the
// client's header, or a guess from the extension.
func davRequestContentType(r *http.Request, name string) string {
	if ct := strings.TrimSpace(r.Header.Get("Content-Type")); ct != "" {
		return ct
	}
	return davGuessContentType(name, "")
}

// davHandlePutRelay is relay-mode PUT (the default): the body
// streams through FreePool to the backend with the shared intent
// -> PUT -> complete flow. Chunked bodies are staged to disk
// first (the intent needs the size, and the backend PUT needs a
// Content-Length).
func davHandlePutRelay(w http.ResponseWriter, r *http.Request, p davParsedPath, st Settings, parentID, name string, existing *davTarget, size int64) {
	ctype := davRequestContentType(r, name)
	var body io.Reader = r.Body
	var stagingPath string
	if size < 0 {
		// Chunked / no length: stage to a temp file, counting
		// bytes, enforcing the max size as we go.
		dir := davStagingDir()
		if err := os.MkdirAll(dir, 0o700); err != nil {
			davError(w, http.StatusInternalServerError, "cannot create staging dir: "+err.Error())
			return
		}
		f, err := os.CreateTemp(dir, "dav-*")
		if err != nil {
			davError(w, http.StatusInternalServerError, "cannot stage upload: "+err.Error())
			return
		}
		stagingPath = f.Name()
		defer os.Remove(stagingPath)
		written, err := io.Copy(f, io.LimitReader(r.Body, st.DavMaxUploadBytes+1))
		f.Close()
		if err != nil {
			davError(w, http.StatusBadGateway, "failed reading request body: "+err.Error())
			return
		}
		if written > st.DavMaxUploadBytes {
			davError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("over WebDAV max upload size (%d bytes)", st.DavMaxUploadBytes))
			return
		}
		size = written
		// A 0-byte body is rejected below by the intent flow
		// ("size required") — the platform has no empty files,
		// REST or DAV.
		sf, err := os.Open(stagingPath)
		if err != nil {
			davError(w, http.StatusInternalServerError, err.Error())
			return
		}
		defer sf.Close()
		body = sf
	}
	intent, ierr := createUploadIntent(uploadIntentRequest{
		Name: name, FolderID: parentID, Size: size, ContentType: ctype,
		BackendName: st.DavBackend, ServerEndpoint: true,
		LeaseSeconds: int64(MultipartLeaseSeconds),
		R:            r, Endpoint: "DAV PUT",
	})
	if ierr != nil {
		davPutError(w, ierr)
		return
	}
	b, err := store.BackendByName(intent.Backend)
	if err != nil {
		davError(w, http.StatusBadGateway, err.Error())
		return
	}
	ak, sk := backendCreds(b.Name)
	if ak == "" {
		davError(w, http.StatusBadGateway, "no credentials for "+b.Name)
		return
	}
	// Server-side PUT, signed with UNSIGNED-PAYLOAD so the body
	// streams without buffering (both U3 and pool-agent accept it).
	code, respBody, err := signedPutStream(r.Context(), ak, sk, b.Endpoint, s3URI(b.Bucket, intent.Key), b.Region, ctype, body, size)
	if err != nil {
		rollbackOverwriteIfIntact(intent)
		davError(w, http.StatusBadGateway, err.Error())
		return
	}
	if code != 200 {
		rollbackOverwriteIfIntact(intent)
		davError(w, http.StatusBadGateway, fmt.Sprintf("backend PUT returned %d: %s", code, strings.TrimSpace(string(respBody))))
		return
	}
	if _, ierr := completeUpload(r, "DAV PUT", intent.FileID); ierr != nil {
		davPutError(w, ierr)
		return
	}
	// Overwrite (v0.14.6): the intent reused the live row (same
	// file id, version bumped), so there is no old row to trash —
	// the previous version is replaced in place. A failed PUT
	// above already rolled the row back when the object was
	// provably untouched; a failed complete is left initiated so
	// davLazyComplete can still publish it.
	f, err := store.GetFile(intent.FileID)
	if err != nil {
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	recordAuditReq(r, davEndpoint(r), AuditEntry{Action: "dav-put", FileID: intent.FileID,
		Name:    displayName(FileRow{ID: intent.FileID, Name: name, FolderID: parentID}),
		Backend: intent.Backend, ObjKey: intent.Key, Result: "ok",
		Detail: fmt.Sprintf(`{"size":%d}`, size)})
	w.Header().Set("ETag", davEtag(&davTarget{isFile: true, file: f}))
	if intent.Reused {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.WriteHeader(http.StatusCreated)
}

// ---------------------------------------------------------------------------
// DELETE / MKCOL
// ---------------------------------------------------------------------------

func davHandleDelete(w http.ResponseWriter, r *http.Request, p davParsedPath, st Settings) {
	if len(p.segments) == 0 {
		davError(w, http.StatusForbidden, "cannot delete the root collection")
		return
	}
	t, err := davResolve(p.segments, p.trailingSlash)
	if err != nil {
		if errors.Is(err, davNotFound) {
			davError(w, http.StatusNotFound, "not found")
			return
		}
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !davCheckLock(w, r, t.vpath, !t.isFile) {
		return
	}
	if !davCheckIf(w, r, t) {
		return
	}
	now := time.Now().Unix()
	if t.isFile {
		if err := store.SoftDelete(t.file.ID, now); err != nil {
			if errors.Is(err, ErrWrongState) {
				davError(w, http.StatusConflict, "file is "+t.file.Status)
				return
			}
			davError(w, http.StatusInternalServerError, err.Error())
			return
		}
		store.DeletePropsFor("file", t.file.ID)
		recordAuditReq(r, davEndpoint(r), AuditEntry{Action: "dav-delete", FileID: t.file.ID, Name: displayName(t.file.FileRow),
			Backend: t.file.Backend, ObjKey: t.file.ObjKey, Result: "ok"})
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// Folder: recursive soft-delete, same semantics as the REST
	// folder delete. Collect the subtree first so dead properties
	// of files/folders inside it can be cleaned too.
	ids, _ := subtreeFolderIDs(store, t.folder.ID)
	var fileIDs []string
	if all, err := store.ListAllFiles(); err == nil {
		inTree := map[string]bool{}
		for _, id := range ids {
			inTree[id] = true
		}
		for _, f := range all {
			if inTree[f.FolderID] && f.Status == "completed" {
				fileIDs = append(fileIDs, f.ID)
			}
		}
	}
	filesTrashed, _, err := deleteFolderTree(store, t.folder.ID, now)
	if err != nil {
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	for _, id := range ids {
		store.DeletePropsFor("folder", id)
	}
	for _, id := range fileIDs {
		store.DeletePropsFor("file", id)
	}
	recordAuditReq(r, davEndpoint(r), AuditEntry{Action: "dav-delete", Name: t.vpath, Result: "ok",
		Detail: fmt.Sprintf(`{"files_trashed":%d}`, filesTrashed)})
	w.WriteHeader(http.StatusNoContent)
}

func davHandleMkcol(w http.ResponseWriter, r *http.Request, p davParsedPath, st Settings) {
	if len(p.segments) == 0 {
		davError(w, http.StatusMethodNotAllowed, "root collection already exists")
		return
	}
	// A body is only allowed when it is an empty <mkcol/>.
	body, err := davReadXMLBody(r)
	if err != nil {
		davError(w, http.StatusBadRequest, err.Error())
		return
	}
	if len(bytes.TrimSpace(body)) > 0 {
		if _, err := davParseXML(body); err != nil {
			davError(w, http.StatusUnsupportedMediaType, "MKCOL body must be empty or an empty mkcol element")
			return
		}
	}
	name := p.segments[len(p.segments)-1]
	if err := validateBasename(name); err != nil {
		davError(w, http.StatusBadRequest, err.Error())
		return
	}
	parentID, err := davResolveParent(p.segments)
	if err != nil {
		if errors.Is(err, davNotFound) {
			davError(w, http.StatusConflict, "parent collection does not exist")
			return
		}
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if existing, err := davResolve(p.segments, false); err == nil && existing != nil {
		davError(w, http.StatusMethodNotAllowed, "resource already exists")
		return
	} else if err != nil && !errors.Is(err, davNotFound) {
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	now := time.Now().Unix()
	f := &Folder{ID: randomID(), ParentID: parentID, Name: name, CreatedAt: now, UpdatedAt: now}
	if err := store.CreateFolder(f); err != nil {
		if errors.Is(err, ErrConflict) {
			davError(w, http.StatusMethodNotAllowed, "resource already exists")
			return
		}
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	recordAuditReq(r, davEndpoint(r), AuditEntry{Action: "dav-mkcol", Name: "/" + strings.Join(p.segments, "/"), Result: "ok"})
	w.WriteHeader(http.StatusCreated)
}

// ---------------------------------------------------------------------------
// MOVE / COPY
// ---------------------------------------------------------------------------

// davParseDestination parses a Destination header into path
// segments. Cross-host destinations and destinations outside the
// DAV prefix return a 502 (the move/copy cannot be done here).
func davParseDestination(r *http.Request, st Settings) ([]string, error) {
	dest := strings.TrimSpace(r.Header.Get("Destination"))
	if dest == "" {
		return nil, fmt.Errorf("Destination header required")
	}
	u, err := url.Parse(dest)
	if err != nil {
		return nil, fmt.Errorf("invalid Destination header")
	}
	if u.Host != "" && u.Host != r.Host {
		return nil, fmt.Errorf("cross-host destination")
	}
	if !strings.HasPrefix(u.EscapedPath(), davPrefix) {
		return nil, fmt.Errorf("destination is outside the WebDAV tree")
	}
	rest := strings.TrimPrefix(u.EscapedPath(), davPrefix)
	p, err := davParsePath(rest)
	if err != nil {
		return nil, err
	}
	if len(p.segments) == 0 {
		return nil, fmt.Errorf("cannot move/copy onto the root collection")
	}
	return p.segments, nil
}

// davDeleteTarget removes an existing destination target for an
// Overwrite: T move/copy: a file is soft-deleted, a folder is
// recursively soft-deleted. Type mismatches (file onto folder or
// vice versa) are 409.
func davDeleteTarget(t *davTarget, isFile bool) (int, error) {
	if t.isFile != isFile {
		return http.StatusConflict, fmt.Errorf("destination type mismatch")
	}
	now := time.Now().Unix()
	if t.isFile {
		if err := store.SoftDelete(t.file.ID, now); err != nil {
			return http.StatusInternalServerError, err
		}
		store.DeletePropsFor("file", t.file.ID)
		return 0, nil
	}
	if _, _, err := deleteFolderTree(store, t.folder.ID, now); err != nil {
		return http.StatusInternalServerError, err
	}
	return 0, nil
}

func davHandleMove(w http.ResponseWriter, r *http.Request, p davParsedPath, st Settings, isCopy bool) {
	action := "MOVE"
	if isCopy {
		action = "COPY"
	}
	if len(p.segments) == 0 {
		davError(w, http.StatusForbidden, "cannot move/copy the root collection")
		return
	}
	src, err := davResolve(p.segments, p.trailingSlash)
	if err != nil {
		if errors.Is(err, davNotFound) {
			davError(w, http.StatusNotFound, "not found")
			return
		}
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !isCopy && !davCheckLock(w, r, src.vpath, !src.isFile) {
		return
	}
	if !isCopy && !davCheckIf(w, r, src) {
		return
	}
	dstSegs, err := davParseDestination(r, st)
	if err != nil {
		if strings.Contains(err.Error(), "cross-host") || strings.Contains(err.Error(), "outside the WebDAV tree") {
			davError(w, http.StatusBadGateway, err.Error())
			return
		}
		davError(w, http.StatusBadRequest, err.Error())
		return
	}
	if strings.Join(dstSegs, "/") == strings.Join(p.segments, "/") {
		davError(w, http.StatusForbidden, "cannot move/copy a resource onto itself")
		return
	}
	// Folder into itself or a descendant is a cycle.
	if !src.isFile {
		dstParent := dstSegs[:len(dstSegs)-1]
		for i := range dstParent {
			if strings.Join(dstParent[:i+1], "/") == strings.Join(p.segments, "/") {
				davError(w, http.StatusConflict, "cannot move/copy a folder into itself or a descendant")
				return
			}
		}
	}
	overwrite := true
	if ov := strings.TrimSpace(r.Header.Get("Overwrite")); strings.EqualFold(ov, "F") {
		overwrite = false
	}
	dstParentID, err := davResolveParent(dstSegs)
	if err != nil {
		if errors.Is(err, davNotFound) {
			davError(w, http.StatusConflict, "destination parent collection does not exist")
			return
		}
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	dstName := dstSegs[len(dstSegs)-1]
	if err := validateBasename(dstName); err != nil {
		davError(w, http.StatusBadRequest, err.Error())
		return
	}
	dst, err := davResolve(dstSegs, false)
	if err != nil && !errors.Is(err, davNotFound) {
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	created := true
	if dst != nil {
		if !overwrite {
			davError(w, http.StatusPreconditionFailed, "destination already exists")
			return
		}
		created = false
		if code, err := davDeleteTarget(dst, src.isFile); err != nil {
			davError(w, code, err.Error())
			return
		}
	}
	if isCopy {
		if code, err := davCopyResource(r, src, dstParentID, dstName, st); err != nil {
			davError(w, code, err.Error())
			return
		}
	} else {
		if code, err := davMoveResource(src, dstParentID, dstName); err != nil {
			davError(w, code, err.Error())
			return
		}
	}
	recordAuditReq(r, davEndpoint(r), AuditEntry{Action: "dav-" + strings.ToLower(action), Name: src.vpath + " -> " + "/" + strings.Join(dstSegs, "/"), Result: "ok"})
	if created {
		w.WriteHeader(http.StatusCreated)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// davMoveResource moves a resolved source to (dstParentID, dstName).
// Files are metadata-only (folder_id/name change); folders use the
// existing guarded move + rename.
func davMoveResource(src *davTarget, dstParentID, dstName string) (int, error) {
	now := time.Now().Unix()
	if src.isFile {
		if dstName == src.name {
			applied, err := store.MoveFile(src.file.ID, dstParentID)
			if err != nil {
				return http.StatusInternalServerError, err
			}
			if !applied {
				return http.StatusPreconditionFailed, fmt.Errorf("file moved concurrently")
			}
			return 0, nil
		}
		if err := store.SetFileFolderAndName(src.file.ID, dstParentID, dstName); err != nil {
			return http.StatusInternalServerError, err
		}
		return 0, nil
	}
	// Folder: the destination parent must not be the folder itself
	// or a descendant (checked by the caller via path prefixes,
	// but re-check by id — the path check can be fooled by a
	// same-named folder elsewhere).
	if dstParentID == src.folder.ID {
		return http.StatusConflict, fmt.Errorf("cannot move a folder into itself")
	}
	if desc, err := isDescendantOf(store, dstParentID, src.folder.ID); err != nil {
		return http.StatusInternalServerError, err
	} else if desc {
		return http.StatusConflict, fmt.Errorf("cannot move a folder into its own descendant")
	}
	if dstParentID != src.folder.ParentID {
		if err := store.MoveFolder(src.folder.ID, dstParentID, now); err != nil {
			if errors.Is(err, ErrWrongState) {
				return http.StatusPreconditionFailed, fmt.Errorf("folder moved concurrently")
			}
			return http.StatusInternalServerError, err
		}
	}
	if dstName != src.name {
		if err := store.RenameFolder(src.folder.ID, dstName, now); err != nil {
			if errors.Is(err, ErrConflict) {
				return http.StatusConflict, fmt.Errorf("a folder named %q already exists there", dstName)
			}
			return http.StatusInternalServerError, err
		}
	}
	return 0, nil
}

// davCopyResource copies a resolved source to (dstParentID, dstName).
// Files are same-backend only: the destination row is created on
// the source file's backend, so a dav_backend pin to a different
// backend is a 502. Folders copy recursively. r names the
// triggering COPY request for the audit entries completeUpload
// writes for each copied file.
func davCopyResource(r *http.Request, src *davTarget, dstParentID, dstName string, st Settings) (int, error) {
	if src.isFile {
		if st.DavBackend != "" && st.DavBackend != src.file.Backend {
			return http.StatusBadGateway, fmt.Errorf("COPY is same-backend only: source is on %s, WebDAV is pinned to %s", src.file.Backend, st.DavBackend)
		}
		return davCopyFile(r, src.file, dstParentID, dstName)
	}
	now := time.Now().Unix()
	dst := &Folder{ID: randomID(), ParentID: dstParentID, Name: dstName, CreatedAt: now, UpdatedAt: now}
	if err := store.CreateFolder(dst); err != nil {
		if errors.Is(err, ErrConflict) {
			return http.StatusConflict, fmt.Errorf("a folder named %q already exists there", dstName)
		}
		return http.StatusInternalServerError, err
	}
	// Subfolders first, then files.
	subs, err := store.ListFolders(src.folder.ID)
	if err != nil {
		return http.StatusInternalServerError, err
	}
	for _, sub := range subs {
		s := sub
		if code, err := davCopyResource(r, &davTarget{folder: &s, folderID: s.ID, name: s.Name}, dst.ID, s.Name, st); err != nil {
			return code, err
		}
	}
	all, err := store.ListAllFiles()
	if err != nil {
		return http.StatusInternalServerError, err
	}
	for _, f := range all {
		if f.FolderID != src.folder.ID || f.Status != "completed" {
			continue
		}
		fr := f
		if code, err := davCopyFile(r, &fileRecord{FileRow: fr}, dst.ID, fr.Name); err != nil {
			return code, err
		}
	}
	return 0, nil
}

// davBackendHeadSize HEADs one object on its server-side endpoint
// and returns its size. ok=false when the object is missing or
// the HEAD fails.
func davBackendHeadSize(b *Backend, ak, sk, key string) (int64, bool) {
	code, headers, _, err := signedRequest(ak, sk, "HEAD", b.Endpoint, s3URI(b.Bucket, key), "", b.Region, nil, "")
	if err != nil || code != 200 {
		return 0, false
	}
	n, err := strconv.ParseInt(headers.Get("Content-Length"), 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// davCopyFile copies one file row's object to a new row at
// (dstParentID, dstName) on the same backend. It tries S3
// CopyObject first (server-side, atomic) and falls back to a
// relayed stream copy through FreePool. The destination row is
// created as an initiated intent and published through the shared
// completeUpload, so usage counters move exactly like an upload.
//
// The CopyObject result is NOT trusted on its status alone: a
// backend without CopyObject (pool-agent) answers 200 while
// storing an empty body, so the copied object's size is HEAD-checked
// first and a mismatch falls through to the relayed copy.
func davCopyFile(r *http.Request, src *fileRecord, dstParentID, dstName string) (int, error) {
	now := time.Now().Unix()
	expires := now + int64(MultipartLeaseSeconds)
	fid := randomID()
	if err := store.CreateFile(&fileRecord{FileRow: FileRow{
		ID: fid, Name: dstName, FolderID: dstParentID, Size: src.Size, SHA256: src.SHA256, ContentType: src.ContentType,
		Backend: src.Backend, Bucket: src.Bucket, ObjKey: fid, Status: "initiated",
		CreatedAt: now, Version: 1,
	}, ExpiresAt: &expires}); err != nil {
		return http.StatusInternalServerError, err
	}
	b, err := store.BackendByName(src.Backend)
	if err != nil {
		return http.StatusBadGateway, err
	}
	ak, sk := backendCreds(src.Backend)
	if ak == "" {
		return http.StatusBadGateway, fmt.Errorf("no credentials for %s", src.Backend)
	}
	code, _, err := signedCopyObject(ak, sk, b.Endpoint, src.Bucket, src.Bucket, src.ObjKey, fid, b.Region)
	if err == nil && code == 200 {
		if n, ok := davBackendHeadSize(b, ak, sk, fid); ok && n == src.Size {
			if _, ierr := completeUpload(r, "DAV COPY", fid); ierr != nil {
				return davIntentStatus(ierr), fmt.Errorf("completing copy: %s", ierr.msg)
			}
			return 0, nil
		}
		// CopyObject claimed success but the object is missing or
		// the wrong size (pool-agent has no CopyObject and stores
		// an empty body with 200): fall through to the relayed
		// stream copy, which overwrites the bad object.
	}
	// CopyObject unavailable or failed: relayed stream copy.
	ctx := context.Background()
	resp, err := signedRequestStream(ctx, ak, sk, "GET", b.Endpoint, s3URI(src.Bucket, src.ObjKey), "", b.Region, nil)
	if err != nil {
		return http.StatusBadGateway, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return http.StatusBadGateway, fmt.Errorf("backend GET for copy returned %d", resp.StatusCode)
	}
	putCode, putBody, err := signedPutStream(ctx, ak, sk, b.Endpoint, s3URI(src.Bucket, fid), b.Region, src.ContentType, resp.Body, src.Size)
	if err != nil {
		return http.StatusBadGateway, err
	}
	if putCode != 200 {
		return http.StatusBadGateway, fmt.Errorf("backend PUT for copy returned %d: %s", putCode, strings.TrimSpace(string(putBody)))
	}
	if _, ierr := completeUpload(r, "DAV COPY", fid); ierr != nil {
		return davIntentStatus(ierr), fmt.Errorf("completing copy: %s", ierr.msg)
	}
	return 0, nil
}

// davIntentStatus maps an intentError to a DAV status (500 -> 502).
func davIntentStatus(ierr *intentError) int {
	if ierr.status == http.StatusInternalServerError {
		return http.StatusBadGateway
	}
	return ierr.status
}

// ---------------------------------------------------------------------------
// LOCK / UNLOCK
// ---------------------------------------------------------------------------

func davHandleLock(w http.ResponseWriter, r *http.Request, p davParsedPath, st Settings) {
	t, err := davResolve(p.segments, p.trailingSlash)
	if err != nil {
		if errors.Is(err, davNotFound) {
			// Lock-null resources are not supported in v1.
			davError(w, http.StatusNotFound, "not found")
			return
		}
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	timeout := davLockTimeout(r.Header.Get("Timeout"), time.Duration(st.DavLockTimeoutSecond)*time.Second)
	depth := "infinity"
	if d := strings.TrimSpace(r.Header.Get("Depth")); d == "0" {
		depth = "0"
	}
	body, err := davReadXMLBody(r)
	if err != nil {
		davError(w, http.StatusBadRequest, err.Error())
		return
	}
	// A LOCK with an If header naming a live token on this resource
	// and no body is a refresh.
	if len(bytes.TrimSpace(body)) == 0 {
		for tok := range davPresentedTokens(r.Header.Get("If")) {
			if l, ok := davLocks.get(tok); ok && l.Path == t.vpath {
				if _, ok := davLocks.refresh(tok, timeout); ok {
					davWriteLockResponse(w, l)
					return
				}
			}
		}
		davError(w, http.StatusBadRequest, "LOCK needs a lockinfo body or a live lock token to refresh")
		return
	}
	root, err := davParseXML(body)
	if err != nil || root.XMLName.Local != "lockinfo" {
		davError(w, http.StatusBadRequest, "invalid LOCK body")
		return
	}
	owner := ""
	if o := root.child("owner"); o != nil {
		owner = strings.TrimSpace(o.Text)
		if owner == "" {
			// Owner may be an element (e.g. <href>); keep its text.
			for _, c := range o.Children {
				owner = strings.TrimSpace(c.Text)
				if owner != "" {
					break
				}
			}
		}
	}
	if scope := root.child("lockscope"); scope != nil {
		if scope.child("shared") != nil {
			// Only exclusive write locks in v1.
			davError(w, http.StatusConflict, "shared locks are not supported")
			return
		}
		if scope.child("exclusive") == nil {
			davError(w, http.StatusBadRequest, "LOCK needs an exclusive lockscope")
			return
		}
	}
	if typ := root.child("locktype"); typ != nil && typ.child("write") == nil {
		davError(w, http.StatusBadRequest, "only write locks are supported")
		return
	}
	l, conflict := davLocks.acquire(t.vpath, depth, owner, timeout)
	if conflict != nil {
		davError(w, 423, "already locked by "+conflict.Token)
		return
	}
	recordAuditReq(r, davEndpoint(r), AuditEntry{Action: "dav-lock", Name: t.vpath, Result: "ok"})
	davWriteLockResponse(w, l)
}

func davWriteLockResponse(w http.ResponseWriter, l *davLock) {
	secs := int64(time.Until(l.ExpiresAt) / time.Second)
	if secs < 0 {
		secs = 0
	}
	body := `<?xml version="1.0" encoding="utf-8"?>` +
		`<D:prop xmlns:D="DAV:"><D:lockdiscovery><D:activelock>` +
		`<D:locktype><D:write/></D:locktype>` +
		`<D:lockscope><D:exclusive/></D:lockscope>` +
		`<D:depth>` + l.Depth + `</D:depth>` +
		`<D:owner>` + xmlEscape(l.Owner) + `</D:owner>` +
		`<D:timeout>Second-` + strconv.FormatInt(secs, 10) + `</D:timeout>` +
		`<D:locktoken><D:href>` + xmlEscape(l.Token) + `</D:href></D:locktoken>` +
		`<D:lockroot><D:href>` + xmlEscape(l.Path) + `</D:href></D:lockroot>` +
		`</D:activelock></D:lockdiscovery></D:prop>`
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, body)
}

func davHandleUnlock(w http.ResponseWriter, r *http.Request, p davParsedPath, st Settings) {
	t, err := davResolve(p.segments, p.trailingSlash)
	if err != nil {
		if errors.Is(err, davNotFound) {
			davError(w, http.StatusNotFound, "not found")
			return
		}
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	tok := strings.TrimSpace(r.Header.Get("Lock-Token"))
	tok = strings.Trim(tok, "<>")
	if tok == "" {
		davError(w, http.StatusBadRequest, "Lock-Token header required")
		return
	}
	l, ok := davLocks.get(tok)
	if !ok || l.Path != t.vpath {
		davError(w, http.StatusConflict, "no such lock on this resource")
		return
	}
	davLocks.release(tok)
	recordAuditReq(r, davEndpoint(r), AuditEntry{Action: "dav-unlock", Name: t.vpath, Result: "ok"})
	w.WriteHeader(http.StatusNoContent)
}

// ---------------------------------------------------------------------------
// PROPPATCH
// ---------------------------------------------------------------------------

// davProtectedLocals are the live DAV: properties clients may
// not set or remove as dead properties. The check is
// namespace-aware: {urn:x}getcontentlength is a different property
// and is allowed.
var davProtectedLocals = map[string]bool{
	"resourcetype":       true,
	"getcontentlength":   true,
	"getcontenttype":     true,
	"getlastmodified":    true,
	"creationdate":       true,
	"getetag":            true,
	"supportedlock":      true,
	"lockdiscovery":      true,
	"displayname":        true,
	"source":             true,
	"getcontentlanguage": true,
}

// davInnerXML renders the inner XML of a node: its text plus its
// children re-encoded. Dead-property values are stored in this
// form and served back verbatim.
func davInnerXML(n *xNode) string {
	var b strings.Builder
	if strings.TrimSpace(n.Text) != "" {
		b.WriteString(xmlEscape(n.Text))
	}
	for _, c := range n.Children {
		out, err := xml.Marshal(c)
		if err == nil {
			b.Write(out)
		}
	}
	return b.String()
}

func davHandleProppatch(w http.ResponseWriter, r *http.Request, p davParsedPath, st Settings) {
	t, err := davResolve(p.segments, p.trailingSlash)
	if err != nil {
		if errors.Is(err, davNotFound) {
			davError(w, http.StatusNotFound, "not found")
			return
		}
		davError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !davCheckLock(w, r, t.vpath, false) {
		return
	}
	body, err := davReadXMLBody(r)
	if err != nil {
		davError(w, http.StatusBadRequest, err.Error())
		return
	}
	root, err := davParseXML(body)
	if err != nil || root.XMLName.Local != "propertyupdate" {
		davError(w, http.StatusBadRequest, "invalid PROPPATCH body")
		return
	}
	ownerType, ownerID := t.ownerType(), t.ownerID()
	// Per-property results, in request order.
	type propResult struct {
		name   string
		status string
	}
	var results []propResult
	for _, op := range root.Children {
		set := op.XMLName.Local == "set"
		remove := op.XMLName.Local == "remove"
		if !set && !remove {
			continue
		}
		prop := op.child("prop")
		if prop == nil {
			continue
		}
		for _, c := range prop.Children {
			name := davPropName(c.XMLName)
			if (c.XMLName.Space == "DAV:" || c.XMLName.Space == "") && davProtectedLocals[c.XMLName.Local] {
				results = append(results, propResult{name, "HTTP/1.1 403 Forbidden"})
				continue
			}
			if set {
				if err := store.SetProp(ownerType, ownerID, name, davInnerXML(c)); err != nil {
					results = append(results, propResult{name, "HTTP/1.1 500 Internal Server Error"})
					continue
				}
				results = append(results, propResult{name, "HTTP/1.1 200 OK"})
			} else {
				// Removing a property that is not set is a no-op
				// success (common server behaviour).
				store.DeleteProp(ownerType, ownerID, name)
				results = append(results, propResult{name, "HTTP/1.1 200 OK"})
			}
		}
	}
	// Group results by status, preserving the request order within
	// each group.
	byStatus := map[string][]string{}
	var order []string
	for _, res := range results {
		if _, ok := byStatus[res.status]; !ok {
			order = append(order, res.status)
		}
		byStatus[res.status] = append(byStatus[res.status], res.name)
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="utf-8"?>` +
		`<D:multistatus xmlns:D="DAV:">` +
		`<D:response><D:href>` + xmlEscape(davHref(davPrefix, davPathSegments(t))) + `</D:href>`)
	nsIndex := map[string]string{}
	nsCounter := 0
	for _, status := range order {
		props := map[string]string{}
		for _, n := range byStatus[status] {
			props[n] = ""
		}
		b.WriteString(davPropstat(props, status, nsIndex, &nsCounter))
	}
	b.WriteString(`</D:response></D:multistatus>`)
	recordAuditReq(r, davEndpoint(r), AuditEntry{Action: "dav-proppatch", Name: t.vpath, Result: "ok"})
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(207)
	fmt.Fprint(w, b.String())
}
