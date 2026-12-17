package main

// SigV4 verification for the pool agent. It mirrors the signing rules
// in FreePool's sigv4.go (verified against AWS docs and the U3
// real-bucket test), so anything FreePool signs — presigned PUT/GET
// URLs and Authorization-header requests — verifies here:
//
//   - SignedHeaders are exactly the headers the client sends (host,
//     and content-type for PUT). X-Amz-Date stays a query parameter
//     (presigned) or a header (header auth), never a signed header
//     beyond what the signer listed.
//   - Presigned payload is UNSIGNED-PAYLOAD; header-auth payload is
//     the x-amz-content-sha256 value.
//
// The agent verifies only — it never signs. The canonical request is
// rebuilt from the request as received: the raw query string (already
// percent-encoded by the signer, used verbatim) and EscapedPath().
// Never log a full URL or an Authorization header: both carry
// bearer-capable signatures.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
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

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func isUnreserved(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') ||
		(b >= '0' && b <= '9') || b == '-' || b == '_' || b == '.' || b == '~'
}

// encodeComponent percent-encodes like FreePool's sigv4.go (quote with
// safe="-_.~"). Only used to build test signatures and the rare
// canonical query that arrives unencoded.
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

// canonicalQueryRaw renders a raw query string the way the signer
// canonicalized it: parameters sorted by name, each as name=value
// (a valueless subresource such as "uploads" signs as "uploads=").
// The input is already percent-encoded by the signer, so values are
// used verbatim — never decoded and re-encoded, which would
// double-encode (%2F -> %252F). The exclude parameter (the signature
// itself) is dropped.
func canonicalQueryRaw(raw, exclude string) string {
	if raw == "" {
		return ""
	}
	type kv struct {
		k, v string
	}
	var kvs []kv
	for _, p := range strings.Split(raw, "&") {
		if p == "" {
			continue
		}
		if i := strings.Index(p, "="); i >= 0 {
			kvs = append(kvs, kv{p[:i], p[i+1:]})
		} else {
			kvs = append(kvs, kv{p, ""})
		}
	}
	var kept []kv
	for _, p := range kvs {
		if p.k == exclude {
			continue
		}
		kept = append(kept, p)
	}
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].k < kept[j].k })
	var out []string
	for _, p := range kept {
		out = append(out, p.k+"="+p.v)
	}
	return strings.Join(out, "&")
}

// rawQueryParam returns the first value of a raw query parameter, or "".
// Values are left percent-encoded (callers that need the decoded form
// use r.URL.Query() instead).
func rawQueryParam(raw, name string) string {
	for _, p := range strings.Split(raw, "&") {
		if i := strings.Index(p, "="); i >= 0 {
			if p[:i] == name {
				return p[i+1:]
			}
		} else if p == name {
			return ""
		}
	}
	return ""
}

// hasRawQueryParam reports whether a raw query string contains a
// parameter of the given name (with or without a value).
func hasRawQueryParam(raw, name string) bool {
	for _, p := range strings.Split(raw, "&") {
		if i := strings.Index(p, "="); i >= 0 {
			if p[:i] == name {
				return true
			}
		} else if p == name {
			return true
		}
	}
	return false
}

// canonicalQueryEncode renders a raw query string the way AWS
// canonicalizes it for Authorization-header signatures: parameters
// sorted by name, each as name=value with names and values
// percent-encoded (RFC 3986 unreserved set). This matches FreePool's
// signedRequest (and boto3), so a continuation-token like "fid/name"
// signs identically on both sides. It must NOT be used for presigned
// URLs: those are canonicalized from already-encoded values by the
// signer, so verifyPresigned keeps the verbatim form.
func canonicalQueryEncode(raw string) string {
	if raw == "" {
		return ""
	}
	type kv struct {
		k, v string
	}
	var kvs []kv
	for _, p := range strings.Split(raw, "&") {
		if p == "" {
			continue
		}
		if i := strings.Index(p, "="); i >= 0 {
			kvs = append(kvs, kv{p[:i], p[i+1:]})
		} else {
			kvs = append(kvs, kv{p, ""})
		}
	}
	sort.SliceStable(kvs, func(i, j int) bool { return kvs[i].k < kvs[j].k })
	var out []string
	for _, p := range kvs {
		out = append(out, encodeComponent(p.k)+"="+encodeComponent(p.v))
	}
	return strings.Join(out, "&")
}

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

// signedHeaderValues collects the values of the signed headers from
// the request as received. "host" comes from r.Host; everything else
// from the header map. Values are trimmed; a missing signed header
// is an error (the client must send exactly what was signed).
func signedHeaderValues(r *http.Request, signed []string) (map[string]string, error) {
	out := make(map[string]string, len(signed))
	for _, name := range signed {
		var v string
		if strings.EqualFold(name, "host") {
			v = r.Host
		} else {
			v = r.Header.Get(name)
			if v == "" {
				return nil, fmt.Errorf("signed header %q not sent", name)
			}
		}
		out[strings.ToLower(name)] = strings.TrimSpace(v)
	}
	return out, nil
}

func computeSignature(secret, dateStamp, region, scope, stringToSign string) string {
	return hex.EncodeToString(hmacSHA256(signingKey(secret, dateStamp, region), stringToSign))
}

func signaturesEqual(a, b string) bool {
	ab, err := hex.DecodeString(a)
	if err != nil {
		return false
	}
	bb, err := hex.DecodeString(b)
	if err != nil {
		return false
	}
	return hmac.Equal(ab, bb)
}

