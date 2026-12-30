package main

// Upload/download relay tests (batch 2): ticket mint/verify,
// relayed single-PUT and multipart uploads, relayed downloads
// with Range, ticket-gated downloads without an auth header
// (the new-tab case), and folder_id preserved through the relay.

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// putRelayUpload PUTs body to an intent's relay upload_url: the
// URL is origin-relative in these tests (createUploadIntent was
// called without an HTTP request), so the ticket is extracted and
// the relay handler is invoked directly — the same handler the
// real server routes the absolute URL to. The row is completed
// afterwards, like a client POSTing /api/complete.
func putRelayUpload(t *testing.T, uploadURL, body, contentType string) {
	t.Helper()
	u, err := url.Parse(uploadURL)
	if err != nil {
		t.Fatalf("parse upload_url %q: %v", uploadURL, err)
	}
	ticket := u.Query().Get("ticket")
	if ticket == "" {
		t.Fatalf("upload_url %q carries no ticket", uploadURL)
	}
	if !strings.HasPrefix(u.Path, relayUploadPath) {
		t.Fatalf("upload_url path %q, want %s", u.Path, relayUploadPath)
	}
	req := httptest.NewRequest("PUT", relayUploadPath+"?ticket="+url.QueryEscape(ticket), strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	handleRelayUpload(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("relay PUT: %d %s", rec.Code, rec.Body.String())
	}
}

// putRelayPart PUTs one multipart part to a relay part_url from
// /api/multipart/start and returns the ETag from the response
// header, like a direct S3 UploadPart.
func putRelayPart(t *testing.T, partURL, body string) string {
	t.Helper()
	u, err := url.Parse(partURL)
	if err != nil {
		t.Fatalf("parse part url %q: %v", partURL, err)
	}
	ticket := u.Query().Get("ticket")
	if ticket == "" {
		t.Fatalf("part url %q carries no ticket", partURL)
	}
	if !strings.HasPrefix(u.Path, relayPartPath) {
		t.Fatalf("part url path %q, want %s", u.Path, relayPartPath)
	}
	req := httptest.NewRequest("PUT", relayPartPath+"?ticket="+url.QueryEscape(ticket), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/octet-stream")
	rec := httptest.NewRecorder()
	handleRelayPart(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("relay part PUT: %d %s", rec.Code, rec.Body.String())
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("relay part PUT returned no ETag")
	}
	return etag
}

func TestRelayTicketMintVerify(t *testing.T) {
	testSecretKey(t)
	// Valid round-trip, all fields bound.
	tk, err := mintRelayTicket(ticketPurposeUpload, "file-1", "", 0, time.Minute)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	got, err := verifyRelayTicket(tk)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if got.Purpose != ticketPurposeUpload || got.FileID != "file-1" || got.Part != 0 || got.UploadID != "" {
		t.Fatalf("verified ticket = %+v, want up/file-1", got)
	}
	// Part ticket binds UploadID and part number.
	ptk, err := mintRelayTicket(ticketPurposePart, "file-2", "up-9", 3, time.Minute)
	if err != nil {
		t.Fatalf("mint part: %v", err)
	}
	got, err = verifyRelayTicket(ptk)
	if err != nil || got.Purpose != ticketPurposePart || got.UploadID != "up-9" || got.Part != 3 {
		t.Fatalf("verified part ticket = %+v err %v", got, err)
	}
	// Expired: minted with a negative TTL.
	expired, err := mintRelayTicket(ticketPurposeDownload, "file-3", "", 0, -time.Second)
	if err != nil {
		t.Fatalf("mint expired: %v", err)
	}
	if _, err := verifyRelayTicket(expired); err == nil {
		t.Fatal("expired ticket must not verify")
	}
	// Tampered payload: flip the first payload character.
	segs := strings.Split(tk, ".")
	first := segs[1][0]
	flip := byte('A')
	if first == 'A' {
		flip = 'B'
	}
	segs[1] = string(flip) + segs[1][1:]
	if _, err := verifyRelayTicket(strings.Join(segs, ".")); err == nil {
		t.Fatal("tampered payload must not verify")
	}
	// Tampered signature: flip the first hex digit.
	segs = strings.Split(tk, ".")
	sigFlip := byte('0')
	if segs[2][0] == '0' {
		sigFlip = '1'
	}
	segs[2] = string(sigFlip) + segs[2][1:]
	if _, err := verifyRelayTicket(strings.Join(segs, ".")); err == nil {
		t.Fatal("tampered signature must not verify")
	}
	// Malformed tickets.
	for _, bad := range []string{"", "fp1.", "fp1.abc", "fp1.abc.def.ghi", "fp2." + segs[1] + "." + segs[2]} {
		if _, err := verifyRelayTicket(bad); err == nil {
			t.Fatalf("malformed ticket %q must not verify", bad)
		}
	}
	// A ticket minted under another key must not verify.
	other := make([]byte, 32)
	for i := range other {
		other[i] = byte(i + 1)
	}
	oldKey := ticketKey
	ticketKey = deriveKey("freepool-ticket-v1", other)
	t.Cleanup(func() { ticketKey = oldKey })
	if _, err := verifyRelayTicket(tk); err == nil {
		t.Fatal("ticket minted under another key must not verify")
	}
}

// relayTestServer runs the real HTTP handlers (intent, relay,
// complete, download) on an httptest server, so the tests drive
// the exact absolute URLs the API returns — including the
// ticket-in-URL flow with no Authorization header, the way the
// scripts and a new browser tab use them.
func relayTestServer(t *testing.T) (*httptest.Server, *fakeS3) {
	t.Helper()
	testSecretKey(t)
	_, fake := setupDavTest(t)
	testTokenAuth(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/upload-intent", handleUploadIntent)
	mux.HandleFunc("/api/files", handleFiles)
	mux.HandleFunc("/api/relay/upload", handleRelayUpload)
	mux.HandleFunc("/api/relay/part", handleRelayPart)
	mux.HandleFunc("/api/relay/download", handleRelayDownload)
	mux.HandleFunc("/api/complete", handleComplete)
	mux.HandleFunc("/api/download-url", handleDownloadURL)
	mux.HandleFunc("/api/download", handleDownload)
	mux.HandleFunc("/api/multipart/start", handleMultipartStart)
	mux.HandleFunc("/api/multipart/complete", handleMultipartComplete)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, fake
}

func postJSONClient(t *testing.T, client *http.Client, url, body string, auth bool) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest("POST", url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if auth {
		req.Header.Set("Authorization", "Bearer test-token")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data
}

func getURLClient(t *testing.T, client *http.Client, url string, headers map[string]string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		t.Fatalf("GET request: %v", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, data
}

func putURLClient(t *testing.T, client *http.Client, url, body, contentType string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest("PUT", url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("PUT request: %v", err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("PUT %s: %v", url, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, data
}

func TestRelaySinglePutRoundTrip(t *testing.T) {
	srv, fake := relayTestServer(t)
	client := srv.Client()
	// Intent: upload_url points at the FreePool relay, not at the
	// backend, and carries a ticket.
	code, data := postJSONClient(t, client, srv.URL+"/api/upload-intent",
		`{"name":"hello.txt","size":11,"content_type":"text/plain"}`, true)
	if code != 200 {
		t.Fatalf("intent: %d %s", code, data)
	}
	var intent struct {
		FileID    string `json:"file_id"`
		UploadURL string `json:"upload_url"`
		ExpiresIn int    `json:"expires_in"`
	}
	if err := json.Unmarshal(data, &intent); err != nil {
		t.Fatalf("intent JSON: %v", err)
	}
	u, err := url.Parse(intent.UploadURL)
	if err != nil {
		t.Fatalf("upload_url %q: %v", intent.UploadURL, err)
	}
	if u.Host != strings.TrimPrefix(srv.URL, "http://") {
		t.Fatalf("upload_url host %q, want the FreePool server (relay, not backend)", u.Host)
	}
	if u.Path != relayUploadPath || u.Query().Get("ticket") == "" {
		t.Fatalf("upload_url %q, want %s?ticket=...", intent.UploadURL, relayUploadPath)
	}
	if intent.ExpiresIn != 900 {
		t.Fatalf("expires_in %d, want 900", intent.ExpiresIn)
	}
	// PUT the bytes to the relay URL with NO auth header — the
	// ticket is the authorisation — then complete.
	code, _, body := putURLClient(t, client, intent.UploadURL, "hello relay", "text/plain")
	if code != 200 {
		t.Fatalf("relay PUT: %d %s", code, body)
	}
	code, data = postJSONClient(t, client, srv.URL+"/api/complete",
		fmt.Sprintf(`{"file_id":%q}`, intent.FileID), true)
	if code != 200 {
		t.Fatalf("complete: %d %s", code, data)
	}
	// Byte-identical on the backend, row completed.
	if got, ok := fake.get(intent.FileID); !ok || string(got) != "hello relay" {
		t.Fatalf("backend object %q (ok=%v), want \"hello relay\"", got, ok)
	}
	f, err := store.GetFile(intent.FileID)
	if err != nil || f.Status != "completed" || f.Size != 11 {
		t.Fatalf("row after complete: %+v err %v", f, err)
	}
	// Download: /api/download-url returns a relay URL (10-min
	// ticket), and a plain GET with no auth header — the new-tab
	// case — serves the bytes.
	code, _, data = getURLClient(t, client, srv.URL+"/api/download-url?id="+intent.FileID,
		map[string]string{"Authorization": "Bearer test-token"})
	if code != 200 {
		t.Fatalf("download-url: %d %s", code, data)
	}
	var dl struct {
		URL       string `json:"url"`
		ExpiresIn int    `json:"expires_in"`
	}
	if err := json.Unmarshal(data, &dl); err != nil {
		t.Fatalf("download-url JSON: %v", err)
	}
	du, err := url.Parse(dl.URL)
	if err != nil {
		t.Fatalf("download url %q: %v", dl.URL, err)
	}
	if du.Path != relayDownloadPath || du.Query().Get("ticket") == "" {
		t.Fatalf("download url %q, want %s?ticket=...", dl.URL, relayDownloadPath)
	}
	if dl.ExpiresIn != int(TicketDownloadTTL.Seconds()) {
		t.Fatalf("download expires_in %d, want %d", dl.ExpiresIn, int(TicketDownloadTTL.Seconds()))
	}
	code, _, body = getURLClient(t, client, dl.URL, nil)
	if code != 200 {
		t.Fatalf("ticket download (no auth): %d %s", code, body)
	}
	if string(body) != "hello relay" {
		t.Fatalf("ticket download body %q, want \"hello relay\"", body)
	}
	// /api/download 302s to the same relay URL. The default
	// client follows redirects, so use one that stops at the 302.
	noFollow := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	code, hdr, _ := getURLClient(t, noFollow, srv.URL+"/api/download?id="+intent.FileID,
		map[string]string{"Authorization": "Bearer test-token"})
	if code != http.StatusFound {
		t.Fatalf("/api/download: %d, want 302", code)
	}
	loc := hdr.Get("Location")
	lu, err := url.Parse(loc)
	if err != nil || lu.Path != relayDownloadPath || lu.Query().Get("ticket") == "" {
		t.Fatalf("/api/download Location %q, want relay URL with ticket", loc)
	}
}

func TestRelayDownloadRange(t *testing.T) {
	srv, _ := relayTestServer(t)
	client := srv.Client()
	code, data := postJSONClient(t, client, srv.URL+"/api/upload-intent",
		`{"name":"range.bin","size":10,"content_type":"application/octet-stream"}`, true)
	if code != 200 {
		t.Fatalf("intent: %d %s", code, data)
	}
	var intent struct {
		FileID    string `json:"file_id"`
		UploadURL string `json:"upload_url"`
	}
	if err := json.Unmarshal(data, &intent); err != nil {
		t.Fatalf("intent JSON: %v", err)
	}
	if code, _, body := putURLClient(t, client, intent.UploadURL, "0123456789", "application/octet-stream"); code != 200 {
		t.Fatalf("relay PUT: %d %s", code, body)
	}
	if code, data := postJSONClient(t, client, srv.URL+"/api/complete",
		fmt.Sprintf(`{"file_id":%q}`, intent.FileID), true); code != 200 {
		t.Fatalf("complete: %d %s", code, data)
	}
	code, _, data = getURLClient(t, client, srv.URL+"/api/download-url?id="+intent.FileID,
		map[string]string{"Authorization": "Bearer test-token"})
	if code != 200 {
		t.Fatalf("download-url: %d %s", code, data)
	}
	var dl struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(data, &dl); err != nil {
		t.Fatalf("download-url JSON: %v", err)
	}
	// Full download: 200, bytes, Accept-Ranges.
	code, hdr, body := getURLClient(t, client, dl.URL, nil)
	if code != 200 || string(body) != "0123456789" {
		t.Fatalf("full: %d %q, want 200 \"0123456789\"", code, body)
	}
	if hdr.Get("Accept-Ranges") != "bytes" {
		t.Fatalf("full Accept-Ranges %q, want \"bytes\"", hdr.Get("Accept-Ranges"))
	}
	if hdr.Get("Content-Length") != "10" {
		t.Fatalf("full Content-Length %q, want \"10\"", hdr.Get("Content-Length"))
	}
	// Middle range: 206 + Content-Range + exact slice.
	code, hdr, body = getURLClient(t, client, dl.URL, map[string]string{"Range": "bytes=2-5"})
	if code != 206 || string(body) != "2345" {
		t.Fatalf("bytes=2-5: %d %q, want 206 \"2345\"", code, body)
	}
	if cr := hdr.Get("Content-Range"); cr != "bytes 2-5/10" {
		t.Fatalf("Content-Range %q, want \"bytes 2-5/10\"", cr)
	}
	// Suffix range: last 3 bytes.
	code, hdr, body = getURLClient(t, client, dl.URL, map[string]string{"Range": "bytes=-3"})
	if code != 206 || string(body) != "789" {
		t.Fatalf("bytes=-3: %d %q, want 206 \"789\"", code, body)
	}
	if cr := hdr.Get("Content-Range"); cr != "bytes 7-9/10" {
		t.Fatalf("suffix Content-Range %q, want \"bytes 7-9/10\"", cr)
	}
	// Open-ended range: to the end.
	code, hdr, body = getURLClient(t, client, dl.URL, map[string]string{"Range": "bytes=8-"})
	if code != 206 || string(body) != "89" {
		t.Fatalf("bytes=8-: %d %q, want 206 \"89\"", code, body)
	}
	if cr := hdr.Get("Content-Range"); cr != "bytes 8-9/10" {
		t.Fatalf("open Content-Range %q, want \"bytes 8-9/10\"", cr)
	}
	// Unsatisfiable: 416 with Content-Range bytes */size.
	code, hdr, body = getURLClient(t, client, dl.URL, map[string]string{"Range": "bytes=10-"})
	if code != 416 {
		t.Fatalf("bytes=10-: %d %s, want 416", code, body)
	}
	if cr := hdr.Get("Content-Range"); cr != "bytes */10" {
		t.Fatalf("416 Content-Range %q, want \"bytes */10\"", cr)
	}
	// Malformed range is a 416 too (davParseRange rejects it).
	code, _, _ = getURLClient(t, client, dl.URL, map[string]string{"Range": "bytes=abc"})
	if code != 416 {
		t.Fatalf("bytes=abc: %d, want 416", code)
	}
}

func TestRelayTicketWrongPurposeAndTampered(t *testing.T) {
	srv, _ := relayTestServer(t)
	client := srv.Client()
	// A completed file to download, via the relay.
	code, data := postJSONClient(t, client, srv.URL+"/api/upload-intent",
		`{"name":"w.txt","size":3,"content_type":"text/plain"}`, true)
	if code != 200 {
		t.Fatalf("intent: %d %s", code, data)
	}
	var intent struct {
		FileID    string `json:"file_id"`
		UploadURL string `json:"upload_url"`
	}
	if err := json.Unmarshal(data, &intent); err != nil {
		t.Fatalf("intent JSON: %v", err)
	}
	if code, _, body := putURLClient(t, client, intent.UploadURL, "wxy", "text/plain"); code != 200 {
		t.Fatalf("relay PUT: %d %s", code, body)
	}
	if code, data := postJSONClient(t, client, srv.URL+"/api/complete",
		fmt.Sprintf(`{"file_id":%q}`, intent.FileID), true); code != 200 {
		t.Fatalf("complete: %d %s", code, data)
	}
	// An upload ticket presented to the download relay is a 401.
	u, _ := url.Parse(intent.UploadURL)
	upTicket := u.Query().Get("ticket")
	code, _, body := getURLClient(t, client, srv.URL+relayDownloadPath+"?ticket="+url.QueryEscape(upTicket), nil)
	if code != 401 {
		t.Fatalf("upload ticket on download relay: %d %s, want 401", code, body)
	}
	// A download ticket presented to the upload relay is a 401.
	code, _, data = getURLClient(t, client, srv.URL+"/api/download-url?id="+intent.FileID,
		map[string]string{"Authorization": "Bearer test-token"})
	if code != 200 {
		t.Fatalf("download-url: %d %s", code, data)
	}
	var dl struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(data, &dl); err != nil {
		t.Fatalf("download-url JSON: %v", err)
	}
	du, _ := url.Parse(dl.URL)
	dlTicket := du.Query().Get("ticket")
	req, _ := http.NewRequest("PUT", srv.URL+relayUploadPath+"?ticket="+url.QueryEscape(dlTicket), strings.NewReader("wxy"))
	req.Header.Set("Content-Type", "text/plain")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("PUT with download ticket: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Fatalf("download ticket on upload relay: %d, want 401", resp.StatusCode)
	}
	// A tampered ticket is a 401.
	bad := dlTicket[:len(dlTicket)-1] + "0"
	if bad == dlTicket {
		bad = dlTicket[:len(dlTicket)-1] + "1"
	}
	code, _, body = getURLClient(t, client, srv.URL+relayDownloadPath+"?ticket="+url.QueryEscape(bad), nil)
	if code != 401 {
		t.Fatalf("tampered ticket: %d %s, want 401", code, body)
	}
	// No ticket at all is a 401.
	code, _, body = getURLClient(t, client, srv.URL+relayDownloadPath, nil)
	if code != 401 {
		t.Fatalf("no ticket: %d %s, want 401", code, body)
	}
	// An expired ticket is a 401.
	expired, err := mintRelayTicket(ticketPurposeDownload, intent.FileID, "", 0, -time.Second)
	if err != nil {
		t.Fatalf("mint expired: %v", err)
	}
	code, _, body = getURLClient(t, client, srv.URL+relayDownloadPath+"?ticket="+url.QueryEscape(expired), nil)
	if code != 401 {
		t.Fatalf("expired ticket: %d %s, want 401", code, body)
	}
}

func TestRelayMultipartPartURLs(t *testing.T) {
	srv, fake := relayTestServer(t)
	client := srv.Client()
	// Start: part_urls point at the relay, each with its own ticket.
	code, data := postJSONClient(t, client, srv.URL+"/api/multipart/start",
		`{"name":"big.bin","size":12,"parts":2,"content_type":"application/octet-stream"}`, true)
	if code != 200 {
		t.Fatalf("start: %d %s", code, data)
	}
	var start struct {
		FileID   string   `json:"file_id"`
		UploadID string   `json:"upload_id"`
		PartURLs []string `json:"part_urls"`
	}
	if err := json.Unmarshal(data, &start); err != nil {
		t.Fatalf("start JSON: %v", err)
	}
	if len(start.PartURLs) != 2 {
		t.Fatalf("part_urls = %d, want 2", len(start.PartURLs))
	}
	etags := make([]string, 0, 2)
	for i, purl := range start.PartURLs {
		u, err := url.Parse(purl)
		if err != nil {
			t.Fatalf("part url %q: %v", purl, err)
		}
		if u.Path != relayPartPath || u.Query().Get("ticket") == "" {
			t.Fatalf("part url %q, want %s?ticket=...", purl, relayPartPath)
		}
		// PUT the part with no auth header; the ETag comes back
		// in the response header, like a direct S3 UploadPart.
		body := "hello "
		if i == 1 {
			body = "world!"
		}
		etags = append(etags, putRelayPart(t, purl, body))
	}
	// The two part tickets differ (bound to different parts).
	u1, _ := url.Parse(start.PartURLs[0])
	u2, _ := url.Parse(start.PartURLs[1])
	if u1.Query().Get("ticket") == u2.Query().Get("ticket") {
		t.Fatal("part tickets must differ per part")
	}
	// Complete publishes; the object is byte-identical.
	code, data = postJSONClient(t, client, srv.URL+"/api/multipart/complete",
		fmt.Sprintf(`{"file_id":%q,"upload_id":%q,"parts":[{"part_number":1,"etag":%q},{"part_number":2,"etag":%q}]}`,
			start.FileID, start.UploadID, etags[0], etags[1]), true)
	if code != 200 {
		t.Fatalf("complete: %d %s", code, data)
	}
	if got, ok := fake.get(start.FileID); !ok || string(got) != "hello world!" {
		t.Fatalf("completed object %q (ok=%v), want \"hello world!\"", got, ok)
	}
}

func TestRelayUploadPreservesFolder(t *testing.T) {
	srv, _ := relayTestServer(t)
	client := srv.Client()
	// Create a folder through the store directly (the API path
	// is covered by folders_api_test.go); the upload targets it
	// by folder_id.
	now := time.Now().Unix()
	if err := store.CreateFolder(&Folder{ID: "relay-docs", ParentID: "", Name: "docs", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	code, data := postJSONClient(t, client, srv.URL+"/api/upload-intent",
		`{"name":"in-folder.txt","folder_id":"relay-docs","size":5,"content_type":"text/plain"}`, true)
	if code != 200 {
		t.Fatalf("intent: %d %s", code, data)
	}
	var intent struct {
		FileID    string `json:"file_id"`
		UploadURL string `json:"upload_url"`
	}
	if err := json.Unmarshal(data, &intent); err != nil {
		t.Fatalf("intent JSON: %v", err)
	}
	if code, _, body := putURLClient(t, client, intent.UploadURL, "abcde", "text/plain"); code != 200 {
		t.Fatalf("relay PUT: %d %s", code, body)
	}
	if code, data := postJSONClient(t, client, srv.URL+"/api/complete",
		fmt.Sprintf(`{"file_id":%q}`, intent.FileID), true); code != 200 {
		t.Fatalf("complete: %d %s", code, data)
	}
	f, err := store.GetFile(intent.FileID)
	if err != nil {
		t.Fatalf("GetFile: %v", err)
	}
	if f.FolderID != "relay-docs" {
		t.Fatalf("folder_id %q, want \"relay-docs\" (folder lost through the relay)", f.FolderID)
	}
	if f.Name != "in-folder.txt" || f.ObjKey != intent.FileID {
		t.Fatalf("row after relay upload: %+v", f)
	}
	// The file lists under the folder, not at the root.
	code, _, data = getURLClient(t, client, srv.URL+"/api/files?folder_id=relay-docs",
		map[string]string{"Authorization": "Bearer test-token"})
	if code != 200 {
		t.Fatalf("files in folder: %d %s", code, data)
	}
	var listing struct {
		Files []struct {
			ID string `json:"id"`
		} `json:"files"`
	}
	if err := json.Unmarshal(data, &listing); err != nil {
		t.Fatalf("listing JSON: %v", err)
	}
	if len(listing.Files) != 1 || listing.Files[0].ID != intent.FileID {
		t.Fatalf("folder listing = %+v, want the uploaded file", listing)
	}
}

func TestRelayUploadRejectsWrongSizeAndType(t *testing.T) {
	srv, _ := relayTestServer(t)
	client := srv.Client()
	code, data := postJSONClient(t, client, srv.URL+"/api/upload-intent",
		`{"name":"s.txt","size":5,"content_type":"text/plain"}`, true)
	if code != 200 {
		t.Fatalf("intent: %d %s", code, data)
	}
	var intent struct {
		FileID    string `json:"file_id"`
		UploadURL string `json:"upload_url"`
	}
	if err := json.Unmarshal(data, &intent); err != nil {
		t.Fatalf("intent JSON: %v", err)
	}
	// Wrong size: the relay fails fast instead of storing
	// wrong-sized bytes that /complete would reject.
	if code, _, body := putURLClient(t, client, intent.UploadURL, "abc", "text/plain"); code != 400 {
		t.Fatalf("short PUT: %d %s, want 400", code, body)
	}
	// Wrong Content-Type: the presigned URL used to enforce this
	// via its signature.
	if code, _, body := putURLClient(t, client, intent.UploadURL, "abcde", "text/html"); code != 400 {
		t.Fatalf("wrong content-type PUT: %d %s, want 400", code, body)
	}
	// The row is still initiated: a correct retry still works.
	if code, _, body := putURLClient(t, client, intent.UploadURL, "abcde", "text/plain"); code != 200 {
		t.Fatalf("retry PUT: %d %s, want 200", code, body)
	}
	if code, data := postJSONClient(t, client, srv.URL+"/api/complete",
		fmt.Sprintf(`{"file_id":%q}`, intent.FileID), true); code != 200 {
		t.Fatalf("complete after retry: %d %s", code, data)
	}
}
