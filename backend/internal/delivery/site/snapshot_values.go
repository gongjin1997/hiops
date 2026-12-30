package site

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
)

// 参数的作用域和值都允许包含业务文本。使用快照自身的 JSON，
// 不再拼接等号和换行符，也不用在封存和读取时再次对键排序。
func parameterDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func computeParamDigest(values map[string]string) string {
	raw, _ := json.Marshal(values)
	return parameterDigest(raw)
}

// SnapshotSecretOwner identifies the snapshot for storage, reads and key rotation.
func SnapshotSecretOwner(id string) string { return "delivery_param_snapshot:" + id }

// SealSnapshotValues stores the exact effective values, including version
// defaults. An empty parameter set still has a sealed object and a digest.
func SealSnapshotValues(credKey, id string, plain map[string]string) (string, string, error) {
	if strings.TrimSpace(credKey) == "" || id == "" {
		return "", "", errors.New("缺少参数快照编号或凭据密钥")
	}
	if plain == nil {
		plain = map[string]string{}
	}
	raw, err := json.Marshal(plain)
	if err != nil {
		return "", "", err
	}
	sealed, err := sealParameter(credKey, SnapshotSecretOwner(id), string(raw))
	if err != nil {
		return "", "", errors.New("无法加密参数快照")
	}
	return sealed, parameterDigest(raw), nil
}

// OpenSnapshotValues is shared by dispatch, retries, checks and previews.
// Do not use an empty, unsealed or unrelated payload as execution input.
func OpenSnapshotValues(credKey, id, encoded, digest string) (map[string]string, error) {
	if id == "" || digest == "" {
		return nil, errors.New("参数快照信息不完整")
	}
	raw, err := openParameter(credKey, SnapshotSecretOwner(id), encoded)
	if err != nil {
		return nil, errors.New("无法解密参数快照")
	}
	var values map[string]string
	payload := []byte(raw)
	if parameterDigest(payload) != digest || json.Unmarshal(payload, &values) != nil || values == nil {
		return nil, errors.New("参数快照内容无效或与摘要不符")
	}
	return values, nil
}

// FrozenParameters separates the site's shared input from the effective
// values actually used by a particular set of versions. Plain is sealed
// before persistence. Only Entries belongs in reports.
type FrozenParameters struct {
	Plain        map[string]string `json:"-"`
	Entries      []RedactedParamEntry
	SourceDigest string
}

// ParameterTarget 以计划中的版本、服务和实际部署方式为准，重试不再查当前绑定。
type ParameterTarget struct{ VersionID, ServiceName, TargetKind string }

// Encode version IDs so separators cannot create key aliases.
func versionPrefix(id string) string {
	if id == "" {
		return ""
	}
	return "version|" + base64.RawURLEncoding.EncodeToString([]byte(id)) + "|"
}

func (p RedactedParamEntry) SnapshotKey() string {
	return versionPrefix(p.VersionID) + targetPrefix(p.TargetKind) + paramLookupKey(p.Scope, p.ServiceName, p.Key)
}

func targetPrefix(kind string) string {
	if kind == "" {
		return ""
	}
	return "target|" + kind + "|"
}

// ParamsForService selects the exact frozen version. Within a scope the
// frozen default replaces a blank site value. Service values take priority.
func ParamsForService(plain map[string]string, versionID, service, kind string) map[string]string {
	out := make(map[string]string)
	versionKey := versionPrefix(versionID)
	apply := func(prefix string) {
		for key, value := range plain {
			if name, ok := strings.CutPrefix(key, prefix); ok {
				out[name] = value
			}
		}
	}
	scope := func(prefix string) {
		apply(prefix)
		if versionKey != "" {
			apply(versionKey + prefix)
		}
	}
	scope("environment||")
	if name := strings.TrimSpace(service); name != "" {
		prefix := "service|" + name + "|"
		scope(prefix)
		if kind != "" {
			apply(versionKey + targetPrefix(kind) + prefix)
		}
	}
	return out
}

// Resolve new runs and previews from the same site values and version
// defaults. Never consult current defaults when opening a previous run.
func (s *Service) FreezeParametersTx(ctx context.Context, tx *sql.Tx, envID, product string, ids []string, targets map[ParameterTarget]bool) (FrozenParameters, error) {
	entries := []RedactedParamEntry{}
	plain, err := s.loadPlainParamMapTx(ctx, tx, envID, product, &entries)
	if err != nil {
		return FrozenParameters{}, err
	}
	frozen := FrozenParameters{Plain: plain, Entries: entries, SourceDigest: computeParamDigest(plain)}
	if err := frozen.applyDefinitions(ctx, tx, product, ids, targets); err != nil {
		return FrozenParameters{}, err
	}
	return frozen, nil
}
