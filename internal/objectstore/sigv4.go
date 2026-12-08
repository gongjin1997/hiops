package objectstore

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	// SignatureV2 selects legacy S3-compatible SigV2 HMAC-SHA1 request signing.
	SignatureV2 = "v2"
	// SignatureV4 selects standard AWS4-HMAC-SHA256 signing required by modern MinIO and S3.
	SignatureV4 = "v4"

	defaultS3Region  = "us-east-1"
	emptyPayloadHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	unsignedPayload  = "UNSIGNED-PAYLOAD"
)

func (o ObjectStore) effectiveRegion() string {
	r := strings.TrimSpace(o.Region)
	if r == "" {
		return defaultS3Region
	}
	return r
}

func (o ObjectStore) effectiveSignatureVersion() (string, error) {
	v := strings.ToLower(strings.TrimSpace(o.SignatureVersion))
	switch v {
	case "", SignatureV2:
		return SignatureV2, nil
	case SignatureV4:
		return SignatureV4, nil
	default:
		return "", errors.New("对象存储签名版本仅支持 v2 或 v4")
	}
}

func validS3Region(region string) bool {
	if region == "" {
		return true
	}
	if len(region) > 64 {
		return false
	}
	for _, ch := range region {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '-') {
			return false
		}
	}
	return true
}

func (o ObjectStore) signV4(req *http.Request, query url.Values, now time.Time) {
	now = now.UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	region := o.effectiveRegion()

	payloadHash := emptyPayloadHash
	if req.Body != nil && req.ContentLength != 0 {
		payloadHash = unsignedPayload
	}
	req.Header.Del("Date")
	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", payloadHash)

	host := req.Host
	if host == "" && req.URL != nil {
		host = req.URL.Host
	}

	canonicalHeaders, signedHeaders := sigV4CanonicalHeaders(req.Header, host)
	canonicalURI := sigV4CanonicalURI(req.URL.Path)
	canonicalQuery := sigV4CanonicalQuery(query)

	canonicalRequest := strings.Join([]string{
		req.Method,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")

	scope := dateStamp + "/" + region + "/s3/aws4_request"
	crSum := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		hex.EncodeToString(crSum[:]),
	}, "\n")

	signingKey := sigV4SigningKey(o.SecretKey, dateStamp, region, "s3")
	signature := hex.EncodeToString(hmacSHA256(signingKey, stringToSign))

	req.Header.Set("Authorization",
		"AWS4-HMAC-SHA256 Credential="+o.AccessKey+"/"+scope+
			", SignedHeaders="+signedHeaders+
			", Signature="+signature)
}

func sigV4SigningKey(secretKey, dateStamp, region, service string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secretKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	return hmacSHA256(kService, "aws4_request")
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(data))
	return mac.Sum(nil)
}

func sigV4CanonicalHeaders(headers http.Header, host string) (canonical string, signed string) {
	collected := map[string][]string{
		"host": {strings.TrimSpace(host)},
	}
	for k, vals := range headers {
		lk := strings.ToLower(k)
		if lk == "authorization" || lk == "user-agent" || lk == "accept-encoding" || lk == "content-length" {
			continue
		}
		if lk == "content-type" || lk == "if-match" || lk == "if-none-match" || strings.HasPrefix(lk, "x-amz-") {
			cleaned := make([]string, 0, len(vals))
			for _, v := range vals {
				cleaned = append(cleaned, collapseSpaces(strings.TrimSpace(v)))
			}
			collected[lk] = cleaned
		}
	}
	names := make([]string, 0, len(collected))
	for k := range collected {
		names = append(names, k)
	}
	sort.Strings(names)
	var b strings.Builder
	for _, k := range names {
		b.WriteString(k)
		b.WriteByte(':')
		b.WriteString(strings.Join(collected[k], ","))
		b.WriteByte('\n')
	}
	return b.String(), strings.Join(names, ";")
}

func collapseSpaces(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	inSpace := false
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' || s[i] == '\t' {
			if !inSpace {
				b.WriteByte(' ')
				inSpace = true
			}
			continue
		}
		inSpace = false
		b.WriteByte(s[i])
	}
	return b.String()
}

func sigV4CanonicalURI(p string) string {
	if p == "" {
		return "/"
	}
	parts := strings.Split(p, "/")
	for i, seg := range parts {
		parts[i] = awsPercentEncode(seg)
	}
	out := strings.Join(parts, "/")
	if !strings.HasPrefix(out, "/") {
		out = "/" + out
	}
	return out
}

func sigV4CanonicalQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	type kv struct{ k, v string }
	var pairs []kv
	for k, vals := range q {
		ek := awsPercentEncode(k)
		if len(vals) == 0 {
			pairs = append(pairs, kv{ek, ""})
			continue
		}
		for _, v := range vals {
			pairs = append(pairs, kv{ek, awsPercentEncode(v)})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].k != pairs[j].k {
			return pairs[i].k < pairs[j].k
		}
		return pairs[i].v < pairs[j].v
	})
	var b strings.Builder
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(p.k)
		b.WriteByte('=')
		b.WriteString(p.v)
	}
	return b.String()
}

func awsPercentEncode(s string) string {
	const hexChars = "0123456789ABCDEF"
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hexChars[c>>4])
			b.WriteByte(hexChars[c&0x0f])
		}
	}
	return b.String()
}
