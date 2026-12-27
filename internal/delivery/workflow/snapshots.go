package workflow

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

const sealedSnapshotPrefix = "sealed:"

// ParamSnapshot represents a frozen encrypted snapshot of site parameter values
// bound to a delivery project execution (B05).
type ParamSnapshot struct {
	ID           string
	Digest       string
	sourceDigest string            // Shared saved inputs for admission, before version-specific defaults.
	Plain        map[string]string `json:"-"`
	Redacted     []RedactedParamEntry
}

func (s *Service) effectiveCredentialKey() string {
	if strings.TrimSpace(s.CredentialKey) != "" {
		return strings.TrimSpace(s.CredentialKey)
	}
	if s.SiteService != nil && strings.TrimSpace(s.SiteService.CredentialKey) != "" {
		return strings.TrimSpace(s.SiteService.CredentialKey)
	}
	return ""
}

func paramsUnavailableError(err error) error {
	// Never echo raw storage, codec or keyring errors into a gate response.
	msg := "无法加载执行参数或处理参数快照，请检查参数配置和凭据密钥"
	if errors.Is(err, sql.ErrNoRows) {
		msg = "找不到本次执行的参数快照"
	}
	return &GateError{
		Status:  http.StatusUnprocessableEntity,
		Message: msg,
		Violations: []httpx.GateViolation{{
			Gate:    "params",
			Code:    "params_unavailable",
			Message: msg,
		}},
	}
}

// The same decrypted values are used to validate the frozen snapshot and
// to re-render any container plans. Only the snapshot ID enters the run.
func (s *Service) readFrozenParamsTx(ctx context.Context, tx *sql.Tx, proj Project) (map[string]string, error) {
	var enc string
	if err := tx.QueryRowContext(ctx, `SELECT values_enc FROM delivery_v2_param_snapshots WHERE id=$1 AND project_id=$2 FOR SHARE`,
		proj.ParamSnapshotID, proj.ID).Scan(&enc); err != nil {
		return nil, paramsUnavailableError(err)
	}
	if enc == "" {
		return nil, paramsUnavailableError(sql.ErrNoRows)
	}
	plain, err := openSnapshotValues(s.effectiveCredentialKey(), proj.ParamSnapshotID, enc)
	if err != nil {
		return nil, paramsUnavailableError(err)
	}
	return plain, nil
}

func sealSnapshotValues(credKey, snapshotID string, plain map[string]string) (string, error) {
	if plain == nil {
		plain = map[string]string{}
	}
	raw, err := json.Marshal(plain)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(credKey) == "" {
		return "", errors.New("未配置凭据密钥，无法加密保存参数快照")
	}
	sealed, err := keyring.SealCredential(credKey, "delivery_param_snapshot:"+snapshotID, string(raw))
	if err != nil {
		return "", fmt.Errorf("加密参数快照失败: %w", err)
	}
	return sealedSnapshotPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

func openSnapshotValues(credKey, snapshotID, valuesEnc string) (map[string]string, error) {
	if valuesEnc == "" {
		return map[string]string{}, nil
	}
	var raw []byte
	if strings.HasPrefix(valuesEnc, sealedSnapshotPrefix) {
		if strings.TrimSpace(credKey) == "" {
			return nil, errors.New("未配置凭据密钥，无法解密参数快照")
		}
		decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(valuesEnc, sealedSnapshotPrefix))
		if err != nil {
			return nil, fmt.Errorf("参数快照密文格式无效: %w", err)
		}
		plainStr, err := keyring.OpenCredential(credKey, "delivery_param_snapshot:"+snapshotID, decoded)
		if err != nil {
			return nil, fmt.Errorf("解密参数快照失败: %w", err)
		}
		raw = []byte(plainStr)
	} else {
		raw = []byte(valuesEnc)
	}
	var out map[string]string
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("解析参数快照失败: %w", err)
	}
	if out == nil {
		out = map[string]string{}
	}
	return out, nil
}

// LoadParamSnapshotByID loads and decrypts a delivery parameter snapshot by ID.
// Used by execution adapters (sqlTool, script) at dispatch time so plaintext secrets never live in exec_steps.input_json.
func LoadParamSnapshotByID(ctx context.Context, db *sql.DB, credKey, snapshotID string) (ParamSnapshot, error) {
	snapshotID = strings.TrimSpace(snapshotID)
	if snapshotID == "" {
		return ParamSnapshot{}, errors.New("缺少参数快照编号（paramSnapshotId）")
	}
	var snap ParamSnapshot
	var valuesEnc string
	var redRaw []byte
	err := db.QueryRowContext(ctx, `SELECT id, digest, values_enc, redacted_json
FROM delivery_v2_param_snapshots WHERE id=$1`, snapshotID).Scan(
		&snap.ID, &snap.Digest, &valuesEnc, &redRaw,
	)
	if err != nil {
		return ParamSnapshot{}, fmt.Errorf("读取参数快照 %s 失败: %w", snapshotID, err)
	}
	plain, err := openSnapshotValues(credKey, snap.ID, valuesEnc)
	if err != nil {
		return ParamSnapshot{}, err
	}
	snap.Plain = plain
	_ = json.Unmarshal(redRaw, &snap.Redacted)
	if snap.Redacted == nil {
		snap.Redacted = []RedactedParamEntry{}
	}
	return snap, nil
}

