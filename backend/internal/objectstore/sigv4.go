package objectstore

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

const (
	emptyPayload    = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	unsignedPayload = "UNSIGNED-PAYLOAD"
)

// Sign adds the AWS4-HMAC-SHA256 signature of the account to req. The body of
// an upload is not signed.
func (s Store) Sign(req *http.Request, now time.Time) {
	s.sign(req, now, "")
}

func (s Store) sign(req *http.Request, now time.Time, payload string) {
	stamp := now.UTC().Format("20060102T150405Z")
	region := cmp.Or(s.Region, "us-east-1")
	if payload == "" {
		payload = emptyPayload
		if req.Body != nil && req.ContentLength != 0 {
			payload = unsignedPayload
		}
	}
	req.Header.Set("x-amz-date", stamp)
	req.Header.Set("x-amz-content-sha256", payload)

	headers, names := canonicalHeaders(req)
	canonical := digest(strings.Join([]string{req.Method, escape(cmp.Or(req.URL.Path, "/"), "/"), canonicalQuery(req.URL.Query()), headers, names, payload}, "\n"))
	scope := stamp[:8] + "/" + region + "/s3/aws4_request"
	key := []byte("AWS4" + s.SecretKey)
	for _, part := range strings.Split(scope, "/") {
		key = mac(key, part)
	}
	signature := mac(key, strings.Join([]string{"AWS4-HMAC-SHA256", stamp, scope, canonical}, "\n"))
	req.Header.Set("Authorization", "AWS4-HMAC-SHA256 Credential="+s.AccessKey+"/"+scope+
		", SignedHeaders="+names+", Signature="+hex.EncodeToString(signature))
}

func digest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

func mac(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

// canonicalHeaders lists the headers that the signature covers: the host, the
// type and condition of an upload, and the x-amz headers.
func canonicalHeaders(req *http.Request) (canonical, names string) {
	values := map[string]string{"host": cmp.Or(req.Host, req.URL.Host)}
	for name, v := range req.Header {
		if name = strings.ToLower(name); name == "content-type" || name == "if-none-match" || strings.HasPrefix(name, "x-amz-") {
			values[name] = strings.Join(v, ",")
		}
	}
	signed := make([]string, 0, len(values))
	for name := range values {
		signed = append(signed, name)
	}
	slices.Sort(signed)
	var b strings.Builder
	for _, name := range signed {
		b.WriteString(name + ":" + strings.TrimSpace(values[name]) + "\n")
	}
	return b.String(), strings.Join(signed, ";")
}

func canonicalQuery(query url.Values) string {
	var pairs []string
	for name, values := range query {
		for _, v := range values {
			pairs = append(pairs, escape(name, "")+"="+escape(v, ""))
		}
	}
	slices.Sort(pairs)
	return strings.Join(pairs, "&")
}

// escape percent-encodes everything but the unreserved characters and keep.
func escape(s, keep string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || strings.IndexByte("-_.~"+keep, c) >= 0 {
			b.WriteByte(c)
		} else {
			b.Write([]byte{'%', hexDigits[c>>4], hexDigits[c&15]})
		}
	}
	return b.String()
}
