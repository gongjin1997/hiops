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

	"hiops/internal/execution"
)

// 参数的作用域和值都允许包含业务文本。使用快照自身的 JSON，
// 不再拼接等号和换行符，也不用在封存和读取时再次对键排序。
func parameterDigest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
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
	local        []ParamValueView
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
	var selected serviceScope
	if targets != nil {
		selected = serviceScope{}
		for t, active := range targets {
			if active {
				selected[t.ServiceName] = true
			}
		}
	}
	frozen, err := s.parameterInputsTx(ctx, tx, envID, product, selected, true)
	if err != nil {
		return FrozenParameters{}, err
	}
	if err := frozen.applyDefinitions(ctx, tx, product, ids, targets); err != nil {
		return FrozenParameters{}, err
	}
	return frozen, nil
}

// ParameterSource identifies the service whose parameters are frozen for the step.
// Verification can also run on a plan that has never deployed.
type ParameterSource struct {
	Product, VersionID, Version, ServiceName, SnapshotID string
	VerifyProjectID                                      string
}

// StepParameters also covers preparation scripts: they have a different step
// ID from the terminal action, but share the same run and planned target.
func (s *Service) StepParameters(ctx context.Context, req execution.DispatchRequest, src ParameterSource) (map[string]string, error) {
	if req.EnvID == "" || req.RunID == "" || req.TargetKey == "" || src.Product == "" || src.ServiceName == "" || src.VersionID == "" || src.Version == "" || src.SnapshotID == "" {
		return nil, errors.New("缺少交付计划项或参数快照信息")
	}
	var enc, digest string
	err := s.DB.QueryRowContext(ctx, `SELECT s.values_enc, s.digest
 FROM delivery_v2_param_snapshots s
 JOIN delivery_v2_projects p ON p.id=s.project_id
 JOIN delivery_v2_plan_items i ON i.project_id=p.id AND i.environment_id=p.environment_id
 WHERE p.environment_id=$1 AND s.id=$2 AND p.product=$3 AND i.service_name=$4
 AND i.target_kind=$5 AND i.target_key=$6 AND i.to_version_id=$7 AND i.to_version=$8
 AND (($9='' AND p.execution_run_id=$10 AND i.execution_id=$10 AND i.param_snapshot_id=s.id AND p.param_snapshot_id=s.id)
   OR ($9<>'' AND p.id=$9 AND p.verify_run_id=$10 AND coalesce(i.param_snapshot_id,p.param_snapshot_id)=s.id))`,
		req.EnvID, src.SnapshotID, src.Product, src.ServiceName, req.TargetKind, req.TargetKey, src.VersionID, src.Version, src.VerifyProjectID, req.RunID).Scan(&enc, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errors.New("参数快照与本次执行的交付计划不一致，请重新核对计划")
	}
	if err != nil {
		return nil, err
	}
	plain, err := OpenSnapshotValues(s.CredentialKey, src.SnapshotID, enc, digest)
	if err != nil {
		return nil, err
	}
	return ParamsForService(plain, src.VersionID, src.ServiceName, req.TargetKind), nil
}
