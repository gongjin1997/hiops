package contract

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
)

const (
	ScriptOutputMarker              = "@hiops-output:"
	ModelFileSignatureTimeout       = 5 * time.Second
	ModelFileSignatureResponseLimit = 64 << 10
	ModelFileSignatureSourceLimit   = 4096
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

func ValidateModelFileSignaturePolicy(policy *ModelFileSignaturePolicy) error {
	if policy == nil {
		return nil
	}
	if policy.PublicKey != "" || policy.Signature != "" {
		if policy.Endpoint != "" || policy.AppKey != "" ||
			!validModelFileSignatureBase64(policy.PublicKey, ed25519.PublicKeySize) ||
			!validModelFileSignatureBase64(policy.Signature, ed25519.SignatureSize) {
			return ModelError("文件签名公钥或签名登记无效")
		}
		return nil
	}
	endpoint, err := url.Parse(policy.Endpoint)
	if err != nil || len(policy.Endpoint) > 2048 || endpoint.Scheme != "https" || endpoint.Hostname() == "" ||
		endpoint.Opaque != "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.ForceQuery ||
		strings.Contains(policy.Endpoint, "#") || strings.ContainsFunc(endpoint.Path, unicode.IsControl) ||
		!ValidModelFileSignatureHeader(policy.AppKey) {
		return ModelError("文件签名服务登记无效")
	}
	if port := endpoint.Port(); port != "" {
		value, err := strconv.ParseUint(port, 10, 16)
		if err != nil || value == 0 {
			return ModelError("文件签名服务登记无效")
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

func ValidModelFileSignatureHeader(text string) bool {
	return text != "" && len(text) <= 256 && utf8.ValidString(text) && strings.TrimSpace(text) == text &&
		!strings.ContainsFunc(text, unicode.IsControl)
}

func ModelFileSignatureBinding(policy *ModelFileSignaturePolicy) string {
	if policy == nil {
		return ""
	}
	// The encoding of this string-only struct is deterministic. Keep the
	// registered endpoint, key and signature out of the persisted binding.
	encoded, _ := json.Marshal(policy)
	digest := sha256.Sum256(append([]byte(httpx.LegacyModelFileSigDomain), encoded...))
	return hex.EncodeToString(digest[:])
}

// IACFileRule is the exact mapping from an original request to a managed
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

type IACFileRegistry map[string]IACFileRule

func IACFileKey(env, app, user, source, reference, destination string) string {
	return ResourceNetworkID("iac-file-request-v1", env, app, user, source, reference, destination)
}

func (rule IACFileRule) Fingerprint() string {
	base := ResourceNetworkID("iac-file-registration-v1", rule.Environment, rule.App, rule.User, rule.Source, rule.Reference, rule.LocalFile, rule.Bucket, rule.Destination, rule.Mode, rule.SHA256)
	if rule.FileName == "" && rule.Signature == nil {
		return base
	}
	return ResourceNetworkID("iac-model-file-registration-v1", base, rule.FileName, ModelFileSignatureBinding(rule.Signature))
}

// Admits checks that a queued job still refers to an installed registration.
func (rules IACFileRegistry) Admits(env, app, key, fingerprint string) bool {
	rule, ok := rules[key]
	return ok && rule.Environment == env && rule.App == app && rule.Fingerprint() == fingerprint
}

func (rules IACFileRegistry) AdmitsModelFile(order ModelFileOrder) bool {
	rule, ok := rules[order.Registration]
	if !ok || rule.Environment != order.Environment || rule.App != order.App || rule.Fingerprint() != order.Binding ||
		rule.User != order.User || rule.Mode != fmt.Sprintf("%04o", order.Mode) {
		return false
	}
	if origin := order.StackConfig; origin != nil {
		digest, err := hex.DecodeString(order.SHA256)
		return rule.Source == StackConfigSource && origin.ConfigID == rule.Reference && rule.Destination == order.Target &&
			err == nil && len(digest) == sha256.Size && hex.EncodeToString(digest) == order.SHA256 && (rule.SHA256 == "" || rule.SHA256 == order.SHA256)
	}
	return rule.Source != StackConfigSource && rule.ModelTarget() == order.Target && rule.SHA256 == order.SHA256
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
		digestRequired := rule.Source != StackConfigSource || rule.SHA256 != ""
		if digestRequired && (err != nil || len(digest) != sha256.Size || strings.ToLower(rule.SHA256) != rule.SHA256) || !ValidCloudComputeID(rule.Environment) || !ValidCloudComputeID(rule.App) || !IACFileUserRegex.MatchString(rule.User) || modeErr != nil || len(rule.Mode) != 4 || rule.Mode[0] != '0' || mode > 0777 || !agentproto.ValidOperationPath(strings.TrimSuffix(rule.Destination, "/")) || len(rule.Reference) == 0 || len(rule.Reference) > 4096 || strings.ContainsAny(rule.Reference, "\r\n\x00\\") {
			return nil, invalid
		}
		if ValidateModelFileSignaturePolicy(rule.Signature) != nil || rule.FileName != "" && rule.Source != "attachment" {
			return nil, invalid
		}
		switch rule.Source {
		case StackConfigSource:
			if !ValidCloudComputeID(rule.Reference) || rule.Reference == "." || rule.Reference == ".." || rule.LocalFile != "" || rule.Bucket != "" ||
				rule.Signature != nil || !agentproto.ValidOperationPath(rule.Destination) {
				return nil, invalid
			}
		case "attachment":
			id, ok := strings.CutPrefix(rule.Reference, httpx.LegacyFileScheme)
			raw, err := hex.DecodeString(id)
			if !ok || err != nil || len(raw) != 16 && len(raw) != 32 || id != strings.ToLower(id) || rule.LocalFile != "" || rule.Bucket != "" || rule.FileName == "" || len(rule.FileName) > 255 || ArchiveFilename(rule.FileName) != rule.FileName {
				return nil, invalid
			}
		case "local":
			if !filepath.IsAbs(rule.LocalFile) || filepath.Clean(rule.LocalFile) != rule.LocalFile || rule.LocalFile == "/" || strings.ContainsAny(rule.LocalFile, "\r\n\x00") || rule.Bucket != "" {
				return nil, invalid
			}
		case "url":
			if !ValidIACDirectSource(rule.Reference) || rule.LocalFile != "" || rule.Bucket != "" {
				return nil, invalid
			}
		case "s3":
			if !fs.ValidPath(rule.Reference) || rule.Reference == "." || !GroupKey.MatchString(rule.Bucket) || len(rule.Bucket) > 63 || rule.Bucket == "." || rule.Bucket == ".." || rule.LocalFile != "" {
				return nil, invalid
			}
		default:
			return nil, invalid
		}
		key := IACFileKey(rule.Environment, rule.App, rule.User, rule.Source, rule.Reference, rule.Destination)
		if _, ok := rules[key]; ok || !agentproto.ValidOperationPath(rule.Target()) {
			return nil, invalid
		}
		rules[key] = rule
	}
	return rules, nil
}

func (rule IACFileRule) Target() string {
	if rule.Source == "local" || rule.Source == StackConfigSource {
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

// ModelTarget leaves a local destination verbatim. Its object path helper
// compares the last nonempty suffix of the two file names.
func (rule IACFileRule) ModelTarget() string {
	if rule.Source == "local" || rule.Source == StackConfigSource {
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

type IACScriptRegistry map[string]IACScriptRule

func NativeIACScriptKey(env, app, user, digest string) string {
	return ResourceNetworkID("iac-agent-script", env, app, user, digest)
}

func IACScriptRuleFingerprint(rule IACScriptRule) string {
	return ResourceNetworkID(NativeIACScriptKey(rule.Environment, rule.App, rule.User, rule.Digest), rule.Type, IACScriptRegistrationOutputs(rule.Outputs))
}

func (rules IACScriptRegistry) Admits(env, app, user, digest, binding string, names []string) bool {
	rule, ok := rules[NativeIACScriptKey(env, app, user, digest)]
	if !ok || IACScriptRuleFingerprint(rule) != binding {
		return false
	}
	for _, name := range names {
		if !slices.Contains(rule.Outputs, name) {
			return false
		}
	}
	return true
}

func ParseIACScriptRegistry(raw string) (IACScriptRegistry, error) {
	rules := IACScriptRegistry{}
	if raw == "" {
		return rules, nil
	}
	bad := errors.New("脚本登记的环境、应用、账号、类型、摘要或输出变量无效")
	if len(raw) > 1<<20 {
		return nil, bad
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	var entries []IACScriptRule
	if err := d.Decode(&entries); err != nil || entries == nil || len(entries) > 256 || d.Decode(new(any)) != io.EOF {
		return nil, bad
	}
	for _, rule := range entries {
		digest, err := hex.DecodeString(rule.Digest)
		if err != nil || len(digest) != 32 || strings.ToLower(rule.Digest) != rule.Digest || !ValidCloudComputeID(rule.Environment) || !ValidCloudComputeID(rule.App) || !IACFileUserRegex.MatchString(rule.User) || (rule.Type != "sh" && rule.Type != "shell") || !agentproto.ValidIACScriptNames(rule.Outputs) {
			return nil, bad
		}
		key := NativeIACScriptKey(rule.Environment, rule.App, rule.User, rule.Digest)
		if _, exists := rules[key]; exists {
			return nil, bad
		}
		slices.Sort(rule.Outputs)
		rules[key] = rule
	}
	return rules, nil
}

// CompileIACScriptOutputs appends the deterministic output capture epilogue to
// a shell script when output variable names are requested.
func CompileIACScriptOutputs(approved, subID string, names []string) string {
	if len(names) == 0 {
		return approved
	}
	ordered := slices.Clone(names)
	slices.Sort(ordered)
	ordered = slices.Compact(ordered)
	var script strings.Builder
	script.WriteString(approved)
	script.WriteString("\n\ncase $? in 0) ;; *) exit ;; esac\n(\nset --")
	for _, name := range ordered {
		script.WriteString(` "${` + name + `?output is unset}"`)
	}
	marker := ScriptOutputMarker + subID
	script.WriteString("\nexport LC_ALL=C\ncommand printf '\\n%s\\n' '" + marker + " begin' || exit $?\n")
	for _, name := range ordered {
		script.WriteString("command printf '%s %s\\n%s\\n' '" + name + "' \"${#1}\" \"$1\" || exit $?\nshift\n")
	}
	script.WriteString("command printf '%s\\n' '" + marker + " end'\n)\n")
	return script.String()
}

// ParseIACScriptOutputs extracts framed output variables from script stdout.
func ParseIACScriptOutputs(stdout, subID string, names []string) (string, map[string]string) {
	marker := ScriptOutputMarker + subID
	begin := marker + " begin\n"
	log, frame, found := strings.Cut(stdout, "\n"+begin)
	if strings.HasPrefix(stdout, begin) {
		log, frame, found = "", stdout[len(begin):], true
	}
	if !found {
		return stdout, nil
	}
	ordered := slices.Clone(names)
	slices.Sort(ordered)
	ordered = slices.Compact(ordered)
	values := make(map[string]string, len(ordered))
	for _, name := range ordered {
		header, rest, terminated := strings.Cut(frame, "\n")
		lengthText, matched := strings.CutPrefix(header, name+" ")
		length, err := strconv.Atoi(lengthText)
		if !terminated || !matched || err != nil || length < 0 || length >= len(rest) ||
			strconv.Itoa(length) != lengthText || rest[length] != '\n' {
			return log, nil
		}
		value := rest[:length]
		if !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return log, nil
		}
		values[name], frame = value, rest[length+1:]
	}
	if strings.TrimSuffix(frame, "\n") != marker+" end" {
		return log, nil
	}
	return log, values
}
