package agentproto

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	ScriptRegistryVersion = "1"
	ScriptRegistryHeader  = "X-HiOPS-Script-Registry"
	ScriptRegistryPath    = OperationPrefix + "scripts"
	ScriptRegistryAckPath = OperationPrefix + "scripts/ack"
	MaxSignedScripts      = 512
)

var scriptParamNamePattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,63}$`)

// SignedScriptEntry describes one platform-approved script cached on a Go Agent node.
type SignedScriptEntry struct {
	ScriptID    string            `json:"scriptId"`
	ScriptName  string            `json:"scriptName"`
	Application string            `json:"application"`
	Environment string            `json:"environment,omitempty"`
	ExecuteUser string            `json:"executeUser,omitempty"`
	ScriptType  string            `json:"scriptType"`
	Digest      string            `json:"sha256"`
	Content     string            `json:"content"`
	Parameters  map[string]string `json:"parameters,omitempty"`
	Outputs     []string          `json:"outputs,omitempty"`
}

// SignedScriptRegistry is the signed bundle of approved scripts distributed to a Go Agent.
type SignedScriptRegistry struct {
	Version   string              `json:"version"`
	NodeID    string              `json:"nodeId"`
	ProjectID string              `json:"projectId"`
	Revision  int64               `json:"revision"`
	IssuedAt  time.Time           `json:"issuedAt"`
	Scripts   []SignedScriptEntry `json:"scripts"`
	Signature string              `json:"signature"`
}

// ScriptRegistryAck is sent by a Go Agent after verifying and persisting the signed cache.
type ScriptRegistryAck struct {
	Revision int64    `json:"revision"`
	Digests  []string `json:"digests"`
}

// TokenHashHex returns the lowercase SHA-256 hex digest matching nodes.token_hash.
func TokenHashHex(rawToken string) string {
	sum := sha256.Sum256([]byte(rawToken))
	return hex.EncodeToString(sum[:])
}

// ScriptContentDigest computes the lowercase SHA-256 hex digest of script content.
func ScriptContentDigest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// ScriptRegistrySigningKey derives a per-node HMAC-SHA256 signing key from the node's token hash.
func ScriptRegistrySigningKey(tokenHashHex string) []byte {
	mac := hmac.New(sha256.New, []byte("hiops-script-registry-v1"))
	_, _ = mac.Write([]byte(strings.ToLower(strings.TrimSpace(tokenHashHex))))
	return mac.Sum(nil)
}

// CanonicalScriptType normalizes shell/python aliases.
func CanonicalScriptType(scriptType string) string {
	switch strings.ToLower(strings.TrimSpace(scriptType)) {
	case "shell", "sh":
		return "shell"
	case "python", "python3":
		return "python"
	default:
		return strings.ToLower(strings.TrimSpace(scriptType))
	}
}

// ValidScriptParamName checks parameter identifier safety.
func ValidScriptParamName(name string) bool {
	return scriptParamNamePattern.MatchString(name)
}

// SignScriptRegistry normalizes entries, computes content digests, and signs the bundle.
func SignScriptRegistry(reg *SignedScriptRegistry, tokenHashHex string) error {
	if reg == nil {
		return errors.New("脚本登记包为空")
	}
	if strings.TrimSpace(tokenHashHex) == "" {
		return errors.New("节点密钥哈希为空")
	}
	if reg.Version == "" {
		reg.Version = ScriptRegistryVersion
	}
	if reg.Version != ScriptRegistryVersion {
		return errors.New("脚本登记包版本无效")
	}
	if strings.TrimSpace(reg.NodeID) == "" {
		return errors.New("脚本登记包缺少节点编号")
	}
	if len(reg.Scripts) > MaxSignedScripts {
		return errors.New("脚本登记数量超出上限")
	}
	if reg.IssuedAt.IsZero() {
		reg.IssuedAt = time.Now().UTC()
	} else {
		reg.IssuedAt = reg.IssuedAt.UTC().Truncate(time.Second)
	}
	normalized := make([]SignedScriptEntry, len(reg.Scripts))
	copy(normalized, reg.Scripts)
	for i := range normalized {
		entry := &normalized[i]
		entry.ScriptType = CanonicalScriptType(entry.ScriptType)
		if entry.ScriptType != "shell" && entry.ScriptType != "python" {
			return errors.New("脚本登记包含不支持的脚本类型")
		}
		computed := ScriptContentDigest(entry.Content)
		if entry.Digest == "" {
			entry.Digest = computed
		} else if !strings.EqualFold(entry.Digest, computed) {
			return errors.New("脚本摘要与内容不一致")
		} else {
			entry.Digest = computed
		}
		if err := validateSignedEntryParams(entry.Parameters); err != nil {
			return err
		}
	}
	slices.SortFunc(normalized, func(a, b SignedScriptEntry) int {
		if c := strings.Compare(a.ScriptID, b.ScriptID); c != 0 {
			return c
		}
		if c := strings.Compare(a.Digest, b.Digest); c != 0 {
			return c
		}
		return strings.Compare(a.ExecuteUser, b.ExecuteUser)
	})
	reg.Scripts = normalized
	payload, err := canonicalScriptRegistryPayload(*reg)
	if err != nil {
		return err
	}
	mac := hmac.New(sha256.New, ScriptRegistrySigningKey(tokenHashHex))
	_, _ = mac.Write(payload)
	reg.Signature = hex.EncodeToString(mac.Sum(nil))
	return nil
}

// VerifyScriptRegistry verifies the HMAC-SHA256 signature and every script digest in the bundle.
func VerifyScriptRegistry(reg *SignedScriptRegistry, expectedNodeID, tokenHashHex string) error {
	if reg == nil {
		return errors.New("节点脚本登记缓存为空")
	}
	if reg.Version != ScriptRegistryVersion {
		return errors.New("节点脚本登记缓存版本无效")
	}
	if strings.TrimSpace(expectedNodeID) != "" && reg.NodeID != expectedNodeID {
		return errors.New("节点脚本登记缓存与当前节点编号不符")
	}
	if strings.TrimSpace(reg.Signature) == "" {
		return errors.New("节点脚本登记缓存缺少平台签名")
	}
	if strings.TrimSpace(tokenHashHex) == "" {
		return errors.New("节点密钥哈希缺失，无法校验签名")
	}
	if len(reg.Scripts) > MaxSignedScripts {
		return errors.New("节点脚本登记缓存条目数量超出上限")
	}
	gotSig, err := hex.DecodeString(reg.Signature)
	if err != nil || len(gotSig) != sha256.Size {
		return errors.New("节点脚本登记缓存签名格式无效")
	}
	payload, err := canonicalScriptRegistryPayload(*reg)
	if err != nil {
		return errors.New("节点脚本登记缓存序列化失败")
	}
	mac := hmac.New(sha256.New, ScriptRegistrySigningKey(tokenHashHex))
	_, _ = mac.Write(payload)
	expectedSig := mac.Sum(nil)
	if !hmac.Equal(gotSig, expectedSig) {
		return errors.New("节点脚本登记缓存签名校验失败")
	}
	for _, entry := range reg.Scripts {
		st := CanonicalScriptType(entry.ScriptType)
		if st != "shell" && st != "python" {
			return errors.New("节点脚本登记缓存包含不支持的脚本类型")
		}
		computed := ScriptContentDigest(entry.Content)
		if entry.Digest == "" || entry.Digest != computed {
			return errors.New("节点脚本内容与已批准摘要不符")
		}
		if err := validateSignedEntryParams(entry.Parameters); err != nil {
			return err
		}
	}
	return nil
}

func validateSignedEntryParams(params map[string]string) error {
	if len(params) > 64 {
		return errors.New("脚本参数规则数量超出上限")
	}
	for k, expr := range params {
		if !ValidScriptParamName(k) || len(expr) == 0 || len(expr) > 256 {
			return errors.New("脚本参数名或正则规则无效")
		}
		if _, err := regexp.Compile("^(?:" + expr + ")$"); err != nil {
			return errors.New("脚本参数正则表达式无效")
		}
	}
	return nil
}

func canonicalScriptRegistryPayload(reg SignedScriptRegistry) ([]byte, error) {
	reg.Signature = ""
	reg.IssuedAt = reg.IssuedAt.UTC().Truncate(time.Second)
	if reg.Scripts == nil {
		reg.Scripts = []SignedScriptEntry{}
	}
	return json.Marshal(reg)
}
