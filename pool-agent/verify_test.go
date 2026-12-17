package main

// Unit tests for pool-agent. The test signer below is an independent
// implementation of the SigV4 rules FreePool signs with (same rules
// as freepool's sigv4.go: host (+content-type) signed headers,
// UNSIGNED-PAYLOAD for presigned URLs, payload hash for header auth).
// Tests run the real HTTP handler through httptest, so they exercise
// the full verify -> store -> serve path, including the on-disk
// whole-file layout.

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

const (
	testAK = "TESTACCESSKEY1234567"
	testSK = "testsecretkey-testsecretkey-testsecret"
	testBK = "pool"
)

// testPresignURL builds a presigned URL the way FreePool's presignURL
// does: sorted encoded query params, SignedHeaders=host(+content-type),
// UNSIGNED-PAYLOAD.
func testPresignURL(method, endpoint, uriPath, region string, expires int, contentType string, extraQuery map[string]string) string {
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	parsed, _ := url.Parse(endpoint)
	headers := map[string]string{"host": parsed.Host}
	if contentType != "" {
		headers["content-type"] = contentType
	}
	credential := fmt.Sprintf("%s/%s/%s/s3/aws4_request", testAK, dateStamp, region)
	params := map[string]string{
		"X-Amz-Algorithm":     "AWS4-HMAC-SHA256",
		"X-Amz-Credential":    credential,
		"X-Amz-Date":          amzDate,
		"X-Amz-Expires":       fmt.Sprintf("%d", expires),
		"X-Amz-SignedHeaders": signedHeaderNamesTest(headers),
	}
	for k, v := range extraQuery {
		params[k] = v
	}
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var qparts []string
	for _, k := range keys {
		qparts = append(qparts, encodeComponent(k)+"="+encodeComponent(params[k]))
	}
	query := strings.Join(qparts, "&")
	canonical := buildCanonicalRequest(method, uriPath, query, headers, "UNSIGNED-PAYLOAD")
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, region)
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	sig := hex.EncodeToString(hmacSHA256(signingKey(testSK, dateStamp, region), stringToSign))
	return strings.TrimRight(endpoint, "/") + uriPath + "?" + query + "&X-Amz-Signature=" + sig
}

func signedHeaderNamesTest(headers map[string]string) string {
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)
	return strings.Join(names, ";")
}

// testSignedRequest builds a header-auth request the way FreePool's
// signedRequest does (and boto3 does for direct API calls).
func testSignedRequest(t *testing.T, method, endpoint, uriPath, query, region string, body []byte, contentType string) *http.Request {
	t.Helper()
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	parsed, _ := url.Parse(endpoint)
	payloadHash := sha256Hex(body)
	headers := map[string]string{
		"host":                 parsed.Host,
		"x-amz-content-sha256": payloadHash,
		"x-amz-date":           amzDate,
	}
	if contentType != "" {
		headers["content-type"] = contentType
	}
	canonical := buildCanonicalRequest(method, uriPath, canonicalQueryEncode(query), headers, payloadHash)
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, region)
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	sig := hex.EncodeToString(hmacSHA256(signingKey(testSK, dateStamp, region), stringToSign))
	auth := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		testAK, scope, signedHeaderNamesTest(headers), sig)
	fullURL := strings.TrimRight(endpoint, "/") + uriPath
	if query != "" {
		fullURL += "?" + query
	}
	var req *http.Request
	var err error
	if len(body) > 0 {
		req, err = http.NewRequest(method, fullURL, bytes.NewReader(body))
	} else {
		req, err = http.NewRequest(method, fullURL, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	return req
}

func newTestServer(t *testing.T, capacity int64) (*server, string, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	s := &server{cfg: config{
		addr:      "127.0.0.1:0",
		dir:       dir,
		bucket:    testBK,
		accessKey: testAK,
		secretKey: testSK,
		capacity:  capacity,
		minFree:   0,
	}}
	if err := s.initUsed(); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s)
	return s, dir, ts
}

