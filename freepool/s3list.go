package main

import (
	"encoding/xml"
	"fmt"
	"net/url"
	"strings"
)

// s3ListMaxPages caps a usage listing: 100 pages of 1000 keys
// (100k objects). FreePool-managed buckets are small; past the cap
// the listing stops and reports truncated instead of walking a
// foreign bucket forever. Each page is bounded by signedRequest's
// 30s client timeout.
const s3ListMaxPages = 100

// s3ListStats lists a bucket's objects (ListObjectsV2, max-keys
// 1000 per page) and returns the total bytes and object count. S3
// has no capacity/quota API, so used space is the only number a
// listing can produce — it is what the connectivity test reports
// and what the capacity prefill pairs with. A non-200 page returns
// a precise error (S3 Code + Message when the body parses).
func s3ListStats(endpoint, bucket, region, ak, sk string) (usedBytes int64, count int, truncated bool, err error) {
	type listContents struct {
		Key  string `xml:"Key"`
		Size int64  `xml:"Size"`
	}
	type listResult struct {
		XMLName               xml.Name       `xml:"ListBucketResult"`
		IsTruncated           bool           `xml:"IsTruncated"`
		NextContinuationToken string         `xml:"NextContinuationToken"`
		Contents              []listContents `xml:"Contents"`
	}
	token := ""
	for page := 0; page < s3ListMaxPages; page++ {
		q := "list-type=2&max-keys=1000"
		if token != "" {
			q += "&continuation-token=" + encodeComponent(token)
		}
		code, _, body, reqErr := signedRequest(ak, sk, "GET", endpoint, s3URI(bucket, ""), q, region, nil, "")
		if reqErr != nil {
			return 0, 0, false, reqErr
		}
		if code != 200 {
			return 0, 0, false, fmt.Errorf("%s", s3ErrorMessage(code, body))
		}
		var res listResult
		if err := xml.Unmarshal(body, &res); err != nil {
			return 0, 0, false, fmt.Errorf("ListObjectsV2 on %s: bad XML: %v", bucket, err)
		}
		for _, c := range res.Contents {
			usedBytes += c.Size
			count++
		}
		if !res.IsTruncated || res.NextContinuationToken == "" {
			return usedBytes, count, false, nil
		}
		token = res.NextContinuationToken
	}
	return usedBytes, count, true, nil
}

// s3ErrorMessage extracts Code + Message from an S3 error XML body
// ("NoSuchBucket: The specified bucket does not exist"); when the
// body is not an S3 error it falls back to the HTTP status.
func s3ErrorMessage(code int, body []byte) string {
	var e struct {
		XMLName xml.Name `xml:"Error"`
		Code    string   `xml:"Code"`
		Message string   `xml:"Message"`
	}
	if err := xml.Unmarshal(body, &e); err == nil && e.Code != "" {
		if e.Message != "" {
			return e.Code + ": " + e.Message
		}
		return e.Code
	}
	if len(body) > 0 {
		return fmt.Sprintf("HTTP %d: %s", code, strings.TrimSpace(string(body)))
	}
	return fmt.Sprintf("HTTP %d", code)
}

// s3CapacityPreset matches an endpoint hostname to a provider's
// known free-tier capacity, for prefilling the capacity field when
// a backend is added. S3 has no quota API, so this is the only way
// to suggest a capacity without asking the user; the value is a
// prefill the user can change, never something FreePool enforces
// or verifies against the provider.
func s3CapacityPreset(endpoint string) (bytes int64, provider string, ok bool) {
	host := ""
	if u, err := url.Parse(endpoint); err == nil {
		host = strings.ToLower(u.Hostname())
	}
	if host == "" {
		return 0, "", false
	}
	const GiB = 1024 * 1024 * 1024
	switch {
	case host == "r2.cloudflarestorage.com" || strings.HasSuffix(host, ".r2.cloudflarestorage.com"):
		return 10 * GiB, "r2", true
	case host == "u3.altare.global" || strings.HasSuffix(host, ".altare.global"):
		return 10 * GiB, "u3", true
	case strings.Contains(host, ".compat.objectstorage.") && strings.HasSuffix(host, ".oraclecloud.com"):
		return 20 * GiB, "oracle", true
	}
	return 0, "", false
}

// listBackendObjects enumerates every object key in a backend via
// ListObjectsV2 (signed GET, the same signedRequest FreePool already
// uses for HEAD/DELETE). Used by /api/reconcile to find orphan
// objects. Works for U3 and for pool-agent (ListObjectsV2 since
// 1.1.0). The continuation token is percent-encoded before signing:
// signedRequest canonicalizes query values AWS-style, and both sides
// agree on the encoded form.
func listBackendObjects(b Backend) ([]string, error) {
	ak, sk := backendCreds(b.Name)
	if ak == "" {
		return nil, fmt.Errorf("no credentials for %s", b.Name)
	}
	type listContents struct {
		Key string `xml:"Key"`
	}
	type listResult struct {
		XMLName               xml.Name       `xml:"ListBucketResult"`
		IsTruncated           bool           `xml:"IsTruncated"`
		NextContinuationToken string         `xml:"NextContinuationToken"`
		Contents              []listContents `xml:"Contents"`
	}
	var out []string
	token := ""
	for {
		q := "list-type=2&max-keys=1000"
		if token != "" {
			q += "&continuation-token=" + encodeComponent(token)
		}
		code, _, body, err := signedRequest(ak, sk, "GET", b.Endpoint, s3URI(b.Bucket, ""), q, b.Region, nil, "")
		if err != nil {
			return nil, err
		}
		if code != 200 {
			return nil, fmt.Errorf("ListObjectsV2 on %s: HTTP %d", b.Name, code)
		}
		var res listResult
		if err := xml.Unmarshal(body, &res); err != nil {
			return nil, fmt.Errorf("ListObjectsV2 on %s: bad XML: %v", b.Name, err)
		}
		for _, c := range res.Contents {
			out = append(out, c.Key)
		}
		if !res.IsTruncated || res.NextContinuationToken == "" {
			break
		}
		token = res.NextContinuationToken
	}
	return out, nil
}
