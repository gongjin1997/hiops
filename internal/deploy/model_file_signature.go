package deploy

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// ModelFileSignaturePolicy belongs to the server file registration. Its two
// modes are mutually exclusive. An offline signature covers the raw 32-byte
// SHA-256 digest of the verified file.
type ModelFileSignaturePolicy struct {
	PublicKey string `json:"publicKey,omitempty"`
	Signature string `json:"signature,omitempty"`
	Endpoint  string `json:"endpoint,omitempty"`
	AppKey    string `json:"appKey,omitempty"`
}

const (
	modelFileSignatureTimeout       = 5 * time.Second
	modelFileSignatureResponseLimit = 64 << 10
	modelFileSignatureSourceLimit   = 4096
)

var modelFileSignatureTransport = &http.Transport{
	DialContext:            objectstore.SafeOutboundDialContext(&net.Dialer{Timeout: modelFileSignatureTimeout}, false),
	TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
	TLSHandshakeTimeout:    modelFileSignatureTimeout,
	ResponseHeaderTimeout:  modelFileSignatureTimeout,
	MaxResponseHeaderBytes: 16 << 10,
	DisableCompression:     true,
	DisableKeepAlives:      true,
}

func validateModelFileSignaturePolicy(policy *ModelFileSignaturePolicy) error {
	if policy == nil {
		return nil
	}
	if policy.PublicKey != "" || policy.Signature != "" {
		if policy.Endpoint != "" || policy.AppKey != "" ||
			!validModelFileSignatureBase64(policy.PublicKey, ed25519.PublicKeySize) ||
			!validModelFileSignatureBase64(policy.Signature, ed25519.SignatureSize) {
			return modelError("文件签名公钥或签名登记无效")
		}
		return nil
	}
	endpoint, err := url.Parse(policy.Endpoint)
	if err != nil || len(policy.Endpoint) > 2048 || endpoint.Scheme != "https" || endpoint.Hostname() == "" ||
		endpoint.Opaque != "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery ||
		strings.Contains(policy.Endpoint, "#") || strings.ContainsFunc(endpoint.Path, unicode.IsControl) ||
		!validModelFileSignatureHeader(policy.AppKey) {
		return modelError("文件签名服务登记无效")
	}
	if port := endpoint.Port(); port != "" {
		value, err := strconv.ParseUint(port, 10, 16)
		if err != nil || value == 0 {
			return modelError("文件签名服务登记无效")
		}
	}
	return nil
}

func validModelFileSignatureBase64(text string, size int) bool {
	if len(text) != base64.StdEncoding.EncodedLen(size) {
		return false
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(text)
	return err == nil && len(decoded) == size && base64.StdEncoding.EncodeToString(decoded) == text
}

func validModelFileSignatureHeader(text string) bool {
	return text != "" && len(text) <= 256 && utf8.ValidString(text) && strings.TrimSpace(text) == text &&
		!strings.ContainsFunc(text, unicode.IsControl)
}

func modelFileSignatureBinding(policy *ModelFileSignaturePolicy) string {
	if policy == nil {
		return ""
	}
	// The encoding of this string-only struct is deterministic. Keep the
	// registered endpoint, key and signature out of the persisted binding.
	encoded, _ := json.Marshal(policy)
	digest := sha256.Sum256(append([]byte(httpx.LegacyModelFileSigDomain), encoded...))
	return hex.EncodeToString(digest[:])
}

func checkModelFileSignature(ctx context.Context, app, actor, s3FilePath, verifiedSHA string, policy *ModelFileSignaturePolicy) (string, error) {
	return checkModelFileSignatureWithTransport(ctx, app, actor, s3FilePath, verifiedSHA, policy, modelFileSignatureTransport)
}

// Production supplies the fixed system-trust transport above. Tests can trust
// their own loopback server without introducing a registered transport option.
func checkModelFileSignatureWithTransport(ctx context.Context, app, actor, s3FilePath, verifiedSHA string, policy *ModelFileSignaturePolicy, transport http.RoundTripper) (string, error) {
	if policy == nil {
		return "unconfigured", nil
	}
	if err := validateModelFileSignaturePolicy(policy); err != nil {
		return "", err
	}
	if len(verifiedSHA) != sha256.Size*2 {
		return "", modelError("缺少有效的文件 SHA-256 摘要")
	}
	digest, err := hex.DecodeString(verifiedSHA)
	if err != nil {
		return "", modelError("缺少有效的文件 SHA-256 摘要")
	}
	if policy.PublicKey != "" {
		public, _ := base64.StdEncoding.DecodeString(policy.PublicKey)
		signature, _ := base64.StdEncoding.DecodeString(policy.Signature)
		if ed25519.Verify(public, digest, signature) {
			return "verified", nil
		}
		return "unverified", nil
	}
	if !validModelFileSignatureHeader(app) || !validModelFileSignatureHeader(actor) ||
		len(s3FilePath) > modelFileSignatureSourceLimit || !utf8.ValidString(s3FilePath) || strings.ContainsRune(s3FilePath, '\x00') {
		return "", modelError("文件签名请求身份或对象键无效")
	}
	body, _ := json.Marshal(struct {
		S3FilePath string `json:"s3FilePath"`
	}{s3FilePath})
	ctx, cancel := context.WithTimeout(ctx, modelFileSignatureTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, policy.Endpoint, bytes.NewReader(body))
	if err != nil {
		return "", modelError("文件签名请求无效")
	}
	request.Header.Set("appid", app)
	request.Header.Set("userid", actor)
	request.Header.Set("appKey", policy.AppKey)
	request.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: transport, Timeout: modelFileSignatureTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return "", modelError("文件签名服务请求失败")
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 && response.StatusCode < 400 && response.Header.Get("Location") != "" {
		return "", modelError("文件签名服务不允许重定向")
	}
	if response.StatusCode != http.StatusOK {
		return "unverified", nil
	}
	invalidReply := modelError("文件签名服务返回无效")
	if response.ContentLength > modelFileSignatureResponseLimit {
		return "", invalidReply
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, modelFileSignatureResponseLimit+1))
	if err != nil || len(raw) > modelFileSignatureResponseLimit {
		return "", invalidReply
	}
	outer, err := decodeModelFileSignatureObject(raw)
	if err != nil {
		return "", invalidReply
	}
	code := string(outer["code"])
	if len(code) > 0 && code[0] == '"' {
		if err := json.Unmarshal(outer["code"], &code); err != nil {
			return "", invalidReply
		}
	}
	if _, err := strconv.ParseInt(code, 10, 32); err != nil {
		return "", invalidReply
	}
	if code != "200" {
		return "unverified", nil
	}
	nested, err := decodeModelFileSignatureObject(outer["data"])
	if err != nil {
		return "", invalidReply
	}
	switch string(nested["data"]) {
	case "true":
		return "verified", nil
	case "false":
		return "unverified", nil
	default:
		return "", invalidReply
	}
}

func decodeModelFileSignatureObject(raw []byte) (map[string]json.RawMessage, error) {
	invalid := errors.New("invalid file signature object")
	decoder := json.NewDecoder(bytes.NewReader(raw))
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return nil, invalid
	}
	fields := make(map[string]json.RawMessage)
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		if err != nil || !ok || fields[name] != nil {
			return nil, invalid
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, invalid
		}
		fields[name] = value
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') {
		return nil, invalid
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, invalid
	}
	return fields, nil
}
