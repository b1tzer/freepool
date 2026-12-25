package main

// SigV4 signing, ported from freepool.py (which was verified byte-for-byte
// against the AWS documentation example) and corrected by the 2026-12-14
// real-bucket test against Altare U3.
//
// Two lessons from that test, encoded here — do not "fix" them back:
//
//  1. Presigned URLs: SignedHeaders must be exactly the headers the
//     client will actually send. boto3 presigns PUT with
//     SignedHeaders=content-type;host and GET with SignedHeaders=host.
//     Including x-amz-content-sha256 or x-amz-date in the signed headers
//     makes U3 (and AWS) reject every request with AccessDenied, because
//     the client never sends those headers. X-Amz-Date stays a query
//     parameter, not a signed header.
//
//  2. User-Agent: the default Go http client sends "Go-http-client/1.1"
//     and Python urllib sends "Python-urllib/3.x"; Cloudflare in front
//     of U3 blocks the latter with error 1010. signedRequest therefore
//     sets a neutral "freepool-go/1.0" User-Agent. It is NOT a signed
//     header, so it cannot break the signature.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

func hmacSHA256(key []byte, msg string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(msg))
	return h.Sum(nil)
}

func signingKey(secret, dateStamp, region string) []byte {
	k := hmacSHA256([]byte("AWS4"+secret), dateStamp)
	k = hmacSHA256(k, region)
	k = hmacSHA256(k, "s3")
	return hmacSHA256(k, "aws4_request")
}

func isUnreserved(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') ||
		(b >= '0' && b <= '9') || b == '-' || b == '_' || b == '.' || b == '~'
}

// encodeComponent percent-encodes like Python's urllib.parse.quote with
// safe="-_.~" (query values) — every other byte becomes %XX uppercase.
func encodeComponent(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if isUnreserved(c) {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// encodeSegment encodes one path segment, keeping "/" as a separator
// between segments (the caller joins them).
func encodeSegment(s string) string { return encodeComponent(s) }

// s3URI builds a path-style URI: /bucket/key, each segment encoded.
func s3URI(bucket, key string) string {
	parts := []string{encodeSegment(bucket)}
	for _, seg := range strings.Split(key, "/") {
		parts = append(parts, encodeSegment(seg))
	}
	return "/" + strings.Join(parts, "/")
}

// buildCanonicalRequest assembles the canonical request. headers maps
// lower-case header name -> value and must already be the exact set of
// signed headers.
func buildCanonicalRequest(method, uri, query string, headers map[string]string, payloadHash string) string {
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)
	var b strings.Builder
	b.WriteString(method + "\n" + uri + "\n" + query + "\n")
	for _, k := range names {
		b.WriteString(k + ":" + headers[k] + "\n")
	}
	b.WriteString("\n" + strings.Join(names, ";") + "\n" + payloadHash)
	return b.String()
}

// presignURL returns a SigV4 presigned URL. endpoint is like
// https://u3.altare.global, uriPath like /bucket/key (path style).
// extraQuery adds query parameters (e.g. partNumber/uploadId) that are
// part of the signature. contentType, when non-empty, is a signed header
// and the client MUST send exactly that Content-Type.
func presignURL(accessKey, secret, method, endpoint, uriPath, region string, expires int, contentType string, extraQuery map[string]string) string {
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	parsed, _ := url.Parse(endpoint)
	hostStr := parsed.Host

	headers := map[string]string{"host": hostStr}
	if contentType != "" {
		headers["content-type"] = contentType
	}
	credential := fmt.Sprintf("%s/%s/%s/s3/aws4_request", accessKey, dateStamp, region)
	params := map[string]string{
		"X-Amz-Algorithm":     "AWS4-HMAC-SHA256",
		"X-Amz-Credential":    credential,
		"X-Amz-Date":          amzDate,
		"X-Amz-Expires":       fmt.Sprintf("%d", expires),
		"X-Amz-SignedHeaders": signedHeaderNames(headers),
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
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" +
		hex.EncodeToString(sha256Sum([]byte(canonical)))
	sig := hex.EncodeToString(hmacSHA256(signingKey(secret, dateStamp, region), stringToSign))
	return strings.TrimRight(endpoint, "/") + uriPath + "?" + query + "&X-Amz-Signature=" + sig
}

func signedHeaderNames(headers map[string]string) string {
	names := make([]string, 0, len(headers))
	for k := range headers {
		names = append(names, k)
	}
	sort.Strings(names)
	return strings.Join(names, ";")
}

func sha256Sum(b []byte) []byte {
	h := sha256.Sum256(b)
	return h[:]
}

// canonicalQueryString renders a raw query string the way AWS and
// botocore canonicalize it: every parameter as name=value, sorted by
// name — including valueless subresources, which sign as "uploads="
// (not bare "uploads"). A bare "uploads" in the canonical request
// makes Garage (and AWS) reject the signature with 403 Invalid
// signature, while boto3's identical CreateMultipartUpload succeeds.
// This was found 2026-12-16 debugging multipart/start against Garage.
func canonicalQueryString(query string) string {
	if query == "" {
		return ""
	}
	type kv struct{ k, v string }
	var kvs []kv
	for _, p := range strings.Split(query, "&") {
		if i := strings.Index(p, "="); i >= 0 {
			kvs = append(kvs, kv{p[:i], p[i+1:]})
		} else {
			kvs = append(kvs, kv{p, ""})
		}
	}
	sort.Slice(kvs, func(i, j int) bool { return kvs[i].k < kvs[j].k })
	var out []string
	for _, p := range kvs {
		out = append(out, encodeComponent(p.k)+"="+encodeComponent(p.v))
	}
	return strings.Join(out, "&")
}

// buildS3Auth returns the Authorization header value and the
// X-Amz-Date for a request. headers maps lower-case header name ->
// value and must already be the exact set of signed headers (the
// x-amz-date is added here, so callers do not set it themselves).
// The canonical request is identical to the one signedRequest used
// to build inline — this is a pure extraction, not a re-signing.
func buildS3Auth(accessKey, secret, method, uriPath, query, region string, headers map[string]string, payloadHash string) (auth, amzDate string) {
	now := time.Now().UTC()
	amzDate = now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	signed := make(map[string]string, len(headers)+1)
	for k, v := range headers {
		signed[k] = v
	}
	signed["x-amz-date"] = amzDate
	canonical := buildCanonicalRequest(method, uriPath, canonicalQueryString(query), signed, payloadHash)
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, region)
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" +
		hex.EncodeToString(sha256Sum([]byte(canonical)))
	sig := hex.EncodeToString(hmacSHA256(signingKey(secret, dateStamp, region), stringToSign))
	auth = fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		accessKey, scope, signedHeaderNames(signed), sig)
	return auth, amzDate
}