func TestPresignedPutGetHeadDelete(t *testing.T) {
	_, dir, ts := newTestServer(t, 1<<30)
	defer ts.Close()
	key := "abc123/hello.txt"
	uri := "/pool/" + key
	body := []byte("hello pool-agent\n")
	ct := "text/plain"

	// Presigned PUT.
	putURL := testPresignURL("PUT", ts.URL, uri, "pool", 900, ct, nil)
	req, _ := http.NewRequest("PUT", putURL, bytes.NewReader(body))
	req.Header.Set("Content-Type", ct)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("PUT status = %d", resp.StatusCode)
	}
	// The object must be one whole file on disk.
	data, err := os.ReadFile(filepath.Join(dir, "abc123", "hello.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, body) {
		t.Fatalf("on-disk bytes differ")
	}

	// Presigned GET.
	getURL := testPresignURL("GET", ts.URL, uri, "pool", 3600, "", nil)
	resp, err = http.Get(getURL)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Equal(got, body) {
		t.Fatalf("GET status = %d, bytes match = %v", resp.StatusCode, bytes.Equal(got, body))
	}
	if resp.Header.Get("ETag") == "" {
		t.Fatalf("GET returned no ETag")
	}

	// Header-auth HEAD (the way FreePool verifies on /complete).
	headReq := testSignedRequest(t, "HEAD", ts.URL, uri, "", "pool", nil, "")
	headResp, err := http.DefaultClient.Do(headReq)
	if err != nil {
		t.Fatal(err)
	}
	headResp.Body.Close()
	if headResp.StatusCode != 200 {
		t.Fatalf("HEAD status = %d", headResp.StatusCode)
	}
	if headResp.Header.Get("Content-Length") != fmt.Sprintf("%d", len(body)) {
		t.Fatalf("HEAD Content-Length = %s", headResp.Header.Get("Content-Length"))
	}

	// Presigned DELETE.
	delURL := testPresignURL("DELETE", ts.URL, uri, "pool", 900, "", nil)
	delReq, _ := http.NewRequest("DELETE", delURL, nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != 204 {
		t.Fatalf("DELETE status = %d", delResp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(dir, "abc123", "hello.txt")); !os.IsNotExist(err) {
		t.Fatalf("object still on disk after DELETE")
	}
}

func TestPresignedRejects(t *testing.T) {
	_, _, ts := newTestServer(t, 1<<30)
	defer ts.Close()
	uri := "/pool/x/y.bin"
	body := []byte("x")

	// Tampered query parameter (size of the signed scope changes).
	putURL := testPresignURL("PUT", ts.URL, uri, "pool", 900, "", nil)
	tampered := putURL + "&extra=1"
	req, _ := http.NewRequest("PUT", tampered, bytes.NewReader(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("tampered URL status = %d, want 403", resp.StatusCode)
	}

	// Expired presigned URL.
	expired := testPresignURL("PUT", ts.URL, uri, "pool", -10, "", nil)
	req, _ = http.NewRequest("PUT", expired, bytes.NewReader(body))
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("expired URL status = %d, want 403", resp.StatusCode)
	}

	// Unknown access key: rebuild the URL with a different key by
	// swapping the credential in the query (signature then mismatches).
	badKey := strings.Replace(testPresignURL("PUT", ts.URL, uri, "pool", 900, "", nil),
		"X-Amz-Credential="+testAK, "X-Amz-Credential=NOPEACCESSKEY00000", 1)
	req, _ = http.NewRequest("PUT", badKey, bytes.NewReader(body))
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("bad access key status = %d, want 403", resp.StatusCode)
	}

	// Missing object -> 404.
	getURL := testPresignURL("GET", ts.URL, "/pool/nope/missing.txt", "pool", 3600, "", nil)
	resp, err = http.Get(getURL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatalf("missing object GET status = %d, want 404", resp.StatusCode)
	}
}

func TestMultipartFlow(t *testing.T) {
	_, dir, ts := newTestServer(t, 1<<30)
	defer ts.Close()
	key := "mp1/big.bin"
	uri := "/pool/" + key
	part1 := bytes.Repeat([]byte("a"), 6<<20)
	part2 := bytes.Repeat([]byte("b"), 3<<20)
	want := append(append([]byte{}, part1...), part2...)

	// CreateMultipartUpload (header auth, like FreePool's signedRequest).
	createReq := testSignedRequest(t, "POST", ts.URL, uri, "uploads", "pool", nil, "application/octet-stream")
	createResp, err := http.DefaultClient.Do(createReq)
	if err != nil {
		t.Fatal(err)
	}
	createBody, _ := io.ReadAll(createResp.Body)
	createResp.Body.Close()
	if createResp.StatusCode != 200 {
		t.Fatalf("create status = %d: %s", createResp.StatusCode, createBody)
	}
	var created struct {
		UploadID string `xml:"UploadId"`
	}
	if err := xml.Unmarshal(createBody, &created); err != nil || created.UploadID == "" {
		t.Fatalf("bad create response: %s / %v", createBody, err)
	}

	// UploadPart 1 and 2 via presigned URLs (like FreePool issues).
	etagFor := func(partNo int, data []byte) string {
		extra := map[string]string{
			"partNumber": fmt.Sprintf("%d", partNo),
			"uploadId":   created.UploadID,
		}
		u := testPresignURL("PUT", ts.URL, uri, "pool", 900, "application/octet-stream", extra)
		req, _ := http.NewRequest("PUT", u, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/octet-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("part %d status = %d", partNo, resp.StatusCode)
		}
		return resp.Header.Get("ETag")
	}
	etag1 := etagFor(1, part1)
	etag2 := etagFor(2, part2)

	// CompleteMultipartUpload (header auth, XML body).
	completeXML := fmt.Sprintf(
		`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>%s</ETag></Part>`+
			`<Part><PartNumber>2</PartNumber><ETag>%s</ETag></Part></CompleteMultipartUpload>`,
		etag1, etag2)
	completeReq := testSignedRequest(t, "POST", ts.URL, uri, "uploadId="+created.UploadID, "pool", []byte(completeXML), "application/xml")
	completeResp, err := http.DefaultClient.Do(completeReq)
	if err != nil {
		t.Fatal(err)
	}
	completeBody, _ := io.ReadAll(completeResp.Body)
	completeResp.Body.Close()
	if completeResp.StatusCode != 200 {
		t.Fatalf("complete status = %d: %s", completeResp.StatusCode, completeBody)
	}
	// Final object must be one whole file with the concatenated bytes.
	data, err := os.ReadFile(filepath.Join(dir, "mp1", "big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, want) {
		t.Fatalf("completed object bytes differ (got %d, want %d)", len(data), len(want))
	}
	// Final ETag is md5-of-part-md5s + "-2".
	h1 := md5.Sum(part1)
	h2 := md5.Sum(part2)
	combined := md5.New()
	combined.Write(h1[:])
	combined.Write(h2[:])
	wantETag := fmt.Sprintf("%x-2", combined.Sum(nil))
	// GET it back and compare the ETag header.
	getURL := testPresignURL("GET", ts.URL, uri, "pool", 3600, "", nil)
	resp, err := http.Get(getURL)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !bytes.Equal(got, want) {
		t.Fatalf("GET after complete differs")
	}
	if strings.Trim(resp.Header.Get("ETag"), `"`) != wantETag {
		t.Fatalf("ETag = %s, want %s", resp.Header.Get("ETag"), wantETag)
	}
	// No staging leftovers.
	if entries, _ := os.ReadDir(filepath.Join(dir, ".uploads")); len(entries) != 0 {
		t.Fatalf(".uploads not cleaned: %v", entries)
	}
}

func TestQuota(t *testing.T) {
	_, _, ts := newTestServer(t, 1024) // 1 KiB quota
	defer ts.Close()
	uri := "/pool/q/big.bin"
	body := bytes.Repeat([]byte("z"), 2048)
	putURL := testPresignURL("PUT", ts.URL, uri, "pool", 900, "", nil)
	req, _ := http.NewRequest("PUT", putURL, bytes.NewReader(body))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("over-quota PUT status = %d, want 403", resp.StatusCode)
	}
}

func TestConcurrentComplete(t *testing.T) {
	// A client that retries a slow complete must not spawn parallel
	// concatenations: the per-upload lock serializes them, exactly one
	// final object appears, and no .tmp files leak.
	_, dir, ts := newTestServer(t, 1<<30)
	defer ts.Close()
	key := "cc1/big.bin"
	uri := "/pool/" + key
	part1 := bytes.Repeat([]byte("a"), 1<<20)
	part2 := bytes.Repeat([]byte("b"), 1<<20)
	want := append(append([]byte{}, part1...), part2...)

	createReq := testSignedRequest(t, "POST", ts.URL, uri, "uploads", "pool", nil, "application/octet-stream")
	createResp, err := http.DefaultClient.Do(createReq)
	if err != nil {
		t.Fatal(err)
	}
	createBody, _ := io.ReadAll(createResp.Body)
	createResp.Body.Close()
	if createResp.StatusCode != 200 {
		t.Fatalf("create status = %d: %s", createResp.StatusCode, createBody)
	}
	var created struct {
		UploadID string `xml:"UploadId"`
	}
	if err := xml.Unmarshal(createBody, &created); err != nil {
		t.Fatal(err)
	}
	etagFor := func(partNo int, data []byte) string {
		extra := map[string]string{
			"partNumber": fmt.Sprintf("%d", partNo),
			"uploadId":   created.UploadID,
		}
		u := testPresignURL("PUT", ts.URL, uri, "pool", 900, "application/octet-stream", extra)
		req, _ := http.NewRequest("PUT", u, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/octet-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("part %d status = %d", partNo, resp.StatusCode)
		}
		return resp.Header.Get("ETag")
	}
	etag1 := etagFor(1, part1)
	etag2 := etagFor(2, part2)

	completeXML := fmt.Sprintf(
		`<CompleteMultipartUpload><Part><PartNumber>1</PartNumber><ETag>%s</ETag></Part>`+
			`<Part><PartNumber>2</PartNumber><ETag>%s</ETag></Part></CompleteMultipartUpload>`,
		etag1, etag2)
	// Fire 3 concurrent completes for the same upload.
	done := make(chan int, 3)
	for i := 0; i < 3; i++ {
		go func() {
			req := testSignedRequest(t, "POST", ts.URL, uri,
				"uploadId="+created.UploadID, "pool", []byte(completeXML), "application/xml")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				done <- -1
				return
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			done <- resp.StatusCode
		}()
	}
	var okCount int
	for i := 0; i < 3; i++ {
		if code := <-done; code == 200 {
			okCount++
		}
	}
	if okCount != 1 {
		t.Fatalf("want exactly 1 successful complete, got %d", okCount)
	}
	data, err := os.ReadFile(filepath.Join(dir, "cc1", "big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, want) {
		t.Fatalf("completed object bytes differ")
	}
	entries, _ := os.ReadDir(filepath.Join(dir, "cc1"))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Fatalf("leaked temp file: %s", e.Name())
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, ".uploads")); len(entries) != 0 {
		t.Fatalf(".uploads not cleaned: %v", entries)
	}
}

