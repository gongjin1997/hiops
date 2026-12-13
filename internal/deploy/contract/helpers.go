package contract

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"gopkg.in/yaml.v3"
	"hiops/internal/environment/dbconn"
	"hiops/internal/keyring"
)

const (
	MaxScriptOutputNames = 32
	RetiredStepTypeLabel = "已停用的步骤类型"
	SQLToolStepType      = "sqlTool"
)

// ValidateSQLReference is shared by legacy model validation and admission.
// Absent references keep their original encrypted/inline validation.
func ValidateSQLReference(doc Document) (bool, error) {
	raw, ok := doc["connectionRef"]
	if !ok {
		return false, nil
	}
	ref, _ := raw.(string)
	if !dbconn.ValidName(ref) {
		return true, ModelError("请选择本环境已登记的数据库连接")
	}
	for k := range doc {
		switch strings.ToLower(k) {
		case "host", "port", "username", "connectionurl", "dbname", "password", "settings", "sslrootcert", "cafile", "envid", "dsn":
			return true, ModelError("按名称选择数据库时不能另填数据库地址、账号、密码或连接参数")
		}
	}
	return true, nil
}

func ValidCloudComputeID(id string) bool {
	return len(id) <= 255 && GroupKey.MatchString(id)
}

func ResourceNetworkID(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func ObjectField(in Document, key string) Document {
	v, _ := in[key].(map[string]any)
	return v
}

func FieldAlias(doc Document, first, second string) string {
	if value := doc.String(first); value != "" {
		return value
	}
	return doc.String(second)
}

func RemoveInstallLoginFields(data Document, removed map[string]bool, keys ...string) bool {
	changed := false
	for _, key := range keys {
		value, exists := data[key]
		if !exists {
			continue
		}
		if expression, ok := value.(string); ok && removed != nil {
			for _, match := range ParameterRegex.FindAllStringSubmatch(expression, -1) {
				removed[match[1]] = true
			}
		}
		delete(data, key)
		changed = true
	}
	return changed
}

func ReadIACHosts(raw any) ([]string, error) {
	hosts, ok := raw.([]any)
	if !ok || len(hosts) == 0 || len(hosts) > 100 {
		return nil, ModelError("执行主机须为有效列表")
	}
	seen := make(map[string]bool, len(hosts))
	out := make([]string, 0, len(hosts))
	for _, item := range hosts {
		host, ok := item.(string)
		if !ok || !ValidCloudComputeID(host) || seen[host] {
			return nil, ModelError("主机名称无效或重复")
		}
		seen[host] = true
		out = append(out, host)
	}
	return out, nil
}

func ValidIACDirectSource(raw string) bool {
	if len(raw) == 0 || len(raw) > 4096 || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\r\n\\#") {
		return false
	}
	u, err := url.ParseRequestURI(raw)
	if err != nil || u.User != nil || u.Opaque != "" || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return false
	}
	return u.Path != "" && u.Path != "/"
}

func ValidIACScriptOutputNames(names []string) bool {
	if len(names) > MaxScriptOutputNames {
		return false
	}
	seen := make(map[string]bool, len(names))
	for _, name := range names {
		if len(name) > 128 || !SaltVariableRegex.MatchString(name) || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}

func IACScriptDigest(content string) string {
	v := sha256.Sum256([]byte(content))
	return hex.EncodeToString(v[:])
}

func IACScriptRegistrationOutputs(names []string) string {
	ordered := slices.Clone(names)
	slices.Sort(ordered)
	return ResourceNetworkID(ordered...)
}

func DeploymentDriver(job Document) string {
	return job.String("pluginType")
}

func WorkerTimestamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

func DefaultString(v, fallback string) string {
	if strings.TrimSpace(v) == "" {
		return fallback
	}
	return v
}

func FirstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// IsBuiltinScriptStep reports whether kind is one of the 10 built-in
// ScriptSteps (addGroup/delGroup/addUser/delUser/updateUser) or
// FileSteps (copyFile/deleteFile/sedProfile/uncompress/updatePermissions).
func IsBuiltinScriptStep(kind string) bool {
	switch kind {
	case "addGroup", "delGroup", "addUser", "delUser", "updateUser",
		"copyFile", "deleteFile", "sedProfile", "uncompress", "updatePermissions":
		return true
	}
	return false
}

func IsBuiltinScriptStepLower(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "addgroup", "delgroup", "adduser", "deluser", "updateuser",
		"copyfile", "deletefile", "sedprofile", "uncompress", "updatepermissions":
		return true
	}
	return false
}

// DecryptDeploymentSecret unwraps optional ENC(...) syntax and decrypts
// AESGCM-prefixed values using the installation configWorkKey. Plain values
// pass through unchanged.
func DecryptDeploymentSecret(raw, workKey string) (string, error) {
	v := strings.TrimSpace(raw)
	if v == "" {
		return "", nil
	}
	if strings.HasPrefix(v, "ENC(") && strings.HasSuffix(v, ")") {
		v = strings.TrimSpace(v[4 : len(v)-1])
	}
	if strings.HasPrefix(v, keyring.AESValuePrefix) || strings.HasPrefix(v, keyring.SM4ValuePrefix) {
		if strings.TrimSpace(workKey) == "" {
			return "", ModelError("配置工作密钥未配置，无法解密密文凭据")
		}
		plain, err := keyring.DecryptValue(v, []byte(workKey))
		if err != nil {
			return "", ModelError("密文凭据解密失败")
		}
		return plain, nil
	}
	return raw, nil
}

func IsModelResourceStep(kind string) bool {
	return kind == SQLToolStepType
}

func IsModelResourceStepLower(kind string) bool {
	return kind == "sqltool"
}

func ReadCommonSteps(step Document) ([]Document, error) {
	raw := step.String("yamlString")
	if len(utf16.Encode([]rune(raw))) > 20000 {
		return nil, ModelError("组合步骤 YAML 超过长度限制")
	}
	dec := yaml.NewDecoder(strings.NewReader(raw))
	var input map[string]any
	if err := dec.Decode(&input); err != nil {
		return nil, ModelError("组合步骤 YAML 格式错误")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, ModelError("组合步骤须提供单个 YAML 文档")
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return nil, ModelError("组合步骤 YAML 无法转换为步骤")
	}
	wrapped, err := DecodeDocument(encoded)
	if err != nil {
		return nil, ModelError("组合步骤 YAML 格式错误")
	}
	steps := wrapped.Objects("steps")
	if len(steps) == 0 || len(steps) > 50 {
		return nil, ModelError("组合步骤须包含 1 到 50 个子步骤")
	}
	return steps, nil
}