// signedRequestStream makes a SigV4-signed request and returns the
// live response (body NOT read): for streaming GETs — the WebDAV
// Range relay and the server-side copy read — where the body must
// flow through instead of buffering. extraHeaders are sent but NOT
// signed (e.g. Range). The caller must close resp.Body. There is no
// overall timeout: the caller's context (usually the DAV request's)
// cancels a hung transfer.
func signedRequestStream(ctx context.Context, accessKey, secret, method, endpoint, uriPath, query, region string, extraHeaders map[string]string) (*http.Response, error) {
	parsed, _ := url.Parse(endpoint)
	hostStr := parsed.Host
	payloadHash := hex.EncodeToString(sha256Sum(nil))
	headers := map[string]string{
		"host":                 hostStr,
		"x-amz-content-sha256": payloadHash,
	}
	auth, amzDate := buildS3Auth(accessKey, secret, method, uriPath, query, region, headers, payloadHash)
	fullURL := strings.TrimRight(endpoint, "/") + uriPath
	if query != "" {
		fullURL += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, method, fullURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	// Not signed. See the file header: Cloudflare blocks Go/Python
	// default User-Agents with error 1010 in front of U3.
	req.Header.Set("User-Agent", "freepool-go/1.0")
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	return (&http.Client{}).Do(req)
}

// signedPutStream performs a SigV4-signed PUT whose body streams
// from r (no buffering): for the WebDAV relay upload, where the
// body can be up to 5 GiB. The payload is signed as
// UNSIGNED-PAYLOAD (supported by S3, U3 and pool-agent — see
// pool-agent/verify.go and s3.go); the signed headers are host,
// x-amz-content-sha256 and content-type. Content-Length is sent
// unsigned, from size. Returns the status and response body.
func signedPutStream(ctx context.Context, accessKey, secret, endpoint, uriPath, region, contentType string, body io.Reader, size int64) (int, []byte, error) {
	code, _, respBody, err := signedPutStreamQuery(ctx, accessKey, secret, endpoint, uriPath, "", region, contentType, body, size)
	return code, respBody, err
}

// signedPutStreamQuery is signedPutStream with a raw query string
// (already in canonical sorted order, e.g.
// "partNumber=2&uploadId=abc"): for the multipart relay part
// upload, where the part number and upload id are part of both the
// URL and the signature. query is "" for a plain object PUT.
// It also returns the response headers: the part upload's ETag
// lives in the header, not the body.
func signedPutStreamQuery(ctx context.Context, accessKey, secret, endpoint, uriPath, query, region, contentType string, body io.Reader, size int64) (int, http.Header, []byte, error) {
	parsed, _ := url.Parse(endpoint)
	hostStr := parsed.Host
	headers := map[string]string{
		"host":                 hostStr,
		"x-amz-content-sha256": "UNSIGNED-PAYLOAD",
		"content-type":         contentType,
	}
	auth, amzDate := buildS3Auth(accessKey, secret, "PUT", uriPath, query, region, headers, "UNSIGNED-PAYLOAD")
	fullURL := strings.TrimRight(endpoint, "/") + uriPath
	if query != "" {
		fullURL += "?" + query
	}
	req, err := http.NewRequestWithContext(ctx, "PUT", fullURL, body)
	if err != nil {
		return 0, nil, nil, err
	}
	req.ContentLength = size
	req.Header.Set("Authorization", auth)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", "UNSIGNED-PAYLOAD")
	req.Header.Set("Content-Type", contentType)
	// Not signed. See the file header: Cloudflare blocks Go/Python
	// default User-Agents with error 1010 in front of U3.
	req.Header.Set("User-Agent", "freepool-go/1.0")
	client := &http.Client{} // no Timeout: the caller's context cancels
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, resp.Header, nil, err
	}
	return resp.StatusCode, resp.Header, respBody, nil
}

