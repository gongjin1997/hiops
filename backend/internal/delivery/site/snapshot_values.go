package site

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"hiops/internal/delivery/version"
	"hiops/internal/keyring"
)

const sealedSnapshotPrefix = "sealed:"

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
	sealed, err := keyring.SealCredential(credKey, SnapshotSecretOwner(id), string(raw))
	if err != nil {
		return "", "", errors.New("无法加密参数快照")
	}
	return sealedSnapshotPrefix + base64.StdEncoding.EncodeToString(sealed), computeParamDigest(plain), nil
}

// OpenSnapshotValues is shared by dispatch, retries, checks and previews.
// Do not use an empty, unsealed or unrelated payload as execution input.
func OpenSnapshotValues(credKey, id, encoded, digest string) (map[string]string, error) {
	body, ok := strings.CutPrefix(encoded, sealedSnapshotPrefix)
	if !ok || body == "" || id == "" || digest == "" || strings.TrimSpace(credKey) == "" {
		return nil, errors.New("参数快照信息不完整")
	}
	data, err := base64.StdEncoding.DecodeString(body)
	if err != nil {
		return nil, errors.New("参数快照格式无效")
	}
	raw, err := keyring.OpenCredential(credKey, SnapshotSecretOwner(id), data)
	if err != nil {
		return nil, errors.New("无法解密参数快照")
	}
	var values map[string]string
	if json.Unmarshal([]byte(raw), &values) != nil || values == nil || computeParamDigest(values) != digest {
		return nil, errors.New("参数快照内容无效或与摘要不符")
	}
	return values, nil
}

// FrozenParameters separates the site's shared input from the effective
// values actually used by a particular set of versions. Plain is sealed
// before persistence. Only Entries belongs in reports.
type FrozenParameters struct {
	Plain        map[string]string `json:"-"`
	Entries      []ParamSnapshotEntry
	SourceDigest string
}

// A multi-version plan needs a version prefix only for defaults. Encode
// version IDs so separators cannot create key aliases.
func versionPrefix(id string) string {
	if id == "" {
		return ""
	}
	return "version|" + base64.RawURLEncoding.EncodeToString([]byte(id)) + "|"
}

func (p ParamSnapshotEntry) SnapshotKey() string {
	return versionPrefix(p.VersionID) + paramLookupKey(p.Scope, p.ServiceName, p.Key)
}

// ParamsForService selects the exact frozen version. Within a scope the
// frozen default replaces a blank site value. Service values take priority.
func ParamsForService(plain map[string]string, versionID, service string) map[string]string {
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
		scope("service|" + name + "|")
	}
	return out
}

// FreezeParametersTx is only used when a new snapshot is explicitly
// requested. Never consult current defaults when opening a previous run.
func (s *Service) FreezeParametersTx(ctx context.Context, tx *sql.Tx, envID, product string, ids, labels []string) (FrozenParameters, error) {
	plain, entries, source, err := s.LoadParamSnapshotDataTx(ctx, tx, envID, product)
	if err != nil {
		return FrozenParameters{}, err
	}
	defs, err := snapshotDefinitionsTx(ctx, tx, product, ids, labels, true)
	if err != nil {
		return FrozenParameters{}, err
	}
	if len(ids) == 1 && len(labels) == 0 {
		plain, entries = ResolveParamSnapshot(plain, entries, defs[ids[0]])
	} else {
		entries = freezeVersionDefaults(plain, entries, defs)
	}
	return FrozenParameters{Plain: plain, Entries: entries, SourceDigest: source}, nil
}

func freezeVersionDefaults(plain map[string]string, entries []ParamSnapshotEntry, defs map[string][]version.ParamDefinition) []ParamSnapshotEntry {
	ids := make([]string, 0, len(defs))
	for id := range defs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		prefix := versionPrefix(id)
		for _, d := range defs[id] {
			key := paramLookupKey(d.Scope, d.Service, d.Key)
			value, used := parameterValue(plain[key], d)
			if !used {
				continue
			}
			plain[prefix+key] = value
			entries = append(entries, ParamSnapshotEntry{
				VersionID: id, Scope: d.Scope, ServiceName: d.Service, Key: d.Key, Value: value,
			})
		}
	}
	maskSnapshotEntries(entries, defs)
	return entries
}
