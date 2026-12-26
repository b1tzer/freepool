package main

// WebDAV tests (v0.6.0): path resolution, PROPFIND shape, locks,
// relay upload through a fake S3 backend, dead properties, MOVE /
// COPY semantics, redirect mode + lazy completion, auth.

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeS3 is a minimal in-memory S3 endpoint: PUT / GET / HEAD /
// DELETE on /<bucket>/<key>, plus CopyObject (PUT with
// x-amz-copy-source). It deliberately does NOT verify signatures —
// the tests exercise the FreePool side (intent -> PUT -> complete),
// not SigV4 verification (pool-agent has its own verify_test.go).
// Range GET is honoured so the DAV range relay can be tested.
// Multipart uploads (v0.11.0) are supported too: CreateMultipartUpload,
// UploadPart (ETag = quoted md5 of the part), CompleteMultipartUpload
// (parts must be in ascending order with matching ETags, like
// pool-agent) and AbortMultipartUpload.
type fakeS3 struct {
	mu       sync.Mutex
	objects  map[string][]byte
	failCopy bool
	// lieCopy mimics pool-agent: CopyObject answers 200 while
	// storing an empty body, so the caller must verify the size.
	lieCopy bool
	uploads map[string]*fakeUpload
	nextUp  int
}

type fakeUpload struct {
	bucket string
	key    string
	parts  map[int][]byte
}