func TestHealth(t *testing.T) {
	_, _, ts := newTestServer(t, 1<<30)
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("health status = %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("health body = %s", body)
	}
}

type listResultTest struct {
	XMLName               xml.Name `xml:"ListBucketResult"`
	Name                  string   `xml:"Name"`
	Prefix                string   `xml:"Prefix"`
	KeyCount              int      `xml:"KeyCount"`
	MaxKeys               int      `xml:"MaxKeys"`
	IsTruncated           bool     `xml:"IsTruncated"`
	NextContinuationToken string   `xml:"NextContinuationToken"`
	Contents              []struct {
		Key  string `xml:"Key"`
		Size int64  `xml:"Size"`
	} `xml:"Contents"`
}

func listObjectsTest(t *testing.T, ts *httptest.Server, query string) (int, listResultTest) {
	t.Helper()
	uri := "/pool/"
	req := testSignedRequest(t, "GET", ts.URL, uri, query, "pool", nil, "")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var out listResultTest
	if resp.StatusCode == 200 {
		if err := xml.Unmarshal(body, &out); err != nil {
			t.Fatalf("List XML parse: %v\n%s", err, body)
		}
	}
	return resp.StatusCode, out
}

func putObjectTest(t *testing.T, ts *httptest.Server, key string, body []byte) {
	t.Helper()
	uri := "/pool/" + key
	putURL := testPresignURL("PUT", ts.URL, uri, "pool", 900, "text/plain", nil)
	req, _ := http.NewRequest("PUT", putURL, bytes.NewReader(body))
	req.Header.Set("Content-Type", "text/plain")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("PUT %s status = %d", key, resp.StatusCode)
	}
}

