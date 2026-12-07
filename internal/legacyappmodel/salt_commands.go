package legacyappmodel

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

type saltCommandKey struct {
	project, app, user string
	digest             [32]byte
}

type saltCommandRegistration struct {
	Project     string                       `json:"project"`
	AppID       string                       `json:"appId"`
	ExecUser    string                       `json:"execUser"`
	Content     string                       `json:"content"`
	SHA256      string                       `json:"sha256"`
	Outputs     []string                     `json:"outputs,omitempty"`
	Package     *saltPackageRegistration     `json:"package,omitempty"`
	StackConfig *saltStackConfigRegistration `json:"stackConfig,omitempty"`
}

func parseSaltCommandRegistry(raw string) (map[saltCommandKey]saltCommandRegistration, error) {
	out := map[saltCommandKey]saltCommandRegistration{}
	if raw == "" {
		return out, nil
	}
	failure := errors.New("Salt 命令登记必须含环境、应用、执行用户及完整内容的 SHA-256")
	if len(raw) > 1<<20 {
		return nil, failure
	}
	reader := json.NewDecoder(strings.NewReader(raw))
	reader.DisallowUnknownFields()
	var entries []saltCommandRegistration
	if err := reader.Decode(&entries); err != nil || entries == nil || len(entries) > 256 || reader.Decode(new(any)) != io.EOF {
		return nil, failure
	}
	for _, entry := range entries {
		digest := sha256.Sum256([]byte(entry.Content))
		if !validCloudComputeID(entry.Project) || !validCloudComputeID(entry.AppID) || !saltVariable.MatchString(entry.ExecUser) ||
			len(entry.ExecUser) > 32 || strings.TrimSpace(entry.Content) == "" || len(entry.Content) > 128<<10 ||
			strings.ContainsRune(entry.Content, 0) || hex.EncodeToString(digest[:]) != entry.SHA256 {
			return nil, failure
		}
		key := saltCommandKey{entry.Project, entry.AppID, entry.ExecUser, digest}
		if _, exists := out[key]; exists {
			return nil, failure
		}
		if !validIACScriptOutputNames(entry.Outputs) {
			return nil, errors.New("Salt 脚本的非敏感输出变量登记无效或重复")
		}
		if entry.Package != nil && !entry.Package.valid() {
			return nil, errors.New("Salt 部署包登记的文件、范围或 SHA-256 无效")
		}
		if entry.StackConfig != nil && !entry.StackConfig.valid() {
			return nil, errors.New("堆栈配置分发登记的配置、路径或 SHA-256 无效")
		}
		out[key] = entry
	}
	return out, nil
}

func (c *CloudRuntime) approvedSaltCommand(r *http.Request, user, submitted string) (string, error) {
	row, err := c.registeredSaltCommand(r, user, submitted)
	return row.Content, err
}

func (c *CloudRuntime) registeredSaltCommand(r *http.Request, user, submitted string) (saltCommandRegistration, error) {
	key := saltCommandKey{r.PathValue("project"), appID(r), user, sha256.Sum256([]byte(submitted))}
	if registered, ok := c.saltCommands[key]; ok {
		return registered, nil
	}
	return saltCommandRegistration{}, modelError("当前环境未登记这条完整命令或脚本")
}

type saltPackageRegistration struct {
	DirectURL string `json:"directURL,omitempty"`
	Reference string `json:"reference"`
	Path      string `json:"path"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Target    string `json:"target"`
	SHA256    string `json:"sha256"`
}

func (p saltPackageRegistration) valid() bool {
	if p.DirectURL != "" {
		if !validIACDirectSource(p.DirectURL) {
			return false
		}
		// A direct-only registration needs no local cache input or upload alias.
		// Keep the shared filename, execution target and digest validation below.
		if p.Path == "" {
			p.Path = p.Name
		}
		if p.Reference == "" {
			p.Reference = p.Name
		}
	}

	digest, err := hex.DecodeString(p.SHA256)
	return strings.TrimSpace(p.Reference) != "" && len(p.Reference) <= 255 &&
		fs.ValidPath(p.Path) && p.Path != "." && !strings.ContainsAny(p.Path, "\r\n\x00") &&
		validCloudComputeID(p.Name) && p.Name != "." && p.Name != ".." && validCloudComputeID(p.Type) &&
		path.IsAbs(p.Target) && p.Target != "/" && path.Clean(p.Target) == p.Target && !strings.ContainsAny(p.Target, "\r\n\x00") &&
		err == nil && len(digest) == sha256.Size && p.SHA256 == strings.ToLower(p.SHA256)
}