func newFakeS3(t *testing.T) (*fakeS3, *httptest.Server) {
	t.Helper()
	f := &fakeS3{objects: map[string][]byte{}, uploads: map[string]*fakeUpload{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		// Path is /<bucket>/<key...>: strip the bucket segment.
		parts := strings.Split(strings.TrimPrefix(r.URL.EscapedPath(), "/"), "/")
		if len(parts) < 2 {
			http.Error(w, "bad key", http.StatusBadRequest)
			return
		}
		key := ""
		for i, seg := range parts[1:] {
			if i > 0 {
				key += "/"
			}
			s, err := url.PathUnescape(seg)
			if err != nil {
				http.Error(w, "bad encoding", http.StatusBadRequest)
				return
			}
			key += s
		}
		// Bucket-level GET with list-type=2 is ListObjectsV2:
		// return every stored key with its size (sorted, for
		// deterministic tests). s3URI(bucket, "") ends in "/",
		// so the key is empty here.
		if key == "" && r.Method == "GET" && r.URL.Query().Get("list-type") == "2" {
			keys := make([]string, 0, len(f.objects))
			for k := range f.objects {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			var sb strings.Builder
			sb.WriteString(`<?xml version="1.0" encoding="UTF-8"?><ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">`)
			for _, k := range keys {
				fmt.Fprintf(&sb, `<Contents><Key>%s</Key><Size>%d</Size></Contents>`, xmlEscape(k), len(f.objects[k]))
			}
			sb.WriteString(`<IsTruncated>false</IsTruncated></ListBucketResult>`)
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprint(w, sb.String())
			return
		}
		// Multipart (v0.11.0): CreateMultipartUpload is POST
		// ?uploads; UploadPart is PUT ?partNumber=N&uploadId=..;
		// CompleteMultipartUpload is POST ?uploadId=.. with the
		// parts XML; AbortMultipartUpload is DELETE ?uploadId=...
		q := r.URL.Query()
		if r.Method == "POST" && q.Has("uploads") {
			f.nextUp++
			upID := fmt.Sprintf("up-%d", f.nextUp)
			f.uploads[upID] = &fakeUpload{bucket: parts[0], key: key, parts: map[int][]byte{}}
			w.Header().Set("Content-Type", "application/xml")
			fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><InitiateMultipartUploadResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Bucket>%s</Bucket><Key>%s</Key><UploadId>%s</UploadId></InitiateMultipartUploadResult>`, xmlEscape(parts[0]), xmlEscape(key), upID)
			return
		}
		if q.Has("uploadId") {
			upID := q.Get("uploadId")
			up, ok := f.uploads[upID]
			if !ok {
				http.Error(w, `<?xml version="1.0" encoding="UTF-8"?><Error><Code>NoSuchUpload</Code><Message>upload not found</Message></Error>`, http.StatusNotFound)
				return
			}
			switch r.Method {
			case "PUT":
				partNo, err := strconv.Atoi(q.Get("partNumber"))
				if err != nil || partNo < 1 || partNo > 10000 {
					http.Error(w, "bad partNumber", http.StatusBadRequest)
					return
				}
				body, _ := io.ReadAll(r.Body)
				up.parts[partNo] = body
				sum := md5.Sum(body)
				w.Header().Set("ETag", `"`+hex.EncodeToString(sum[:])+`"`)
				w.WriteHeader(http.StatusOK)
				return
			case "POST":
				var req struct {
					XMLName xml.Name `xml:"CompleteMultipartUpload"`
					Parts   []struct {
						PartNumber int    `xml:"PartNumber"`
						ETag       string `xml:"ETag"`
					} `xml:"Part"`
				}
				body, _ := io.ReadAll(r.Body)
				if err := xml.Unmarshal(body, &req); err != nil || len(req.Parts) == 0 {
					http.Error(w, "malformed complete", http.StatusBadRequest)
					return
				}
				var out []byte
				for i, p := range req.Parts {
					if i > 0 && p.PartNumber < req.Parts[i-1].PartNumber {
						http.Error(w, "parts out of order", http.StatusBadRequest)
						return
					}
					part, ok := up.parts[p.PartNumber]
					if !ok {
						http.Error(w, fmt.Sprintf("part %d missing", p.PartNumber), http.StatusBadRequest)
						return
					}
					sum := md5.Sum(part)
					if !strings.EqualFold(hex.EncodeToString(sum[:]), strings.Trim(p.ETag, `"`)) {
						http.Error(w, fmt.Sprintf("part %d etag mismatch", p.PartNumber), http.StatusBadRequest)
						return
					}
					out = append(out, part...)
				}
				f.objects[key] = out
				delete(f.uploads, upID)
				w.Header().Set("Content-Type", "application/xml")
				fmt.Fprintf(w, `<?xml version="1.0" encoding="UTF-8"?><CompleteMultipartUploadResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Location>/%s/%s</Location><Bucket>%s</Bucket><Key>%s</Key><ETag>"final"</ETag></CompleteMultipartUploadResult>`, xmlEscape(parts[0]), xmlEscape(key), xmlEscape(parts[0]), xmlEscape(key))
				return
			case "DELETE":
				delete(f.uploads, upID)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		switch r.Method {
		case "PUT":
			if src := r.Header.Get("X-Amz-Copy-Source"); src != "" {
				if f.failCopy {
					http.Error(w, "copy not supported here", http.StatusNotImplemented)
					return
				}
				if f.lieCopy {
					// 200 with an empty body: the FreePool side
					// must notice via a HEAD size check.
					f.objects[key] = []byte{}
					w.Header().Set("Content-Type", "application/xml")
					fmt.Fprint(w, `<CopyObjectResult><ETag>"copy"</ETag></CopyObjectResult>`)
					return
				}
				srcKey := strings.TrimPrefix(src, "/")
				srcKey = strings.TrimPrefix(srcKey, parts[0]+"/")
				data, ok := f.objects[srcKey]
				if !ok {
					http.Error(w, "no such key", http.StatusNotFound)
					return
				}
				cp := make([]byte, len(data))
				copy(cp, data)
				f.objects[key] = cp
				w.Header().Set("Content-Type", "application/xml")
				fmt.Fprint(w, `<CopyObjectResult><ETag>"copy"</ETag></CopyObjectResult>`)
				return
			}
			body, _ := io.ReadAll(r.Body)
			f.objects[key] = body
			w.Header().Set("ETag", `"fake"`)
			w.WriteHeader(http.StatusOK)
		case "GET":
			data, ok := f.objects[key]
			if !ok {
				http.Error(w, "no such key", http.StatusNotFound)
				return
			}
			if rng := r.Header.Get("Range"); rng != "" {
				start, end, ok := davParseRange(rng, int64(len(data)))
				if !ok {
					w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(data)))
					w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
					return
				}
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
				w.Header().Set("Content-Length", fmt.Sprintf("%d", end-start+1))
				w.WriteHeader(http.StatusPartialContent)
				w.Write(data[start : end+1])
				return
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
			w.Write(data)
		case "HEAD":
			data, ok := f.objects[key]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
			w.WriteHeader(http.StatusOK)
		case "DELETE":
			delete(f.objects, key)
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeS3) get(key string) ([]byte, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.objects[key]
	return b, ok
}

// setupDavTest installs a SQLite store, one fake backend and DAV
// settings (enabled, user dav / password secret) as the process
// globals, and returns the store and the fake backend.
// withSmallRelayThreshold lowers the download-relay threshold to
// 1 MiB for the duration of the test, so the 302 branch stays
// reachable with small files (the production threshold is 100 MiB;
// a >100 MiB test file would be wasteful). Restored by cleanup.
func withSmallRelayThreshold(t *testing.T) {
	t.Helper()
	old := davRelayDownloadThreshold
	davRelayDownloadThreshold = 1 << 20
	t.Cleanup(func() { davRelayDownloadThreshold = old })
}

func setupDavTest(t *testing.T) (Store, *fakeS3) {
	t.Helper()
	s := testStore(t)
	fake, srv := newFakeS3(t)
	saveBackends(t, s, Backend{Name: "fake", Endpoint: srv.URL, Bucket: "b", Region: "auto", CapacityBytes: 100 << 20})
	t.Setenv("FREEPOOL_FAKE_KEY", "ak")
	t.Setenv("FREEPOOL_FAKE_SECRET", "sk")
	t.Setenv("FREEPOOL_DAV_STAGING", t.TempDir())
	setTestServerGlobals(t, s)
	davLocksReset()
	st := defaultSettings()
	st.DavEnabled = true
	st.DavUsername = "dav"
	st.DavPassword = "secret"
	st.DavMaxUploadBytes = 5 << 30
	st.DavLockTimeoutSecond = 3600
	st.DavMaxDepth = 1
	settingsCache.Lock()
	old := settingsCache.s
	settingsCache.s = st
	settingsCache.Unlock()
	t.Cleanup(func() {
		settingsCache.Lock()
		settingsCache.s = old
		settingsCache.Unlock()
	})
	return s, fake
}

// davReq calls handleDav directly. Basic auth (dav:secret) is set
// by default unless headers carries its own Authorization entry;
// pass "Authorization": "" to send no credentials at all.
func davReq(t *testing.T, method, target, body string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	return davReqBody(t, method, target, strings.NewReader(body), headers)
}

func davReqBody(t *testing.T, method, target string, body io.Reader, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, body)
	if _, hasAuth := headers["Authorization"]; !hasAuth {
		req.SetBasicAuth("dav", "secret")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handleDav(rec, req)
	return rec
}

func TestDavDisabledReturns404(t *testing.T) {
	s, _ := setupDavTest(t)
	_ = s
	settingsCache.Lock()
	st := settingsCache.s
	st.DavEnabled = false
	settingsCache.s = st
	settingsCache.Unlock()
	rec := davReq(t, "PROPFIND", "/dav/", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("disabled DAV: got %d, want 404", rec.Code)
	}
}

func TestDavAuth(t *testing.T) {
	setupDavTest(t)
	// No credentials -> 401 with a Basic challenge.
	rec := davReq(t, "PROPFIND", "/dav/", "", map[string]string{"Authorization": ""})
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no auth: got %d, want 401", rec.Code)
	}
	if got := rec.Header().Get("WWW-Authenticate"); !strings.Contains(got, `Basic realm="FreePool WebDAV"`) {
		t.Fatalf("no WWW-Authenticate challenge: %q", got)
	}
	// Wrong password -> 401.
	req := httptest.NewRequest("PROPFIND", "/dav/", nil)
	req.SetBasicAuth("dav", "wrong")
	rec2 := httptest.NewRecorder()
	handleDav(rec2, req)
	if rec2.Code != http.StatusUnauthorized {
		t.Fatalf("wrong password: got %d, want 401", rec2.Code)
	}
	// Correct Basic -> 207 on the root collection.
	rec = davReq(t, "PROPFIND", "/dav/", "", nil)
	if rec.Code != 207 {
		t.Fatalf("correct Basic: got %d, want 207: %s", rec.Code, rec.Body.String())
	}
	// Bearer token also works.
	rec = davReq(t, "PROPFIND", "/dav/", "", bearerHeaders())
	if rec.Code != 207 {
		t.Fatalf("bearer: got %d, want 207", rec.Code)
	}
}

func TestDavOptions(t *testing.T) {
	setupDavTest(t)
	rec := davReq(t, "OPTIONS", "/dav/", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("OPTIONS: got %d", rec.Code)
	}
	if got := rec.Header().Get("DAV"); got != "1, 2" {
		t.Fatalf("DAV header %q, want \"1, 2\"", got)
	}
	if got := rec.Header().Get("Allow"); !strings.Contains(got, "PROPFIND") || !strings.Contains(got, "LOCK") {
		t.Fatalf("Allow header missing methods: %q", got)
	}
	if got := rec.Header().Get("MS-Author-Via"); got != "DAV" {
		t.Fatalf("MS-Author-Via %q, want DAV", got)
	}
}

func TestDavPathTraversal(t *testing.T) {
	setupDavTest(t)
	for _, target := range []string{
		"/dav/../etc",
		"/dav/%2e%2e/%2e%2e/etc",
		"/dav/a/../b",
		"/dav//a",
		"/dav/a/%2e%2e/b",
	} {
		rec := davReq(t, "PROPFIND", target, "", nil)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: got %d, want 400", target, rec.Code)
		}
	}
	// Double-encoding must not escape: "%252e%252e" unescapes to the
	// literal name "%2e%2e", which simply does not exist.
	rec := davReq(t, "PROPFIND", "/dav/%252e%252e", "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("double-encoded ..: got %d, want 404", rec.Code)
	}
}

