package main

import (
	"encoding/xml"
	"fmt"
)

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
