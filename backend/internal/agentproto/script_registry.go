package agentproto

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// The signed directory pins the digest and exact size of each separate
	// script. Nodes verify all cached bytes before acknowledging a revision.
	ScriptRegistryVersion    = "3"
	ScriptRegistryFilePrefix = OperationPrefix + "scripts/files/"
	ScriptRegistryHeader     = "X-HiOPS-Script-Registry"
	ScriptKeyVersionHeader   = "X-HiOPS-Script-Key-Version"
	ScriptKeyPendingHeader   = "X-HiOPS-Script-Key-Pending"
	ScriptRegistryPath       = OperationPrefix + "scripts"
	ScriptRegistryAckPath    = OperationPrefix + "scripts/ack"
	ScriptRegistryKeyPath    = OperationPrefix + "scripts/key"
	ScriptSigningKeyBytes    = 32
	MaxSignedScripts         = 512
	MaxScriptParams          = 64
	MaxScriptValueBytes      = 2048
	MaxRevokedDigests        = 2048
)

const (
	scriptRegistryDomain  = "hiops-script-registry-v3\n"
	scriptKeyRotateDomain = "hiops-script-key-rotate-v2\n"
)

var (
	scriptParamNamePattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,63}$`)
)

// SignedScriptEntry describes one platform-approved script cached on a hiops-agent node.
type SignedScriptEntry struct {
	ScriptRevision int64             `json:"scriptRevision"`
	ScriptID       string            `json:"scriptId"`
	ScriptName     string            `json:"scriptName"`
	Environment    string            `json:"environment"`
	ExecuteUser    string            `json:"executeUser,omitempty"`
	ScriptType     string            `json:"scriptType"`
	Digest         string            `json:"sha256"`
	SizeBytes      int64             `json:"sizeBytes"`
	Parameters     map[string]string `json:"parameters,omitempty"`
}

// SignedScriptRegistry is the signed bundle of approved scripts distributed to a hiops-agent.
type SignedScriptRegistry struct {
	Version        string              `json:"version"`
	NodeID         string              `json:"nodeId"`
	ProjectID      string              `json:"projectId"`
	KeyVersion     int                 `json:"keyVersion"`
	Revision       int64               `json:"revision"`
	IssuedAt       time.Time           `json:"issuedAt"`
	RevokedDigests []string            `json:"revokedDigests,omitempty"`
	Scripts        []SignedScriptEntry `json:"scripts"`
	Signature      string              `json:"signature"`
}

// ScriptRegistryAck is sent by a hiops-agent after verifying and persisting the signed cache.
type ScriptRegistryAck struct {
	Revision   int64    `json:"revision"`
	KeyVersion int      `json:"keyVersion,omitempty"`
	Digests    []string `json:"digests"`
}

// ScriptSigningKeyProvision delivers a node's random 32-byte signing key once
// over the authenticated agent channel (on initial setup or after platform key rotation).
type ScriptSigningKeyProvision struct {
	NodeID           string    `json:"nodeId"`
	KeyVersion       int       `json:"keyVersion"`
	KeyHex           string    `json:"keyHex"`
	IssuedAt         time.Time `json:"issuedAt"`
	PrevKeySignature string    `json:"prevKeySignature,omitempty"`
}

// ValidSHA256 checks the canonical digest shared by the platform and Agent.
func ValidSHA256(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if (b < '0' || b > '9') && (b < 'a' || b > 'f') {
			return false
		}
	}
	return true
}

// ScriptContentDigest computes the lowercase SHA-256 hex digest of script content.
func ScriptContentDigest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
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

// IsScriptIdentifier checks the spelling without accepting a reserved name for use.
func IsScriptIdentifier(name string) bool {
	return scriptParamNamePattern.MatchString(name)
}

// ValidScriptParamName applies the node's environment rules at registration too.
func ValidScriptParamName(key string) bool {
	switch key {
	case "PATH", "IFS", "ENV", "BASH_ENV", "SHELLOPTS", "BASHOPTS", "CDPATH", "GCONV_PATH", "LC_ALL", "LANG", "LOCPATH", "NLSPATH", "TMPDIR":
		return false
	}
	return IsScriptIdentifier(key) && !strings.HasPrefix(key, "LD_") && !strings.HasPrefix(key, "PYTHON")
}

func CompileScriptParamRule(key, expr string) (*regexp.Regexp, error) {
	if !ValidScriptParamName(key) || len(expr) == 0 || len(expr) > 256 {
		return nil, errors.New("脚本参数名或正则规则无效")
	}
	rule, err := regexp.Compile("^(?:" + expr + ")$")
	if err != nil {
		return nil, errors.New("脚本参数正则表达式无效")
	}
	return rule, nil
}

func ValidScriptParamValue(value string) bool {
	return len(value) <= MaxScriptValueBytes && !strings.ContainsRune(value, 0)
}

// SignScriptKeyRotation authenticates a rotated key (keyVersion > 1) using the
// node's previously delivered signing key so an already-provisioned node will
// only accept key rotations chained from its existing platform-issued key.
func SignScriptKeyRotation(nodeID string, keyVersion int, newKey, prevKey []byte) (string, error) {
	if strings.TrimSpace(nodeID) == "" || keyVersion < 2 {
		return "", errors.New("脚本签名密钥轮换参数无效")
	}
	if len(newKey) != ScriptSigningKeyBytes || len(prevKey) != ScriptSigningKeyBytes {
		return "", errors.New("脚本签名密钥长度无效")
	}
	mac := hmac.New(sha256.New, prevKey)
	_, _ = mac.Write([]byte(scriptKeyRotateDomain))
	_, _ = mac.Write([]byte(nodeID + "\n" + strconv.Itoa(keyVersion) + "\n" + hex.EncodeToString(newKey)))
	return hex.EncodeToString(mac.Sum(nil)), nil
}

// VerifyScriptKeyProvision validates a one-time key delivery response. When the
// agent already holds a local signing key (currentVersion > 0), the provision
// MUST advance KeyVersion monotonically and carry a valid PrevKeySignature
// computed with currentKey.
func VerifyScriptKeyProvision(p *ScriptSigningKeyProvision, expectedNodeID string, currentKey []byte, currentVersion int) ([]byte, error) {
	if p == nil {
		return nil, errors.New("节点脚本签名密钥响应为空")
	}
	if strings.TrimSpace(expectedNodeID) != "" && p.NodeID != expectedNodeID {
		return nil, errors.New("节点脚本签名密钥与当前节点编号不符")
	}
	if p.KeyVersion < 1 {
		return nil, errors.New("节点脚本签名密钥版本无效")
	}
	newKey, err := hex.DecodeString(strings.TrimSpace(p.KeyHex))
	if err != nil || len(newKey) != ScriptSigningKeyBytes {
		return nil, errors.New("节点脚本签名密钥格式或长度无效")
	}
	if currentVersion > 0 {
		if p.KeyVersion <= currentVersion {
			return nil, errors.New("节点脚本签名密钥版本不能回退")
		}
		if len(currentKey) != ScriptSigningKeyBytes {
			return nil, errors.New("本地已有脚本签名密钥无效，无法校验轮换")
		}
		gotSig, err := hex.DecodeString(strings.TrimSpace(p.PrevKeySignature))
		if err != nil || len(gotSig) != sha256.Size {
			return nil, errors.New("节点脚本签名密钥轮换缺少有效的前序密钥签名")
		}
		expectedHex, err := SignScriptKeyRotation(p.NodeID, p.KeyVersion, newKey, currentKey)
		if err != nil {
			return nil, err
		}
		expectedSig, _ := hex.DecodeString(expectedHex)
		if !hmac.Equal(gotSig, expectedSig) {
			return nil, errors.New("节点脚本签名密钥轮换签名校验失败")
		}
	}
	return newKey, nil
}

// SignScriptRegistry normalizes entries, computes content digests, and signs the bundle
// using the node's random 32-byte signing key.
func SignScriptRegistry(reg *SignedScriptRegistry, signingKey []byte) error {
	if reg == nil {
		return errors.New("脚本登记包为空")
	}
	if len(signingKey) != ScriptSigningKeyBytes {
		return errors.New("节点脚本签名密钥长度无效")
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
	if reg.KeyVersion < 1 {
		return errors.New("脚本登记包缺少有效的签名密钥版本")
	}
	if len(reg.Scripts) > MaxSignedScripts {
		return errors.New("脚本登记数量超出上限")
	}
	if len(reg.RevokedDigests) > MaxRevokedDigests {
		return errors.New("已撤销脚本摘要数量超出上限")
	}
	if reg.IssuedAt.IsZero() {
		reg.IssuedAt = time.Now().UTC().Truncate(time.Second)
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
		if !ValidSHA256(entry.Digest) || entry.SizeBytes <= 0 {
			return errors.New("脚本登记需包含有效的文件摘要与字节数")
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

	revoked, err := normalizeRevokedDigests(reg.RevokedDigests)
	if err != nil {
		return err
	}
	reg.RevokedDigests = revoked

	payload, err := canonicalScriptRegistryPayload(*reg)
	if err != nil {
		return err
	}
	mac := hmac.New(sha256.New, signingKey)
	_, _ = mac.Write([]byte(scriptRegistryDomain))
	_, _ = mac.Write(payload)
	reg.Signature = hex.EncodeToString(mac.Sum(nil))
	return nil
}

// VerifyScriptRegistry verifies the directory HMAC-SHA256 signature, monotonic key version,
// revoked digests, and every script digest in the bundle using the node's random 32-byte key.
func VerifyScriptRegistry(reg *SignedScriptRegistry, expectedNodeID string, signingKey []byte, minKeyVersion int) error {
	if reg == nil {
		return errors.New("节点脚本登记缓存为空")
	}
	if reg.Version != ScriptRegistryVersion {
		return errors.New("节点脚本登记缓存版本不受支持")
	}
	if strings.TrimSpace(expectedNodeID) != "" && reg.NodeID != expectedNodeID {
		return errors.New("节点脚本登记缓存与当前节点编号不符")
	}
	if reg.KeyVersion < 1 {
		return errors.New("节点脚本登记缓存缺少签名密钥版本")
	}
	if minKeyVersion > 0 && reg.KeyVersion < minKeyVersion {
		return errors.New("节点脚本登记缓存使用了已轮换淘汰的旧密钥版本")
	}
	if strings.TrimSpace(reg.Signature) == "" {
		return errors.New("节点脚本登记缓存缺少平台签名")
	}
	if len(signingKey) != ScriptSigningKeyBytes {
		return errors.New("节点脚本签名密钥缺失或长度无效，无法校验签名")
	}
	if len(reg.Scripts) > MaxSignedScripts {
		return errors.New("节点脚本登记缓存条目数量超出上限")
	}
	if len(reg.RevokedDigests) > MaxRevokedDigests {
		return errors.New("节点脚本登记缓存已撤销摘要数量超出上限")
	}
	gotSig, err := hex.DecodeString(reg.Signature)
	if err != nil || len(gotSig) != sha256.Size {
		return errors.New("节点脚本登记缓存签名格式无效")
	}
	payload, err := canonicalScriptRegistryPayload(*reg)
	if err != nil {
		return errors.New("节点脚本登记缓存序列化失败")
	}
	mac := hmac.New(sha256.New, signingKey)
	_, _ = mac.Write([]byte(scriptRegistryDomain))
	_, _ = mac.Write(payload)
	expectedSig := mac.Sum(nil)
	if !hmac.Equal(gotSig, expectedSig) {
		return errors.New("节点脚本登记缓存签名校验失败")
	}
	revokedSet := make(map[string]bool, len(reg.RevokedDigests))
	for _, d := range reg.RevokedDigests {
		if !ValidSHA256(d) {
			return errors.New("节点脚本登记缓存包含无效的已撤销摘要")
		}
		revokedSet[d] = true
	}
	seen := make(map[string]bool, len(reg.Scripts))
	for _, entry := range reg.Scripts {
		if entry.ScriptID == "" || entry.ScriptRevision <= 0 || seen[entry.ScriptID] {
			return errors.New("节点脚本登记编号或修订号无效")
		}
		seen[entry.ScriptID] = true
		st := CanonicalScriptType(entry.ScriptType)
		if st != "shell" && st != "python" {
			return errors.New("节点脚本登记缓存包含不支持的脚本类型")
		}
		if !ValidSHA256(entry.Digest) || entry.SizeBytes <= 0 {
			return errors.New("节点脚本登记中的文件摘要或字节数无效")
		}
		if revokedSet[entry.Digest] {
			return errors.New("节点脚本登记缓存中已登记条目与已撤销摘要冲突")
		}
		if err := validateSignedEntryParams(entry.Parameters); err != nil {
			return err
		}
	}
	return nil
}

func normalizeRevokedDigests(in []string) ([]string, error) {
	if len(in) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, raw := range in {
		d := strings.ToLower(strings.TrimSpace(raw))
		if d == "" {
			continue
		}
		if !ValidSHA256(d) {
			return nil, errors.New("已撤销脚本摘要格式无效")
		}
		if !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	slices.Sort(out)
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

func validateSignedEntryParams(params map[string]string) error {
	if len(params) > MaxScriptParams {
		return errors.New("脚本参数规则数量超出上限")
	}
	for k, expr := range params {
		if _, err := CompileScriptParamRule(k, expr); err != nil {
			return err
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

// ScriptRegistryETag names a registry's content for conditional fetches (N-04):
// the same scripts, revocations, revision and key version give the same tag,
// whatever time the bundle was signed.
func ScriptRegistryETag(b *SignedScriptRegistry) string {
	if b == nil {
		return ""
	}
	c := *b
	c.IssuedAt, c.Signature = time.Time{}, ""
	raw, err := json.Marshal(c)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}