func TestListObjects(t *testing.T) {
	_, _, ts := newTestServer(t, 1<<30)
	defer ts.Close()
	putObjectTest(t, ts, "a/x.txt", []byte("x"))
	putObjectTest(t, ts, "a/y.txt", []byte("yy"))
	putObjectTest(t, ts, "b/z.txt", []byte("zzz"))

	// Full listing, sorted.
	code, res := listObjectsTest(t, ts, "list-type=2")
	if code != 200 {
		t.Fatalf("List status = %d", code)
	}
	if res.KeyCount != 3 || res.IsTruncated {
		t.Fatalf("full list: count=%d truncated=%v (%+v)", res.KeyCount, res.IsTruncated, res)
	}
	got := []string{res.Contents[0].Key, res.Contents[1].Key, res.Contents[2].Key}
	want := []string{"a/x.txt", "a/y.txt", "b/z.txt"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("keys = %v, want %v", got, want)
		}
	}
	if res.Contents[2].Size != 3 {
		t.Fatalf("size of b/z.txt = %d, want 3", res.Contents[2].Size)
	}

	// Prefix filter.
	_, res = listObjectsTest(t, ts, "list-type=2&prefix=a%2F")
	if res.KeyCount != 2 {
		t.Fatalf("prefix a/: count=%d, want 2", res.KeyCount)
	}

	// Pagination: 2 per page.
	_, res = listObjectsTest(t, ts, "list-type=2&max-keys=2")
	if res.KeyCount != 2 || !res.IsTruncated || res.NextContinuationToken != "a/y.txt" {
		t.Fatalf("page 1: %+v", res)
	}
	_, res = listObjectsTest(t, ts, "list-type=2&max-keys=2&continuation-token=a%2Fy.txt")
	if res.KeyCount != 1 || res.IsTruncated || res.Contents[0].Key != "b/z.txt" {
		t.Fatalf("page 2: %+v", res)
	}

	// No auth -> 403.
	req, _ := http.NewRequest("GET", ts.URL+"/pool/?list-type=2", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("unauthenticated List status = %d, want 403", resp.StatusCode)
	}
}

func TestListObjectsExcludesStaging(t *testing.T) {
	_, dir, ts := newTestServer(t, 1<<30)
	defer ts.Close()
	putObjectTest(t, ts, "f1/real.bin", []byte("data"))
	// A hidden file on disk and an in-progress multipart upload must
	// not show up in the listing.
	os.WriteFile(filepath.Join(dir, ".hidden"), []byte("h"), 0644)
	createURL := testPresignURL("POST", ts.URL, "/pool/f1/other.bin", "pool", 900, "", map[string]string{"uploads": ""})
	req, _ := http.NewRequest("POST", createURL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("CreateMultipartUpload status = %d", resp.StatusCode)
	}
	_, res := listObjectsTest(t, ts, "list-type=2")
	if res.KeyCount != 1 || res.Contents[0].Key != "f1/real.bin" {
		t.Fatalf("listing leaked staging/hidden files: %+v", res)
	}
}