func projectParameterVersions(proj Project, items []PlanItem) ([]string, []string) {
	ids, labels := map[string]bool{}, map[string]bool{}
	add := func(id, label string) {
		if id != "" {
			ids[id] = true
		} else if label != "" {
			labels[label] = true
		}
	}
	add(proj.TargetVersionID, proj.TargetVersion)
	for _, it := range items {
		add(it.ToVersionID, it.ToVersion)
	}
	return slices.Sorted(maps.Keys(ids)), slices.Sorted(maps.Keys(labels))
}

func projectDisplayParamsTx(ctx context.Context, tx *sql.Tx, proj Project, items []PlanItem, entries []site.ParamSnapshotEntry) ([]RedactedParamEntry, error) {
	ids, labels := projectParameterVersions(proj, items)
	if err := site.MaskSnapshotParamsTx(ctx, tx, proj.Product, ids, labels, entries); err != nil {
		return nil, paramsUnavailableError(err)
	}
	return displayParameters(entries)
}

func displayParameters(entries []site.ParamSnapshotEntry) ([]RedactedParamEntry, error) {
	out := make([]RedactedParamEntry, len(entries))
	for i, entry := range entries {
		if strings.TrimSpace(entry.Key) == "" {
			return nil, paramsUnavailableError(errors.New("缺少参数名"))
		}
		out[i] = RedactedParamEntry(entry)
	}
	return out, nil
}

func (s *Service) createParamSnapshotTx(ctx context.Context, tx *sql.Tx, proj Project, items []PlanItem) (ParamSnapshot, error) {
	if s.SiteService == nil {
		return ParamSnapshot{}, paramsUnavailableError(errors.New("未挂载现场参数服务"))
	}
	ids, labels := projectParameterVersions(proj, items)
	frozen, err := s.SiteService.FreezeParametersTx(ctx, tx, proj.EnvID, proj.Product, ids, labels)
	if err != nil {
		return ParamSnapshot{}, paramsUnavailableError(err)
	}
	redacted, err := displayParameters(frozen.Entries)
	if err != nil {
		return ParamSnapshot{}, err
	}
	snapID := store.UID()
	now := time.Now().UTC()
	valuesEnc, err := sealSnapshotValues(s.effectiveCredentialKey(), snapID, frozen.Plain)
	if err != nil {
		return ParamSnapshot{}, paramsUnavailableError(err)
	}
	redJSON, err := json.Marshal(redacted)
	if err != nil {
		return ParamSnapshot{}, paramsUnavailableError(err)
	}
	if err := writePlanRows(ctx, tx, 1, `INSERT INTO delivery_v2_param_snapshots(
 id, project_id, created_at, digest, values_enc, redacted_json
) VALUES($1,$2,$3,$4,$5,$6)`,
		snapID, proj.ID, now, frozen.Digest, valuesEnc, redJSON,
	); err != nil {
		return ParamSnapshot{}, paramsUnavailableError(err)
	}
	return ParamSnapshot{
		ID:           snapID,
		Digest:       frozen.Digest,
		sourceDigest: frozen.SourceDigest,
		Plain:        frozen.Plain,
		Redacted:     redacted,
	}, nil
}

func missingExecutionSnapshot(proj Project, items []PlanItem) bool {
	return strings.TrimSpace(proj.ParamSnapshotID) == "" && (proj.PlanFrozen || proj.ExecutionRunID != "" || proj.VerifyRunID != "" ||
		slices.ContainsFunc(items, func(it PlanItem) bool { return it.ExecutionID != "" || it.ExecutionStepID != "" }))
}

// Only the bound snapshot can describe the parameters used for execution.
// An unexecuted plan (for example, all skipped) has no parameters to report.
func reportParamsTx(ctx context.Context, tx *sql.Tx, proj Project, items []PlanItem) ([]RedactedParamEntry, error) {
	if proj.ParamSnapshotID == "" {
		if proj.Scenario == ScenarioRollback {
			return nil, rollbackEvidenceError()
		}
		if missingExecutionSnapshot(proj, items) {
			return nil, paramsUnavailableError(sql.ErrNoRows)
		}
		return []RedactedParamEntry{}, nil
	}
	var raw []byte
	err := tx.QueryRowContext(ctx, `SELECT redacted_json FROM delivery_v2_param_snapshots
 WHERE id=$1 AND project_id=$2 AND btrim(digest)<>'' FOR SHARE`, proj.ParamSnapshotID, proj.ID).Scan(&raw)
	var params []site.ParamSnapshotEntry
	if err == nil {
		err = json.Unmarshal(raw, &params)
	}
	if err == nil && params != nil {
		return projectDisplayParamsTx(ctx, tx, proj, items, params)
	}
	if proj.Scenario == ScenarioRollback {
		return nil, rollbackEvidenceError()
	}
	return nil, paramsUnavailableError(err)
}

// inventoryParamDigest locks the snapshot owned by this project until
// the corresponding receipt is committed. Older runs may have no snapshot.
func inventoryParamDigest(ctx context.Context, tx *sql.Tx, proj Project) (string, error) {
	if proj.ParamSnapshotID == "" {
		return "", nil
	}
	var digest string
	if err := tx.QueryRowContext(ctx, `SELECT digest FROM delivery_v2_param_snapshots
 WHERE id=$1 AND project_id=$2 AND btrim(digest)<>'' FOR SHARE`, proj.ParamSnapshotID, proj.ID).Scan(&digest); err != nil {
		return "", paramsUnavailableError(err)
	}
	return digest, nil
}