// verifyPresigned verifies a query-string (presigned URL) signature.
func (s *server) verifyPresigned(r *http.Request) error {
	raw := r.URL.RawQuery
	params := map[string]string{}
	for _, p := range strings.Split(raw, "&") {
		if i := strings.Index(p, "="); i >= 0 {
			params[p[:i]] = p[i+1:]
		}
	}
	if params["X-Amz-Algorithm"] != "AWS4-HMAC-SHA256" {
		return errors.New("unsupported X-Amz-Algorithm")
	}
	// The credential and signed-headers values arrive percent-encoded
	// ("/" as %2F, ";" as %3B) and must be decoded before splitting.
	cred, err := url.QueryUnescape(params["X-Amz-Credential"])
	if err != nil {
		return fmt.Errorf("bad X-Amz-Credential: %v", err)
	}
	parts := strings.Split(cred, "/")
	if len(parts) != 5 || parts[3] != "s3" || parts[4] != "aws4_request" {
		return errors.New("malformed X-Amz-Credential")
	}
	accessKey, dateStamp, region := parts[0], parts[1], parts[2]
	if accessKey != s.cfg.accessKey {
		return errors.New("unknown access key")
	}
	amzDate := params["X-Amz-Date"]
	if len(amzDate) != 16 || amzDate[:8] != dateStamp {
		return errors.New("X-Amz-Date does not match credential scope")
	}
	t, err := time.Parse("20060102T150405Z", amzDate)
	if err != nil {
		return fmt.Errorf("bad X-Amz-Date: %v", err)
	}
	expires, err := strconv.Atoi(params["X-Amz-Expires"])
	if err != nil || expires < 0 {
		return errors.New("bad X-Amz-Expires")
	}
	now := time.Now().UTC()
	if now.Before(t.Add(-5 * time.Minute)) || now.After(t.Add(time.Duration(expires)*time.Second+5*time.Minute)) {
		return errors.New("presigned URL expired or not yet valid")
	}
	signedRaw, err := url.QueryUnescape(params["X-Amz-SignedHeaders"])
	if err != nil {
		return fmt.Errorf("bad X-Amz-SignedHeaders: %v", err)
	}
	signed := strings.Split(signedRaw, ";")
	headers, err := signedHeaderValues(r, signed)
	if err != nil {
		return err
	}
	query := canonicalQueryRaw(raw, "X-Amz-Signature")
	canonical := buildCanonicalRequest(r.Method, r.URL.EscapedPath(), query, headers, "UNSIGNED-PAYLOAD")
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, region)
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	sig := computeSignature(s.cfg.secretKey, dateStamp, region, scope, stringToSign)
	if !signaturesEqual(sig, params["X-Amz-Signature"]) {
		return errors.New("signature does not match")
	}
	return nil
}

// verifyHeaderAuth verifies an Authorization-header SigV4 signature.
// It checks the signature over the CLAIMED payload hash; the caller
// must separately compare the actual body hash against
// x-amz-content-sha256 when the value is a hex digest.
func (s *server) verifyHeaderAuth(r *http.Request) error {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 ") {
		return errors.New("missing or unsupported Authorization header")
	}
	rest := strings.TrimPrefix(auth, "AWS4-HMAC-SHA256 ")
	fields := map[string]string{}
	for _, part := range strings.Split(rest, ", ") {
		if i := strings.Index(part, "="); i >= 0 {
			fields[part[:i]] = part[i+1:]
		}
	}
	cred := fields["Credential"]
	parts := strings.Split(cred, "/")
	if len(parts) != 5 || parts[3] != "s3" || parts[4] != "aws4_request" {
		return errors.New("malformed Credential")
	}
	accessKey, dateStamp, region := parts[0], parts[1], parts[2]
	if accessKey != s.cfg.accessKey {
		return errors.New("unknown access key")
	}
	amzDate := r.Header.Get("X-Amz-Date")
	if len(amzDate) != 16 || amzDate[:8] != dateStamp {
		return errors.New("X-Amz-Date does not match credential scope")
	}
	t, err := time.Parse("20060102T150405Z", amzDate)
	if err != nil {
		return fmt.Errorf("bad X-Amz-Date: %v", err)
	}
	now := time.Now().UTC()
	if now.Before(t.Add(-5*time.Minute)) || now.After(t.Add(15*time.Minute+5*time.Minute)) {
		return errors.New("request date outside 15-minute window")
	}
	payloadHash := r.Header.Get("X-Amz-Content-Sha256")
	if payloadHash == "" {
		return errors.New("missing X-Amz-Content-Sha256")
	}
	signed := strings.Split(fields["SignedHeaders"], ";")
	headers, err := signedHeaderValues(r, signed)
	if err != nil {
		return err
	}
	// Header-auth signatures canonicalize the query AWS-style
	// (percent-encoded); presigned URLs do not (see
	// canonicalQueryEncode).
	query := canonicalQueryEncode(r.URL.RawQuery)
	canonical := buildCanonicalRequest(r.Method, r.URL.EscapedPath(), query, headers, payloadHash)
	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, region)
	stringToSign := "AWS4-HMAC-SHA256\n" + amzDate + "\n" + scope + "\n" + sha256Hex([]byte(canonical))
	sig := computeSignature(s.cfg.secretKey, dateStamp, region, scope, stringToSign)
	if !signaturesEqual(sig, fields["Signature"]) {
		return errors.New("signature does not match")
	}
	return nil
}

// verifyAuth verifies whichever SigV4 form the request carries:
// presigned query string first, Authorization header second.
func (s *server) verifyAuth(r *http.Request) error {
	if hasRawQueryParam(r.URL.RawQuery, "X-Amz-Signature") {
		return s.verifyPresigned(r)
	}
	if r.Header.Get("Authorization") != "" {
		return s.verifyHeaderAuth(r)
	}
	return errors.New("no SigV4 signature present")
}
