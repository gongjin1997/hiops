package modelfile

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
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"hiops/internal/deploy/contract"
	"hiops/internal/outbound"
)

var modelFileSignatureTransport = &http.Transport{
	DialContext:            outbound.SafeOutboundDialContext(&net.Dialer{Timeout: contract.ModelFileSignatureTimeout}, false),
	TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
	TLSHandshakeTimeout:    contract.ModelFileSignatureTimeout,
	ResponseHeaderTimeout:  contract.ModelFileSignatureTimeout,
	MaxResponseHeaderBytes: 16 << 10,
	DisableCompression:     true,
	DisableKeepAlives:      true,
}

func CheckModelFileSignature(ctx context.Context, app, actor, s3FilePath, verifiedSHA string, policy *contract.ModelFileSignaturePolicy) (string, error) {
	return CheckModelFileSignatureWithTransport(ctx, app, actor, s3FilePath, verifiedSHA, policy, modelFileSignatureTransport)
}

// CheckModelFileSignatureWithTransport allows tests to trust their own loopback
// server without introducing a registered transport option.
func CheckModelFileSignatureWithTransport(ctx context.Context, app, actor, s3FilePath, verifiedSHA string, policy *contract.ModelFileSignaturePolicy, transport http.RoundTripper) (string, error) {
	if policy == nil {
		return "unconfigured", nil
	}
	if err := contract.ValidateModelFileSignaturePolicy(policy); err != nil {
		return "", err
	}
	if len(verifiedSHA) != sha256.Size*2 {
		return "", contract.ModelError("缺少有效的文件 SHA-256 摘要")
	}
	digest, err := hex.DecodeString(verifiedSHA)
	if err != nil {
		return "", contract.ModelError("缺少有效的文件 SHA-256 摘要")
	}
	if policy.PublicKey != "" {
		public, _ := base64.StdEncoding.DecodeString(policy.PublicKey)
		signature, _ := base64.StdEncoding.DecodeString(policy.Signature)
		if ed25519.Verify(public, digest, signature) {
			return "verified", nil
		}
		return "unverified", nil
	}
	if !contract.ValidModelFileSignatureHeader(app) || !contract.ValidModelFileSignatureHeader(actor) ||
		len(s3FilePath) > contract.ModelFileSignatureSourceLimit || !utf8.ValidString(s3FilePath) || strings.ContainsRune(s3FilePath, '\x00') {
		return "", contract.ModelError("文件签名请求身份或对象键无效")
	}
	body, _ := json.Marshal(struct {
		S3FilePath string `json:"s3FilePath"`
	}{s3FilePath})
	ctx, cancel := context.WithTimeout(ctx, contract.ModelFileSignatureTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, policy.Endpoint, bytes.NewReader(body))
	if err != nil {
		return "", contract.ModelError("文件签名请求无效")
	}
	request.Header.Set("appid", app)
	request.Header.Set("userid", actor)
	request.Header.Set("appKey", policy.AppKey)
	request.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: transport, Timeout: contract.ModelFileSignatureTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(request)
	if err != nil {
		return "", contract.ModelError("文件签名服务请求失败")
	}
	defer response.Body.Close()
	if response.StatusCode >= 300 && response.StatusCode < 400 && response.Header.Get("Location") != "" {
		return "", contract.ModelError("文件签名服务不允许重定向")
	}
	if response.StatusCode != http.StatusOK {
		return "unverified", nil
	}
	invalidReply := contract.ModelError("文件签名服务返回无效")
	if response.ContentLength > contract.ModelFileSignatureResponseLimit {
		return "", invalidReply
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, contract.ModelFileSignatureResponseLimit+1))
	if err != nil || len(raw) > contract.ModelFileSignatureResponseLimit {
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
