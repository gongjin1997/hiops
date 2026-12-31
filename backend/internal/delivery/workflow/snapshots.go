package workflow

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/delivery/site"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// ParamSnapshot represents a frozen encrypted snapshot of site parameter values
// bound to a delivery project execution (B05).
type ParamSnapshot struct {
	ID           string
	Digest       string
	sourceDigest string            // Shared saved inputs for admission, before version-specific defaults.
	Plain        map[string]string `json:"-"`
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

// 只调测、不下发的目标沿用工程快照。实际下发过的目标各自保留部署时的参数。
func (it PlanItem) snapshotID(p Project) string {
	return cmp.Or(it.ParamSnapshotID, p.ParamSnapshotID)
}

func snapshotIDs(p Project, items []PlanItem) pq.StringArray {
	ids := map[string]bool{p.ParamSnapshotID: true}
	for _, it := range items {
		ids[it.snapshotID(p)] = true
	}
	return slices.Sorted(maps.Keys(ids))
}

// 重试只读取本次要重试的参数。调测一次锁住所有相关快照，逐份验证，不合并明文。
func (s *Service) readFrozenParamsTx(ctx context.Context, tx *sql.Tx, proj Project, items []PlanItem) (map[string]string, error) {
	ids := snapshotIDs(proj, items)
	var current map[string]string
	read := 0
	err := store.EachRow(ctx, tx, func(row *sql.Rows) error {
		var id, enc, digest string
		if err := row.Scan(&id, &enc, &digest); err != nil {
			return err
		}
		plain, err := site.OpenSnapshotValues(s.CredentialKey, id, enc, digest)
		if err != nil {
			return err
		}
		if id == proj.ParamSnapshotID {
			current = plain
		}
		read++
		return nil
	}, `SELECT id,values_enc,digest FROM delivery_v2_param_snapshots
 WHERE project_id=$1 AND id=ANY($2) ORDER BY id FOR SHARE`, proj.ID, ids)
	if err != nil {
		return nil, paramsUnavailableError(err)
	}
	if read != len(ids) || current == nil {
		return nil, paramsUnavailableError(sql.ErrNoRows)
	}
	return current, nil
}

// A label alone cannot identify a version's defaults or its masking rules.
func projectParameterVersions(proj Project, items []PlanItem) ([]string, error) {
	ids := map[string]bool{proj.TargetVersionID: true}
	for _, it := range items {
		if it.ToVersionID == "" && it.ToVersion != "" && it.Action != ActionSkip {
			return nil, paramsUnavailableError(errors.New("计划项缺少目标版本编号"))
		}
		ids[it.ToVersionID] = true
	}
	delete(ids, "")
	return slices.Sorted(maps.Keys(ids)), nil
}

func (s *Service) createParamSnapshotTx(ctx context.Context, tx *sql.Tx, proj Project, items []PlanItem) (ParamSnapshot, error) {
	if s.SiteService == nil {
		return ParamSnapshot{}, paramsUnavailableError(errors.New("未挂载现场参数服务"))
	}
	ids, err := projectParameterVersions(proj, items)
	if err != nil {
		return ParamSnapshot{}, err
	}
	targets := map[site.ParameterTarget]bool{}
	for _, it := range items {
		if it.Action != ActionSkip {
			targets[site.ParameterTarget{VersionID: it.ToVersionID, ServiceName: it.ServiceName, TargetKind: it.TargetKind}] = true
		}
	}
	frozen, err := s.SiteService.FreezeParametersTx(ctx, tx, proj.EnvID, proj.Product, ids, targets)
	if err != nil {
		return ParamSnapshot{}, paramsUnavailableError(err)
	}
	snapID := store.UID()
	now := time.Now().UTC()
	valuesEnc, digest, err := site.SealSnapshotValues(s.CredentialKey, snapID, frozen.Plain)
	if err != nil {
		return ParamSnapshot{}, paramsUnavailableError(err)
	}
	redJSON, err := json.Marshal(frozen.Entries)
	if err != nil {
		return ParamSnapshot{}, paramsUnavailableError(err)
	}
	if err := writePlanRows(ctx, tx, 1, `INSERT INTO delivery_v2_param_snapshots(
 id, project_id, created_at, digest, values_enc, redacted_json
) VALUES($1,$2,$3,$4,$5,$6)`,
		snapID, proj.ID, now, digest, valuesEnc, redJSON,
	); err != nil {
		return ParamSnapshot{}, paramsUnavailableError(err)
	}
	return ParamSnapshot{
		ID:           snapID,
		Digest:       digest,
		sourceDigest: frozen.SourceDigest,
		Plain:        frozen.Plain,
	}, nil
}

func missingExecutionSnapshot(proj Project, items []PlanItem) bool {
	return strings.TrimSpace(proj.ParamSnapshotID) == "" && (proj.PlanFrozen || proj.ExecutionRunID != "" || proj.VerifyRunID != "" ||
		slices.ContainsFunc(items, func(it PlanItem) bool { return it.ExecutionID != "" || it.ExecutionStepID != "" }))
}

// Only the bound snapshot can describe the parameters used for execution.
// An unexecuted plan (for example, all skipped) has no parameters to report.
func snapshotParamsTx(ctx context.Context, tx *sql.Tx, proj Project, items []PlanItem, lock bool) ([]site.RedactedParamEntry, error) {
	if proj.ParamSnapshotID == "" {
		if proj.Scenario == ScenarioRollback {
			return nil, reportEvidenceError()
		}
		if missingExecutionSnapshot(proj, items) {
			return nil, paramsUnavailableError(sql.ErrNoRows)
		}
		return []site.RedactedParamEntry{}, nil
	}
	ids := snapshotIDs(proj, items)
	// 同一份快照可能还包含其他目标的参数。部分重试后只显示本批仍在使用的版本和服务。
	type scope struct{ snapshot, version, service, kind string }
	active := map[scope]bool{}
	if len(ids) > 1 {
		for _, it := range items {
			if it.Action == ActionSkip {
				continue
			}
			id := it.snapshotID(proj)
			for _, v := range []string{"", it.ToVersionID} {
				active[scope{id, v, "", ""}] = true
				active[scope{id, v, it.ServiceName, ""}] = true
				active[scope{id, v, it.ServiceName, it.TargetKind}] = true
			}
		}
	}
	query := `SELECT id,redacted_json FROM delivery_v2_param_snapshots
 WHERE project_id=$1 AND id=ANY($2) AND btrim(digest)<>'' ORDER BY created_at,id`
	if lock {
		query += " FOR SHARE"
	}
	params := []site.RedactedParamEntry{}
	read := 0
	err := store.EachRow(ctx, tx, func(row *sql.Rows) error {
		var id string
		var raw []byte
		if err := row.Scan(&id, &raw); err != nil {
			return err
		}
		var entries []site.RedactedParamEntry
		if err := json.Unmarshal(raw, &entries); err != nil || entries == nil {
			return sql.ErrNoRows
		}
		read++
		for _, e := range entries {
			if len(ids) > 1 && !active[scope{id, e.VersionID, e.ServiceName, e.TargetKind}] {
				continue
			}
			e.SnapshotID = id
			params = append(params, e)
		}
		return nil
	}, query, proj.ID, ids)
	if err != nil || read != len(ids) {
		if proj.Scenario == ScenarioRollback {
			return nil, reportEvidenceError()
		}
		if err == nil {
			err = sql.ErrNoRows
		}
		return nil, paramsUnavailableError(err)
	}
	versions, err := projectParameterVersions(proj, items)
	if err != nil {
		return nil, err
	}
	if err := site.MaskSnapshotParamsTx(ctx, tx, proj.Product, versions, params); err != nil {
		return nil, paramsUnavailableError(err)
	}
	return params, nil
}
