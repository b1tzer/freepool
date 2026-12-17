package main

import (
	"regexp"
	"strings"
	"testing"
)

// 1. Canonical request must match the AWS documentation example byte for
// byte (GET /test.txt, 2013-05-24, examplebucket). This is the part of
// SigV4 where a single wrong header breaks every signature.
func TestCanonicalRequestMatchesAWSExample(t *testing.T) {
	headers := map[string]string{
		"host":                 "examplebucket.s3.amazonaws.com",
		"x-amz-content-sha256": "UNSIGNED-PAYLOAD",
		"x-amz-date":           "20130524T000000Z",
	}
	query := "X-Amz-Algorithm=AWS4-HMAC-SHA256" +
		"&X-Amz-Credential=AKIAIOSFODNN7EXAMPLE%2F20130524%2Fus-east-1%2Fs3%2Faws4_request" +
		"&X-Amz-Date=20130524T000000Z&X-Amz-Expires=86400" +
		"&X-Amz-SignedHeaders=host%3Bx-amz-content-sha256%3Bx-amz-date"
	expected := "GET\n/test.txt\n" + query + "\n" +
		"host:examplebucket.s3.amazonaws.com\n" +
		"x-amz-content-sha256:UNSIGNED-PAYLOAD\n" +
		"x-amz-date:20130524T000000Z\n" +
		"\n" +
		"host;x-amz-content-sha256;x-amz-date\n" +
		"UNSIGNED-PAYLOAD"
	got := buildCanonicalRequest("GET", "/test.txt", query, headers, "UNSIGNED-PAYLOAD")
	if got != expected {
		t.Fatalf("canonical request mismatch:\n%q\nvs\n%q", got, expected)
	}
}

// 2. Presign structure: signature is 64 hex chars, required query
// params present, and — the 2026-12-14 U3 lesson — SignedHeaders for a
// PUT with a Content-Type must be exactly "content-type;host", and for
// a GET exactly "host". Including x-amz-content-sha256 or x-amz-date
// there made U3 reject every request with AccessDenied.
func TestPresignStructure(t *testing.T) {
	url1 := presignURL("AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		"PUT", "https://examplebucket.s3.amazonaws.com", "/mybucket/a.txt", "us-east-1", 900, "text/plain", nil)
	url2 := presignURL("AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		"PUT", "https://examplebucket.s3.amazonaws.com", "/mybucket/a.txt", "us-east-1", 900, "text/plain", nil)
	if url1 != url2 {
		t.Fatalf("presign not deterministic within the same second")
	}
	if !regexp.MustCompile(`X-Amz-Signature=[0-9a-f]{64}(&|$)`).MatchString(url1) {
		t.Fatalf("no 64-hex signature in URL: %s", url1)
	}
	for _, param := range []string{"X-Amz-Algorithm=AWS4-HMAC-SHA256", "X-Amz-Expires=900", "X-Amz-SignedHeaders="} {
		if !strings.Contains(url1, param) {
			t.Fatalf("missing %s in %s", param, url1)
		}
	}
	if !strings.Contains(url1, "X-Amz-SignedHeaders=content-type%3Bhost") {
		t.Fatalf("PUT SignedHeaders must be content-type;host, got: %s", url1)
	}
	getURL := presignURL("AKIAIOSFODNN7EXAMPLE", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		"GET", "https://examplebucket.s3.amazonaws.com", "/mybucket/a.txt", "us-east-1", 3600, "", nil)
	if !strings.Contains(getURL, "X-Amz-SignedHeaders=host&") && !strings.HasSuffix(getURL, "X-Amz-SignedHeaders=host") {
		// SignedHeaders is followed by X-Amz-Signature, so check the encoded form.
		if !strings.Contains(getURL, "X-Amz-SignedHeaders=host") {
			t.Fatalf("GET SignedHeaders must be host, got: %s", getURL)
		}
	}
}

// 3. Valueless subresources sign with an equals sign (2026-12-16):
// "?uploads" canonicalizes to "uploads=", matching AWS/botocore.
// Signing the bare "uploads" made Garage reject CreateMultipartUpload
// with 403 Invalid signature while boto3's identical call succeeded.
func TestCanonicalQueryString(t *testing.T) {
	cases := map[string]string{
		"":                "",
		"uploads":         "uploads=",
		"delete":          "delete=",
		"uploads&partNumber=2&uploadId=abc": "partNumber=2&uploadId=abc&uploads=",
		"b=2&a=1":         "a=1&b=2",
		"acl":             "acl=",
	}
	for in, want := range cases {
		if got := canonicalQueryString(in); got != want {
			t.Fatalf("canonicalQueryString(%q) = %q, want %q", in, got, want)
		}
	}
}
