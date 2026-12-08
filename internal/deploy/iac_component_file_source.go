package deploy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hiops/internal/httpx"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"hiops/internal/agentproto"
	hiopsstore "hiops/internal/store"
)

// A registration is the exact mapping from an original request to a managed
// file. An environment operator can use the registration only in its own app.
type IACFileRule struct {
	FileName    string                    `json:"fileName,omitempty"`
	Signature   *ModelFileSignaturePolicy `json:"signature,omitempty"`
	Environment string                    `json:"environment"`
	App         string                    `json:"appId"`
	User        string                    `json:"execUser"`
	Source      string                    `json:"sourceType"`
	Reference   string                    `json:"filePath"`
	LocalFile   string                    `json:"localFile,omitempty"`
	Bucket      string                    `json:"bucket,omitempty"`
	Destination string                    `json:"targetPath"`
	Mode        string                    `json:"mode"`
	SHA256      string                    `json:"sha256"`
}

var iacFileUser = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_.-]{0,31}|[0-9]{1,10})$`)

type IACFileRegistry map[string]IACFileRule

func iacFileKey(env, app, user, source, reference, destination string) string {
	return resourceNetworkID("iac-file-request-v1", env, app, user, source, reference, destination)
}

func (rule IACFileRule) fingerprint() string {
	base := resourceNetworkID("iac-file-registration-v1", rule.Environment, rule.App, rule.User, rule.Source, rule.Reference, rule.LocalFile, rule.Bucket, rule.Destination, rule.Mode, rule.SHA256)
	if rule.FileName == "" && rule.Signature == nil {
		return base
	}
	return resourceNetworkID("iac-model-file-registration-v1", base, rule.FileName, modelFileSignatureBinding(rule.Signature))
}

// Admits checks that a queued job still refers to an installed registration.
func (rules IACFileRegistry) Admits(env, app, key, fingerprint string) bool {
	rule, ok := rules[key]
	return ok && rule.Environment == env && rule.App == app && rule.fingerprint() == fingerprint
}

func ParseIACFileRegistry(raw string) (IACFileRegistry, error) {
	rules := IACFileRegistry{}
	if raw == "" {
		return rules, nil
	}
	invalid := errors.New("IaC 文件登记的环境、来源、目标、账号、权限或摘要无效")
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	var entries []IACFileRule
	if len(raw) > 1<<20 || decoder.Decode(&entries) != nil || entries == nil || len(entries) > 256 || decoder.Decode(new(any)) != io.EOF {
		return nil, invalid
	}
	for _, rule := range entries {
		digest, err := hex.DecodeString(rule.SHA256)
		mode, modeErr := strconv.ParseUint(rule.Mode, 8, 16)
		digestRequired := rule.Source != stackConfigSource || rule.SHA256 != ""
		if digestRequired && (err != nil || len(digest) != sha256.Size || strings.ToLower(rule.SHA256) != rule.SHA256) || !validCloudComputeID(rule.Environment) || !validCloudComputeID(rule.App) || !iacFileUser.MatchString(rule.User) || modeErr != nil || len(rule.Mode) != 4 || rule.Mode[0] != '0' || mode > 0777 || !agentproto.ValidOperationPath(strings.TrimSuffix(rule.Destination, "/")) || len(rule.Reference) == 0 || len(rule.Reference) > 4096 || strings.ContainsAny(rule.Reference, "\r\n\x00\\") {
			return nil, invalid
		}
		if validateModelFileSignaturePolicy(rule.Signature) != nil || rule.FileName != "" && rule.Source != "attachment" {
			return nil, invalid
		}
		switch rule.Source {
		case stackConfigSource:
			if !validCloudComputeID(rule.Reference) || rule.Reference == "." || rule.Reference == ".." || rule.LocalFile != "" || rule.Bucket != "" ||
				rule.Signature != nil || !agentproto.ValidOperationPath(rule.Destination) {
				return nil, invalid
			}
		case "attachment":
			id, ok := strings.CutPrefix(rule.Reference, httpx.LegacyFileScheme)
			raw, err := hex.DecodeString(id)
			if !ok || err != nil || len(raw) != 16 && len(raw) != 32 || id != strings.ToLower(id) || rule.LocalFile != "" || rule.Bucket != "" || rule.FileName == "" || len(rule.FileName) > 255 || archiveFilename(rule.FileName) != rule.FileName {
				return nil, invalid
			}
		case "local":
			if !filepath.IsAbs(rule.LocalFile) || filepath.Clean(rule.LocalFile) != rule.LocalFile || rule.LocalFile == "/" || strings.ContainsAny(rule.LocalFile, "\r\n\x00") || rule.Bucket != "" {
				return nil, invalid
			}
		case "url":
			if !validIACDirectSource(rule.Reference) || rule.LocalFile != "" || rule.Bucket != "" {
				return nil, invalid
			}
		case "s3":
			if !fs.ValidPath(rule.Reference) || rule.Reference == "." || !groupKey.MatchString(rule.Bucket) || len(rule.Bucket) > 63 || rule.Bucket == "." || rule.Bucket == ".." || rule.LocalFile != "" {
				return nil, invalid
			}
		default:
			return nil, invalid
		}
		key := iacFileKey(rule.Environment, rule.App, rule.User, rule.Source, rule.Reference, rule.Destination)
		if _, ok := rules[key]; ok || !agentproto.ValidOperationPath(rule.target()) {
			return nil, invalid
		}
		rules[key] = rule
	}
	return rules, nil
}

func (rule IACFileRule) target() string {
	if rule.Source == "local" || rule.Source == stackConfigSource {
		return rule.Destination
	}
	source := rule.Reference
	if rule.Source == "attachment" {
		source = rule.FileName
	}
	if rule.Source == "url" {
		u, err := url.Parse(source)
		if err != nil {
			return ""
		}
		source = u.Path
	}
	name := path.Base(source)
	if name == "." || name == ".." || name == "/" || strings.ContainsAny(name, "\r\n\x00\\") {
		return ""
	}
	target := strings.TrimSuffix(rule.Destination, "/")
	// The original keeps a destination with the same file suffix and otherwise
	// treats it as a directory. A trailing slash explicitly selects a directory.
	if target == rule.Destination && path.Ext(name) == path.Ext(target) {
		return target
	}
	return path.Join(target, name)
}

// Model SendFileService leaves a local destination verbatim. Its object path
// helper compares the last nonempty suffix of the two Java File names.
func (rule IACFileRule) modelTarget() string {
	if rule.Source == "local" || rule.Source == stackConfigSource {
		return rule.Destination
	}
	name := rule.Reference
	switch rule.Source {
	case "url":
		u, err := url.Parse(name)
		if err != nil {
			return ""
		}
		name = u.Path
	case "attachment":
		name = rule.FileName
	}
	name = path.Base(name)
	suffix := func(text string) string {
		parts := strings.Split(strings.TrimRight(path.Base(text), "."), ".")
		if len(parts) > 1 {
			return parts[len(parts)-1]
		}
		return ""
	}
	if suffix(name) == suffix(rule.Destination) {
		return rule.Destination
	}
	return path.Join(rule.Destination, name)
}

func (s service) openIACFile(ctx context.Context, rule IACFileRule) (io.ReadCloser, int64, error) {
	unavailable := modelError("无法读取当前环境登记的源文件")
	switch rule.Source {
	case "attachment":
		var raw string
		if rule.App == "" || rule.App != s.parameterApp || rule.Environment != s.parameterEnvironment || s.db == nil {
			return nil, 0, unavailable
		}
		err := s.db.QueryRowContext(ctx, `SELECT payload->>'content' FROM `+hiopsstore.LegacyTablePrefix+`deployment_doc
 WHERE family=$1 AND id=$2 AND payload->>'appId'=$3 AND payload->>'name'=$4
 AND octet_length(payload->>'content') <= $5`, attachmentFamily, rule.Reference, rule.App, rule.FileName, base64.StdEncoding.EncodedLen(maxArchive)).Scan(&raw)
		if err != nil {
			return nil, 0, unavailable
		}
		data, err := base64.StdEncoding.DecodeString(raw)
		if err != nil || len(data) > maxArchive {
			return nil, 0, unavailable
		}
		return io.NopCloser(bytes.NewReader(data)), int64(len(data)), nil
	case "local":
		before, err := os.Lstat(rule.LocalFile)
		if err != nil || !before.Mode().IsRegular() {
			return nil, 0, unavailable
		}
		f, err := os.OpenFile(rule.LocalFile, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if err != nil {
			return nil, 0, unavailable
		}
		now, err := f.Stat()
		if err != nil || !os.SameFile(before, now) {
			f.Close()
			return nil, 0, unavailable
		}
		return f, now.Size(), nil
	case "s3":
		bucket, err := s.kittingSourceBucket(ctx)
		if err != nil {
			return nil, 0, err
		}
		if bucket != rule.Bucket || !s.store.Configured() {
			return nil, 0, modelError("登记桶与本环境的齐套对象源不符")
		}
		f, size, err := s.store.OpenObject(ctx, bucket, rule.Reference)
		if err != nil {
			return nil, 0, unavailable
		}
		return f, size, nil
	case "url":
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rule.Reference, nil)
		if err != nil {
			return nil, 0, unavailable
		}
		req.Header.Set("Accept-Encoding", "identity")
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.Proxy = nil
		tr.DisableCompression = true
		tr.DisableKeepAlives = true
		client := http.Client{Transport: tr, Timeout: 5 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		res, err := client.Do(req)
		if err != nil {
			return nil, 0, unavailable
		}
		if res.StatusCode != http.StatusOK {
			res.Body.Close()
			return nil, 0, unavailable
		}
		return res.Body, res.ContentLength, nil
	}
	return nil, 0, unavailable
}