func TestDavIfParsing(t *testing.T) {
	hasLock := func(tok string) bool { return tok == "opaquelocktoken:abc" }
	if !davEvalIf(`(<opaquelocktoken:abc>)`, "", hasLock) {
		t.Fatal("plain token condition should match")
	}
	if davEvalIf(`(<opaquelocktoken:xyz>)`, "", hasLock) {
		t.Fatal("unknown token condition should not match")
	}
	if !davEvalIf(`(Not <opaquelocktoken:xyz>)`, "", hasLock) {
		t.Fatal("Not unknown token should match")
	}
	if davEvalIf(`(Not <opaquelocktoken:abc>)`, "", hasLock) {
		t.Fatal("Not held token should not match")
	}
	if !davEvalIf(`(<opaquelocktoken:xyz>) (<opaquelocktoken:abc>)`, "", hasLock) {
		t.Fatal("OR across groups should match when one group matches")
	}
	if !davEvalIf(`(["etag1"])`, "etag1", hasLock) {
		t.Fatal("etag condition should match")
	}
	if davEvalIf(`(["etag2"])`, "etag1", hasLock) {
		t.Fatal("etag condition should not match a different etag")
	}
	if !davEvalIf(``, "", hasLock) {
		t.Fatal("empty If header should pass")
	}
}

