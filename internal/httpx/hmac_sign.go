package httpx

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	HiopsDateHeader      = "X-Hiops-Date"
	HiopsSignatureHeader = "X-Hiops-Signature"
)

// CanonicalHiopsHMACString constructs the 5-line canonical signing string defined in 方案 5.7
// (docs/接口调用签名规范.md).
func CanonicalHiopsHMACString(method string, u *url.URL, body []byte, dateRFC3339 string) string {
	canonicalMethod := strings.ToUpper(strings.TrimSpace(method))
	if canonicalMethod == "" {
		canonicalMethod = http.MethodGet
	}
	canonicalPath := "/"
	if u != nil && u.EscapedPath() != "" {
		canonicalPath = u.EscapedPath()
	}
	canonicalQuery := ""
	if u != nil {
		q := u.Query()
		keys := make([]string, 0, len(q))
		for k := range q {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			vals := slices.Clone(q[k])
			sort.Strings(vals)
			for _, v := range vals {
				parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(v))
			}
		}
		canonicalQuery = strings.Join(parts, "&")
	}
	bodySum := sha256.Sum256(body)
	return strings.Join([]string{
		canonicalMethod,
		canonicalPath,
		canonicalQuery,
		hex.EncodeToString(bodySum[:]),
		dateRFC3339,
	}, "\n")
}

// SignHiopsHMACSHA256 computes X-Hiops-Date and X-Hiops-Signature per 方案 5.7.
func SignHiopsHMACSHA256(req *http.Request, body []byte, secret string, now time.Time) (dateHeader, sigHex string) {
	dateHeader = now.UTC().Truncate(time.Second).Format(time.RFC3339)
	canonical := CanonicalHiopsHMACString(req.Method, req.URL, body, dateHeader)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(canonical))
	sigHex = hex.EncodeToString(mac.Sum(nil))
	return dateHeader, sigHex
}

// VerifyHiopsHMACSHA256 verifies a request signed per 方案 5.7 using secret.
func VerifyHiopsHMACSHA256(req *http.Request, body []byte, secret string) bool {
	if req == nil || secret == "" {
		return false
	}
	dateHeader := strings.TrimSpace(req.Header.Get(HiopsDateHeader))
	sigHex := strings.ToLower(strings.TrimSpace(req.Header.Get(HiopsSignatureHeader)))
	if dateHeader == "" || len(sigHex) != 64 {
		return false
	}
	got, err := hex.DecodeString(sigHex)
	if err != nil || len(got) != sha256.Size {
		return false
	}
	canonical := CanonicalHiopsHMACString(req.Method, req.URL, body, dateHeader)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(canonical))
	return hmac.Equal(got, mac.Sum(nil))
}