// signedCopyObject performs an S3 CopyObject: PUT the destination
// key with x-amz-copy-source pointing at the source key. The copy
// is server-side and atomic — either the object is copied or it is
// not, so callers can safely fall back to a relayed stream copy on
// a non-200 (a backend without CopyObject, like pool-agent). Returns
// the status and the response body (CopyObjectResult XML on 200).
// signedCopyObject issues a server-side PUT Object - Copy. The
// copy runs entirely on the S3 endpoint (no bytes through this
// server). srcBucket may differ from bucket: the migration engine
// uses it for cross-bucket copies on the same endpoint with the
// same credentials. The caller must have verified the two buckets
// are on the same endpoint and access key; otherwise use relay.
func signedCopyObject(accessKey, secret, endpoint, bucket, srcBucket, srcKey, dstKey, region string) (int, []byte, error) {
	parsed, _ := url.Parse(endpoint)
	hostStr := parsed.Host
	payloadHash := hex.EncodeToString(sha256Sum(nil))
	src := "/" + encodeSegment(srcBucket)
	for _, seg := range strings.Split(srcKey, "/") {
		src += "/" + encodeSegment(seg)
	}
	headers := map[string]string{
		"host":                 hostStr,
		"x-amz-content-sha256": payloadHash,
		"x-amz-copy-source":    src,
	}
	auth, amzDate := buildS3Auth(accessKey, secret, "PUT", s3URI(bucket, dstKey), "", region, headers, payloadHash)
	fullURL := strings.TrimRight(endpoint, "/") + s3URI(bucket, dstKey)
	req, err := http.NewRequest("PUT", fullURL, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	req.Header.Set("X-Amz-Copy-Source", src)
	req.Header.Set("User-Agent", "freepool-go/1.0")
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body := make([]byte, 0)
	buf := make([]byte, 8192)
	for {
		n, rerr := resp.Body.Read(buf)
		body = append(body, buf[:n]...)
		if rerr != nil {
			break
		}
	}
	return resp.StatusCode, body, nil
}

// signedRequest makes a real SigV4-signed S3 API call (HEAD / GET / PUT /
// DELETE / POST for CreateMultipartUpload). query is the raw query string
// without "?" (e.g. "uploads"), or "". Returns status, headers, body.
func signedRequest(accessKey, secret, method, endpoint, uriPath, query, region string, body []byte, contentType string) (int, http.Header, []byte, error) {
	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	parsed, _ := url.Parse(endpoint)
	hostStr := parsed.Host
	payloadHash := hex.EncodeToString(sha256Sum(body))
	headers := map[string]string{
		"host":                 hostStr,
		"x-amz-content-sha256": payloadHash,
		"x-amz-date":           amzDate,
	}
	if contentType != "" {
		headers["content-type"] = contentType
	}
	canonical := buildCanonicalRequest(method, uriPath, canonicalQueryString(query), headers, payloadHash)
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, region)
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" +
		hex.EncodeToString(sha256Sum([]byte(canonical)))
	sig := hex.EncodeToString(hmacSHA256(signingKey(secret, dateStamp, region), stringToSign))
	auth := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		accessKey, scope, signedHeaderNames(headers), sig)

	fullURL := strings.TrimRight(endpoint, "/") + uriPath
	if query != "" {
		fullURL += "?" + query
	}
	var reqBody *strings.Reader
	if len(body) > 0 {
		reqBody = strings.NewReader(string(body))
	}
	var req *http.Request
	var err error
	if reqBody != nil {
		req, err = http.NewRequest(method, fullURL, reqBody)
	} else {
		req, err = http.NewRequest(method, fullURL, nil)
	}
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	// Not signed. See the file header: Cloudflare blocks Go/Python
	// default User-Agents with error 1010 in front of U3.
	req.Header.Set("User-Agent", "freepool-go/1.0")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	respBody := make([]byte, 0)
	buf := make([]byte, 8192)
	for {
		n, rerr := resp.Body.Read(buf)
		respBody = append(respBody, buf[:n]...)
		if rerr != nil {
			break
		}
	}
	return resp.StatusCode, resp.Header, respBody, nil
}