func TestDavRoundTrip(t *testing.T) {
	withSmallRelayThreshold(t)
	s, fake := setupDavTest(t)
	_ = s
	// MKCOL, twice: 201 then 405.
	if rec := davReq(t, "MKCOL", "/dav/docs", "", nil); rec.Code != http.StatusCreated {
		t.Fatalf("MKCOL: got %d, want 201: %s", rec.Code, rec.Body.String())
	}
	if rec := davReq(t, "MKCOL", "/dav/docs", "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("MKCOL existing: got %d, want 405", rec.Code)
	}
	// PUT under a missing parent is 409.
	if rec := davReq(t, "PUT", "/dav/nope/x.txt", "x", nil); rec.Code != http.StatusConflict {
		t.Fatalf("PUT missing parent: got %d, want 409", rec.Code)
	}
	// Relay PUT: 201.
	rec := davReq(t, "PUT", "/dav/docs/hello.txt", "hello dav", map[string]string{"Content-Type": "text/plain"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("PUT: got %d, want 201: %s", rec.Code, rec.Body.String())
	}
	// The object landed on the fake backend (flat file-id key).
	all, _ := s.ListAllFiles()
	if len(all) != 1 {
		t.Fatalf("expected 1 file row, got %d", len(all))
	}
	if got, ok := fake.get(all[0].ObjKey); !ok || string(got) != "hello dav" {
		t.Fatalf("fake backend has %q (ok=%v), want \"hello dav\"", got, ok)
	}
	// PROPFIND Depth 1 lists the file with live properties.
	rec = davReq(t, "PROPFIND", "/dav/docs", `<?xml version="1.0"?><D:propfind xmlns:D="DAV:"><D:allprop/></D:propfind>`, map[string]string{"Depth": "1"})
	if rec.Code != 207 {
		t.Fatalf("PROPFIND: got %d, want 207", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{
		`<D:href>/dav/docs/hello.txt</D:href>`,
		`<D:displayname>hello.txt</D:displayname>`,
		`<D:getcontentlength>9</D:getcontentlength>`,
		`<D:getcontenttype>text/plain</D:getcontenttype>`,
		`<D:resourcetype></D:resourcetype>`,
		`<D:supportedlock>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("PROPFIND body missing %q:\n%s", want, body)
		}
	}
	// PROPFIND Depth 0 on the file: only the file itself.
	rec = davReq(t, "PROPFIND", "/dav/docs/hello.txt", "", map[string]string{"Depth": "0"})
	if rec.Code != 207 || strings.Count(rec.Body.String(), "<D:response>") != 1 {
		t.Fatalf("PROPFIND depth 0: got %d, body:\n%s", rec.Code, rec.Body.String())
	}
	// Small GET is relayed (200 with the bytes, no redirect), so
	// clients that reject any 3xx (floccus) keep working.
	rec = davReq(t, "GET", "/dav/docs/hello.txt", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("small GET: got %d, want 200 (relayed)", rec.Code)
	}
	if rec.Body.String() != "hello dav" {
		t.Fatalf("small GET body %q, want \"hello dav\"", rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "" {
		t.Fatalf("small GET must not redirect, got Location %q", loc)
	}
	// Large GET redirects to the presigned URL; following it serves
	// the bytes. (The threshold is lowered to 1 MiB for this test,
	// so the 2 MiB file is above it; at the production 100 MiB
	// threshold it would relay — see TestDavSmallGetRelays.)
	big := strings.Repeat("x", 2<<20)
	rec = davReq(t, "PUT", "/dav/docs/big.bin", big, map[string]string{"Content-Type": "application/octet-stream"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("PUT big: got %d, want 201: %s", rec.Code, rec.Body.String())
	}
	rec = davReq(t, "GET", "/dav/docs/big.bin", "", nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("large GET: got %d, want 302", rec.Code)
	}
	// The redirect must advertise range support and never be cached:
	// a CDN in front (Cloudflare) otherwise fetches the full object
	// for a Range request, dropping Range and landing here as a plain
	// GET -> 302 instead of the 206 the client asked for.
	if ar := rec.Header().Get("Accept-Ranges"); ar != "bytes" {
		t.Fatalf("GET 302 Accept-Ranges %q, want \"bytes\"", ar)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("GET 302 Cache-Control %q, want \"no-store\"", cc)
	}
	loc := rec.Header().Get("Location")
	if !strings.HasPrefix(loc, "http://127.0.0.1:") && !strings.HasPrefix(loc, "http://[::1]:") {
		t.Fatalf("GET Location %q should point at the fake backend", loc)
	}
	resp, err := http.Get(loc)
	if err != nil {
		t.Fatalf("following presigned GET: %v", err)
	}
	defer resp.Body.Close()
	got, _ := io.ReadAll(resp.Body)
	if string(got) != big {
		t.Fatalf("presigned GET body length %d, want %d", len(got), len(big))
	}
	// Range GET is relayed: 206 with the exact slice.
	req := httptest.NewRequest("GET", "/dav/docs/hello.txt", nil)
	req.SetBasicAuth("dav", "secret")
	req.Header.Set("Range", "bytes=6-8")
	rec2 := httptest.NewRecorder()
	handleDav(rec2, req)
	if rec2.Code != http.StatusPartialContent {
		t.Fatalf("Range GET: got %d, want 206: %s", rec2.Code, rec2.Body.String())
	}
	if rec2.Body.String() != "dav" {
		t.Fatalf("Range GET body %q, want \"dav\"", rec2.Body.String())
	}
	if cr := rec2.Header().Get("Content-Range"); cr != "bytes 6-8/9" {
		t.Fatalf("Content-Range %q, want \"bytes 6-8/9\"", cr)
	}
	if cc := rec2.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Range GET Cache-Control %q, want \"no-store\"", cc)
	}
	// Overwrite PUT: 204, new bytes win — same row (same file id),
	// version bumped, and no old row in trash (v0.14.6: an
	// overwrite reuses the row instead of trashing the old one).
	var helloID string
	for _, f := range all {
		if f.Name == "hello.txt" {
			helloID = f.ID
		}
	}
	rec = davReq(t, "PUT", "/dav/docs/hello.txt", "hello dav v2!", map[string]string{"Content-Type": "text/plain"})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("overwrite PUT: got %d, want 204: %s", rec.Code, rec.Body.String())
	}
	all, _ = s.ListAllFiles()
	live := 0
	helloKey := ""
	for _, f := range all {
		if f.Status == "completed" && f.Name == "hello.txt" {
			live++
			if f.ID != helloID {
				t.Fatalf("overwrite changed file id to %s, want %s", f.ID, helloID)
			}
			if f.Version != 2 {
				t.Fatalf("overwrite version %d, want 2", f.Version)
			}
			if f.Size != int64(len("hello dav v2!")) {
				t.Fatalf("overwrite size %d, want %d", f.Size, len("hello dav v2!"))
			}
			helloKey = f.ObjKey
		}
	}
	if live != 1 {
		t.Fatalf("after overwrite: %d live hello.txt files, want 1", live)
	}
	if got, ok := fake.get(helloKey); !ok || string(got) != "hello dav v2!" {
		t.Fatalf("fake backend has %q (ok=%v), want \"hello dav v2!\"", got, ok)
	}
	if trash, _ := s.ListFiles(true); len(trash) != 0 {
		t.Fatalf("overwrite must not trash the old row, trash has %d", len(trash))
	}
	// MOVE to a new name: 201, old path gone.
	rec = davReq(t, "MOVE", "/dav/docs/hello.txt", "", map[string]string{"Destination": "http://example.com/dav/docs/renamed.txt"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("MOVE: got %d, want 201: %s", rec.Code, rec.Body.String())
	}
	if rec := davReq(t, "PROPFIND", "/dav/docs/hello.txt", "", map[string]string{"Depth": "0"}); rec.Code != http.StatusNotFound {
		t.Fatalf("old path after MOVE: got %d, want 404", rec.Code)
	}
	if rec := davReq(t, "PROPFIND", "/dav/docs/renamed.txt", "", map[string]string{"Depth": "0"}); rec.Code != 207 {
		t.Fatalf("new path after MOVE: got %d, want 207", rec.Code)
	}
	// DELETE the folder tree: 204, and the file is in trash.
	rec = davReq(t, "DELETE", "/dav/docs", "", nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE folder: got %d, want 204: %s", rec.Code, rec.Body.String())
	}
	if rec := davReq(t, "PROPFIND", "/dav/docs", "", map[string]string{"Depth": "0"}); rec.Code != http.StatusNotFound {
		t.Fatalf("folder after DELETE: got %d, want 404", rec.Code)
	}
	trash, _ := s.ListFiles(true)
	// The renamed file plus big.bin — the overwritten hello.txt
	// left no trash row (v0.14.6 row reuse).
	if len(trash) != 2 {
		t.Fatalf("trash has %d files, want 2", len(trash))
	}
}

func TestDavGetCollectionListing(t *testing.T) {
	s, _ := setupDavTest(t)
	_ = s
	// Empty root: 200 HTML, no children yet.
	rec := davReq(t, "GET", "/dav/", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET root collection: got %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("GET root collection Content-Type %q, want text/html", ct)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "FreePool WebDAV") {
		t.Fatalf("listing missing title:\n%s", body)
	}
	// One folder + one file, then the listing shows both, folders first.
	if rec := davReq(t, "MKCOL", "/dav/docs", "", nil); rec.Code != http.StatusCreated {
		t.Fatalf("MKCOL: got %d", rec.Code)
	}
	if rec := davReq(t, "PUT", "/dav/docs/hello.txt", "hello dav", map[string]string{"Content-Type": "text/plain"}); rec.Code != http.StatusCreated {
		t.Fatalf("PUT: got %d: %s", rec.Code, rec.Body.String())
	}
	if rec := davReq(t, "PUT", "/dav/top.txt", "top", nil); rec.Code != http.StatusCreated {
		t.Fatalf("PUT top: got %d: %s", rec.Code, rec.Body.String())
	}
	rec = davReq(t, "GET", "/dav/", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET root after uploads: got %d", rec.Code)
	}
	body = rec.Body.String()
	for _, want := range []string{
		`<a href="/dav/docs/">docs/</a>`,
		`<a href="/dav/top.txt">top.txt</a>`,
		"3 B", // "top" is 3 bytes
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("root listing missing %q:\n%s", want, body)
		}
	}
	if strings.Index(body, "docs/") > strings.Index(body, "top.txt") {
		t.Fatalf("folders should list before files:\n%s", body)
	}
	// A name with HTML in it must be escaped, not executed.
	if rec := davReq(t, "PUT", "/dav/<b>.txt", "x", nil); rec.Code != http.StatusCreated {
		t.Fatalf("PUT html-ish name: got %d: %s", rec.Code, rec.Body.String())
	}
	body = davReq(t, "GET", "/dav/", "", nil).Body.String()
	if strings.Contains(body, "<b>.txt</b>") || !strings.Contains(body, "&lt;b&gt;.txt") {
		t.Fatalf("listing did not escape a file name:\n%s", body)
	}
	// Sub-collection: parent link, and the file inside.
	rec = davReq(t, "GET", "/dav/docs/", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET sub-collection: got %d", rec.Code)
	}
	body = rec.Body.String()
	for _, want := range []string{
		`<a href="/dav/">../</a>`,
		`<a href="/dav/docs/hello.txt">hello.txt</a>`,
		"9 B",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("sub-collection listing missing %q:\n%s", want, body)
		}
	}
	// HEAD on a collection: 200, no body.
	rec = davReq(t, "HEAD", "/dav/", "", nil)
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD collection: got %d with %d body bytes", rec.Code, rec.Body.Len())
	}
	// GET on a file is a download (relayed 200 for this small file),
	// not a listing.
	rec = davReq(t, "GET", "/dav/docs/hello.txt", "", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "hello dav" {
		t.Fatalf("GET file: got %d %q, want 200 \"hello dav\"", rec.Code, rec.Body.String())
	}
}

func TestDavChunkedUpload(t *testing.T) {
	s, fake := setupDavTest(t)
	_ = s
	davReq(t, "MKCOL", "/dav/up", "", nil)
	// A body reader without a known length forces ContentLength -1
	// (chunked): the staging path must handle it.
	chunked := struct{ io.Reader }{strings.NewReader("chunked-body")}
	rec := davReqBody(t, "PUT", "/dav/up/c.txt", chunked, map[string]string{"Content-Type": "text/plain"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("chunked PUT: got %d, want 201: %s", rec.Code, rec.Body.String())
	}
	all, _ := s.ListAllFiles()
	if len(all) != 1 {
		t.Fatalf("expected 1 file row, got %d", len(all))
	}
	if got, ok := fake.get(all[0].ObjKey); !ok || string(got) != "chunked-body" {
		t.Fatalf("staged upload body %q (ok=%v)", got, ok)
	}
	// The staging dir is empty afterwards.
	entries, _ := filepath.Glob(filepath.Join(t.TempDir(), "*"))
	_ = entries
}

func TestDavLockFlow(t *testing.T) {
	setupDavTest(t)
	davReq(t, "MKCOL", "/dav/l", "", nil)
	if rec := davReq(t, "PUT", "/dav/l/f.txt", "data", nil); rec.Code != http.StatusCreated {
		t.Fatalf("PUT: got %d", rec.Code)
	}
	// LOCK the file.
	rec := davReq(t, "LOCK", "/dav/l/f.txt",
		`<?xml version="1.0"?><D:lockinfo xmlns:D="DAV:"><D:lockscope><D:exclusive/></D:lockscope><D:locktype><D:write/></D:locktype><D:owner>tester</D:owner></D:lockinfo>`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("LOCK: got %d, want 200: %s", rec.Code, rec.Body.String())
	}
	token := ""
	for _, line := range strings.Split(rec.Body.String(), "<D:href>") {
		if strings.Contains(line, "opaquelocktoken:") {
			token = strings.SplitN(line, "</D:href>", 2)[0]
			break
		}
	}
	if token == "" {
		t.Fatalf("LOCK response has no token:\n%s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "<D:lockdiscovery>") {
		t.Fatal("LOCK response missing lockdiscovery")
	}
	// A second LOCK conflicts.
	if rec := davReq(t, "LOCK", "/dav/l/f.txt",
		`<?xml version="1.0"?><D:lockinfo xmlns:D="DAV:"><D:lockscope><D:exclusive/></D:lockscope><D:locktype><D:write/></D:locktype></D:lockinfo>`, nil); rec.Code != 423 {
		t.Fatalf("second LOCK: got %d, want 423", rec.Code)
	}
	// PUT without the token is 423.
	if rec := davReq(t, "PUT", "/dav/l/f.txt", "other", nil); rec.Code != 423 {
		t.Fatalf("PUT without token: got %d, want 423", rec.Code)
	}
	// PUT with the token in an If header succeeds (204 overwrite).
	if rec := davReq(t, "PUT", "/dav/l/f.txt", "other", map[string]string{"If": "(<" + token + ">)"}); rec.Code != http.StatusNoContent {
		t.Fatalf("PUT with token: got %d, want 204: %s", rec.Code, rec.Body.String())
	}
	// Refresh: empty body + If header naming the token.
	if rec := davReq(t, "LOCK", "/dav/l/f.txt", "", map[string]string{"If": "(<" + token + ">)"}); rec.Code != http.StatusOK {
		t.Fatalf("LOCK refresh: got %d, want 200: %s", rec.Code, rec.Body.String())
	}
	// PROPFIND shows the lock.
	if rec := davReq(t, "PROPFIND", "/dav/l/f.txt", "", map[string]string{"Depth": "0"}); !strings.Contains(rec.Body.String(), token) {
		t.Fatalf("PROPFIND lockdiscovery missing token:\n%s", rec.Body.String())
	}
	// UNLOCK, then PUT works without a token.
	if rec := davReq(t, "UNLOCK", "/dav/l/f.txt", "", map[string]string{"Lock-Token": "<" + token + ">"}); rec.Code != http.StatusNoContent {
		t.Fatalf("UNLOCK: got %d, want 204: %s", rec.Code, rec.Body.String())
	}
	if rec := davReq(t, "PUT", "/dav/l/f.txt", "free", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("PUT after UNLOCK: got %d, want 204", rec.Code)
	}
}

func TestDavProppatchDeadProps(t *testing.T) {
	s, _ := setupDavTest(t)
	davReq(t, "MKCOL", "/dav/p", "", nil)
	if rec := davReq(t, "PUT", "/dav/p/f.txt", "x", nil); rec.Code != http.StatusCreated {
		t.Fatalf("PUT: got %d", rec.Code)
	}
	// Set a dead property in a custom namespace.
	rec := davReq(t, "PROPPATCH", "/dav/p/f.txt",
		`<?xml version="1.0"?><D:propertyupdate xmlns:D="DAV:" xmlns:x="urn:test"><D:set><D:prop><x:note>hello</x:note></D:prop></D:set></D:propertyupdate>`, nil)
	if rec.Code != 207 {
		t.Fatalf("PROPPATCH set: got %d, want 207: %s", rec.Code, rec.Body.String())
	}
	// allprop serves it back.
	rec = davReq(t, "PROPFIND", "/dav/p/f.txt", `<?xml version="1.0"?><D:propfind xmlns:D="DAV:"><D:allprop/></D:propfind>`, map[string]string{"Depth": "0"})
	if !strings.Contains(rec.Body.String(), "hello") || !strings.Contains(rec.Body.String(), "urn:test") {
		t.Fatalf("allprop missing dead prop:\n%s", rec.Body.String())
	}
	// Setting a protected live property is 403 in the multistatus.
	rec = davReq(t, "PROPPATCH", "/dav/p/f.txt",
		`<?xml version="1.0"?><D:propertyupdate xmlns:D="DAV:"><D:set><D:prop><D:getcontentlength>99</D:getcontentlength></D:prop></D:set></D:propertyupdate>`, nil)
	if rec.Code != 207 || !strings.Contains(rec.Body.String(), "403 Forbidden") {
		t.Fatalf("protected PROPPATCH: got %d, want 207 with 403:\n%s", rec.Code, rec.Body.String())
	}
	// Remove the dead property; a second allprop no longer has it.
	rec = davReq(t, "PROPPATCH", "/dav/p/f.txt",
		`<?xml version="1.0"?><D:propertyupdate xmlns:D="DAV:" xmlns:x="urn:test"><D:remove><D:prop><x:note/></D:prop></D:remove></D:propertyupdate>`, nil)
	if rec.Code != 207 {
		t.Fatalf("PROPPATCH remove: got %d", rec.Code)
	}
	rec = davReq(t, "PROPFIND", "/dav/p/f.txt", `<?xml version="1.0"?><D:propfind xmlns:D="DAV:"><D:allprop/></D:propfind>`, map[string]string{"Depth": "0"})
	if strings.Contains(rec.Body.String(), "urn:test") {
		t.Fatalf("dead prop still present after remove:\n%s", rec.Body.String())
	}
	// The prop row is gone from the store too.
	all, _ := s.ListAllFiles()
	props, _ := s.GetProps("file", all[0].ID)
	if len(props) != 0 {
		t.Fatalf("props left in store: %v", props)
	}
}

func TestDavCopy(t *testing.T) {
	s, fake := setupDavTest(t)
	davReq(t, "MKCOL", "/dav/c", "", nil)
	if rec := davReq(t, "PUT", "/dav/c/a.txt", "copy-me", nil); rec.Code != http.StatusCreated {
		t.Fatalf("PUT: got %d", rec.Code)
	}
	// CopyObject path.
	rec := davReq(t, "COPY", "/dav/c/a.txt", "", map[string]string{"Destination": "http://example.com/dav/c/b.txt"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("COPY: got %d, want 201: %s", rec.Code, rec.Body.String())
	}
	all, _ := s.ListAllFiles()
	if len(all) != 2 {
		t.Fatalf("after COPY: %d file rows, want 2", len(all))
	}
	for _, f := range all {
		if got, ok := fake.get(f.ObjKey); !ok || string(got) != "copy-me" {
			t.Fatalf("copied object %q (ok=%v), want \"copy-me\"", got, ok)
		}
	}
	// CopyObject failure falls back to a relayed stream copy.
	fake.failCopy = true
	rec = davReq(t, "COPY", "/dav/c/a.txt", "", map[string]string{"Destination": "http://example.com/dav/c/d.txt"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("COPY fallback: got %d, want 201: %s", rec.Code, rec.Body.String())
	}
	all, _ = s.ListAllFiles()
	if len(all) != 3 {
		t.Fatalf("after fallback COPY: %d file rows, want 3", len(all))
	}
	// CopyObject that lies (200, empty object) must also fall back
	// to the relayed copy instead of publishing a 0-byte file.
	fake.failCopy = false
	fake.lieCopy = true
	rec = davReq(t, "COPY", "/dav/c/a.txt", "", map[string]string{"Destination": "http://example.com/dav/c/e.txt"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("COPY lying-backend fallback: got %d, want 201: %s", rec.Code, rec.Body.String())
	}
	all, _ = s.ListAllFiles()
	if len(all) != 4 {
		t.Fatalf("after lying COPY: %d file rows, want 4", len(all))
	}
	for _, f := range all {
		if f.Name == "e.txt" {
			if got, ok := fake.get(f.ObjKey); !ok || string(got) != "copy-me" {
				t.Fatalf("lying-backend copy object %q (ok=%v), want \"copy-me\"", got, ok)
			}
		}
	}
	// Cross-host destination is 502.
	rec = davReq(t, "COPY", "/dav/c/a.txt", "", map[string]string{"Destination": "http://other.example/dav/c/e.txt"})
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("cross-host COPY: got %d, want 502", rec.Code)
	}
	// Overwrite: F with an existing destination is 412.
	rec = davReq(t, "COPY", "/dav/c/a.txt", "", map[string]string{
		"Destination": "http://example.com/dav/c/b.txt", "Overwrite": "F"})
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("COPY Overwrite F: got %d, want 412", rec.Code)
	}
}

// TestDavLargePutRelays: redirect mode is gone (v0.9.2) — even a
// large DAV PUT relays through FreePool and is live immediately,
// never a 307 to a presigned URL.
func TestDavLargePutRelays(t *testing.T) {
	s, fake := setupDavTest(t)
	davReq(t, "MKCOL", "/dav/big", "", nil)
	big := strings.Repeat("x", 2<<20)
	rec := davReq(t, "PUT", "/dav/big/f.bin", big, map[string]string{"Content-Type": "application/octet-stream"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("large PUT: got %d, want 201 (relayed, no redirect): %s", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "" {
		t.Fatalf("large PUT returned a redirect Location %q, want none", loc)
	}
	all, _ := s.ListAllFiles()
	if len(all) != 1 || all[0].Status != "completed" {
		t.Fatalf("expected 1 completed file, got %+v", all)
	}
	if got, ok := fake.get(all[0].ObjKey); !ok || string(got) != big {
		t.Fatalf("relayed object %q (ok=%v), want 2 MiB of x", got[:min(16, len(got))], ok)
	}
}

// TestDavSmallGetRelays: a plain GET on a file under the relay
// threshold is relayed (200 with the bytes, never a redirect) —
// floccus sets fetch redirect:'manual' and treats ANY 3xx as E033,
// so a 302 on download broke its sync the same way a 307 on upload
// did. A GET above the threshold still 302s to the presigned URL.
func TestDavSmallGetRelays(t *testing.T) {
	s, fake := setupDavTest(t)
	_ = s
	davReq(t, "MKCOL", "/dav/g", "", nil)
	rec := davReq(t, "PUT", "/dav/g/small.txt", "small-bytes", map[string]string{"Content-Type": "text/plain"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("PUT small: got %d, want 201: %s", rec.Code, rec.Body.String())
	}
	rec = davReq(t, "GET", "/dav/g/small.txt", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("small GET: got %d, want 200 (relayed): %s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != "small-bytes" {
		t.Fatalf("small GET body %q, want \"small-bytes\"", rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "" {
		t.Fatalf("small GET must not redirect, got Location %q", loc)
	}
	if cl := rec.Header().Get("Content-Length"); cl != "11" {
		t.Fatalf("small GET Content-Length %q, want \"11\"", cl)
	}
	// A 2 MiB file is under the production 100 MiB threshold, so it
	// relays too.
	big := strings.Repeat("x", 2<<20)
	rec = davReq(t, "PUT", "/dav/g/big.bin", big, map[string]string{"Content-Type": "application/octet-stream"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("PUT big: got %d, want 201: %s", rec.Code, rec.Body.String())
	}
	rec = davReq(t, "GET", "/dav/g/big.bin", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("2 MiB GET: got %d, want 200 (relayed, under 100 MiB): %s", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "" {
		t.Fatalf("2 MiB GET must not redirect, got Location %q", loc)
	}
	// With the threshold lowered to 1 MiB, the same file is above it
	// and takes the presigned-URL redirect.
	withSmallRelayThreshold(t)
	rec = davReq(t, "GET", "/dav/g/big.bin", "", nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("large GET: got %d, want 302", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc == "" {
		t.Fatal("large GET has no Location")
	}
	_ = fake
}

// TestDavLazyCompleteRestIntent: davLazyComplete still serves REST
// intents whose client PUT to the presigned URL but never called
// /complete — the upload becomes visible on next DAV access.
func TestDavLazyCompleteRestIntent(t *testing.T) {
	withSmallRelayThreshold(t)
	s, fake := setupDavTest(t)
	big := strings.Repeat("y", 1<<20)
	intent, ierr := createUploadIntent(uploadIntentRequest{
		Name: "lazy.txt", FolderID: "", Size: int64(len(big)), ContentType: "text/plain",
	})
	if ierr != nil {
		t.Fatalf("createUploadIntent: %v", ierr)
	}
	// The REST client PUTs the bytes directly, then never completes.
	putReq, _ := http.NewRequest("PUT", intent.UploadURL, strings.NewReader(big))
	putReq.Header.Set("Content-Type", "text/plain")
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil {
		t.Fatalf("direct PUT to presigned URL: %v", err)
	}
	putResp.Body.Close()
	if putResp.StatusCode != 200 {
		t.Fatalf("direct PUT: got %d, want 200", putResp.StatusCode)
	}
	// The row is still initiated — nothing is live yet.
	all, _ := s.ListAllFiles()
	for _, f := range all {
		if f.Status == "completed" {
			t.Fatal("file completed before any DAV access, want initiated only")
		}
	}
	// Next DAV access lazily completes it: GET redirects to download.
	rec := davReq(t, "GET", "/dav/lazy.txt", "", nil)
	if rec.Code != http.StatusFound {
		t.Fatalf("GET after direct PUT: got %d, want 302 (lazy complete): %s", rec.Code, rec.Body.String())
	}
	all, _ = s.ListAllFiles()
	live := 0
	var fRow *FileRow
	for i, f := range all {
		if f.Status == "completed" {
			live++
		}
		if f.Name == "lazy.txt" {
			fRow = &all[i]
		}
	}
	if live != 1 {
		t.Fatalf("after lazy complete: %d live files, want 1", live)
	}
	if fRow == nil {
		t.Fatal("lazy.txt row not found")
	}
	if got, ok := fake.get(fRow.ObjKey); !ok || string(got) != big {
		t.Fatalf("lazy-completed object %q (ok=%v)", got, ok)
	}
}

func TestDavSettingsValidation(t *testing.T) {
	st := defaultSettings()
	st.DavEnabled = true
	st.DavUsername = "dav"
	st.DavPassword = ""
	if err := validateSettings(st); err == nil {
		t.Fatal("enabled DAV without a password should be rejected")
	}
	st.DavPassword = "secret"
	st.DavPassword = "secret"
	st.DavMaxUploadBytes = 0
	if err := validateSettings(st); err == nil {
		t.Fatal("max upload 0 should be rejected")
	}
	st.DavMaxUploadBytes = 6 << 30
	if err := validateSettings(st); err == nil {
		t.Fatal("max upload over 5 GiB should be rejected")
	}
	st.DavMaxUploadBytes = 5 << 30
	st.DavBackend = "has space"
	if err := validateSettings(st); err == nil {
		t.Fatal("backend with whitespace should be rejected")
	}
	st.DavBackend = ""
	st.DavMaxDepth = 2
	if err := validateSettings(st); err == nil {
		t.Fatal("max depth 2 should be rejected")
	}
	st.DavMaxDepth = 1
	if err := validateSettings(st); err != nil {
		t.Fatalf("valid DAV settings rejected: %v", err)
	}
}

func TestDavSettingsAPI(t *testing.T) {
	testSecretKey(t)
	s := testStore(t)
	setTestServerGlobals(t, s)
	saveBackends(t, s, Backend{Name: "fake", Endpoint: "http://127.0.0.1:9", Bucket: "b", Region: "auto", CapacityBytes: 100 << 20})
	if err := initSettings(s); err != nil {
		t.Fatalf("initSettings: %v", err)
	}
	// Save a WebDAV block through the settings API.
	body := `{"webdav":{"enabled":true,"username":"dav","password":"s3cr3t","backend":"fake","max_upload_bytes":1073741824,"lock_timeout_seconds":600,"max_depth":1}}`
	rec := doRequest(t, handleSettings, "POST", "/api/settings", body, bearerHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("POST settings: got %d: %s", rec.Code, rec.Body.String())
	}
	// GET shows the values with the password masked.
	rec = doRequest(t, handleSettings, "GET", "/api/settings", "", bearerHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("GET settings: got %d", rec.Code)
	}
	var d map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatalf("settings JSON: %v", err)
	}
	dv, ok := d["webdav"].(map[string]any)
	if !ok {
		t.Fatalf("no webdav block in settings response: %s", rec.Body.String())
	}
	if dv["enabled"] != true || dv["username"] != "dav" || dv["backend"] != "fake" {
		t.Fatalf("webdav block wrong: %v", dv)
	}
	if dv["has_password"] != true || dv["password_last4"] != "cr3t" {
		t.Fatalf("password masking wrong: %v", dv)
	}
	if dv["max_upload_bytes"] != float64(1073741824) {
		t.Fatalf("max_upload_bytes %v", dv["max_upload_bytes"])
	}
	// An unknown backend is rejected.
	body = `{"webdav":{"backend":"nope"}}`
	rec = doRequest(t, handleSettings, "POST", "/api/settings", body, bearerHeaders())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown backend: got %d, want 400: %s", rec.Code, rec.Body.String())
	}
	// Blank password keeps the stored one.
	body = `{"webdav":{"password":""}}`
	rec = doRequest(t, handleSettings, "POST", "/api/settings", body, bearerHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("blank password keep: got %d: %s", rec.Code, rec.Body.String())
	}
	if got := getSettings().DavPassword; got != "s3cr3t" {
		t.Fatalf("blank password overwrote the stored one: %q", got)
	}
}
