package salt

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"io"
	"net/http"
	"strings"
	"time"
)

const SaltMinionFilesPath = MasterConfigPath + "/minionFiles"

type saltFileRuleInput struct {
	AssetID         string `json:"assetId"`
	Source          string `json:"source"`
	Destination     string `json:"destination"`
	SHA256          string `json:"sha256"`
	BindingVersion  string `json:"bindingVersion"`
	ExpectedVersion string `json:"expectedVersion"`
}

type saltFileRuleView struct {
	AssetID        string `json:"assetId"`
	Source         string `json:"source"`
	Destination    string `json:"destination"`
	SHA256         string `json:"sha256"`
	BindingVersion string `json:"bindingVersion"`
	MasterRevision int64  `json:"masterRevision"`
	RuleVersion    string `json:"ruleVersion"`
	Current        bool   `json:"current"`
}

func (s saltService) registerSaltFileRules(mux *http.ServeMux) {
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		mux.HandleFunc(method+" "+SaltMinionFilesPath, func(w http.ResponseWriter, r *http.Request) {
			v, ok := s.authorize(w, r, false)
			if !ok {
				return
			}
			if v.Role != "admin" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			result, err := s.saltFileRuleOperation(w, r, v)
			if err != nil {
				result = httpx.JSONMap{"status": "1001", "code": "201", "message": configMsg(err)}
			}
			httpx.SystemResult(w, result, nil)
		})
	}
}

func (s saltService) saltFileRuleOperation(w http.ResponseWriter, r *http.Request, v httpx.PortalViewer) (httpx.JSONMap, error) {
	ctx := r.Context()
	in := saltFileRuleInput{AssetID: r.URL.Query().Get("assetId")}
	if r.Method != http.MethodGet {
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 12<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF {
			return nil, configError("配置文件规则输入无效")
		}
	}
	if in.AssetID == "" || len(in.AssetID) > 128 || strings.TrimSpace(in.AssetID) != in.AssetID {
		return nil, configError("请指定当前应用的资产编号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var role string
	err = tx.QueryRowContext(ctx, `SELECT m.role FROM memberships m JOIN users u ON u.id=m.user_id
	WHERE m.project_id=$1 AND m.user_id=$2 AND u.account_status='active' FOR SHARE OF m,u`, v.Environment, v.ID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) || err == nil && role != "admin" {
		return nil, configError("需要当前环境管理员")
	}
	if err != nil {
		return nil, err
	}
	if r.Method != http.MethodGet {
		if err = lockSaltBinding(ctx, tx, v.App, in.AssetID, nil); err != nil {
			return nil, err
		}
	}
	host, err := readSaltHost(ctx, tx, v.App, in.AssetID, true)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, configError("当前应用未找到此 CMDB 主机")
	}
	if err != nil {
		return nil, err
	}
	grant, revision, err := currentSaltFileBinding(ctx, tx, v, host)
	if err != nil {
		return nil, err
	}
	var data any
	var changed bool
	switch r.Method {
	case http.MethodGet:
		data, err = listSaltFileRules(ctx, tx, v.App, in.AssetID, grant, revision)
	case http.MethodPut:
		if grant == "" || grant != in.BindingVersion {
			return nil, configError("Salt 归属已变更，请刷新后再试")
		}
		if !ValidSaltFileRule(in.Source, in.Destination, in.SHA256) {
			return nil, configError("需填写登记范围内的配置文件路径及 SHA-256")
		}
		data, changed, err = saveSaltFileRule(ctx, tx, v, in, grant, revision)
	case http.MethodDelete:
		if !ValidSaltFileRule(in.Source, in.Destination, strings.Repeat("0", 64)) || in.ExpectedVersion == "" ||
			in.SHA256 != "" || in.BindingVersion != "" {
			return nil, configError("删除规则需要完整路径与当前规则版本")
		}
		var result sql.Result
		result, err = tx.ExecContext(ctx, `DELETE FROM `+store.LegacyTablePrefix+`salt_file_rules
		 WHERE app_id=$1 AND asset_id=$2 AND source=$3 AND destination=$4 AND rule_version::text=$5`,
			v.App, in.AssetID, in.Source, in.Destination, in.ExpectedVersion)
		if err == nil {
			var n int64
			n, err = result.RowsAffected()
			if err == nil && n != 1 {
				return nil, configError("配置文件规则已变更，请刷新后再试")
			}
			changed = n == 1
		}
		data = httpx.JSONMap{"assetId": in.AssetID}
	default:
		return nil, configError("配置文件规则操作无效")
	}
	if err != nil {
		return nil, err
	}
	if changed {
		if err = configAudit(ctx, tx, r, v, "master.minionFiles."+r.Method, in.AssetID); err != nil {
			return nil, err
		}
	}
	return httpx.SystemOK("ok", data), tx.Commit()
}

func currentSaltFileBinding(ctx context.Context, tx *sql.Tx, v httpx.PortalViewer, h saltHost) (string, int64, error) {
	reason, err := saltHostConflict(ctx, tx, v, h)
	if err != nil || reason != "" {
		return "", 0, err
	}
	var grant, endpoint, minion string
	var id, revision int64
	err = tx.QueryRowContext(ctx, `SELECT b.grant_id::text,m.id,m.revision,m.endpoint,b.minion_id
 FROM `+store.LegacyTablePrefix+`salt_minion_bindings b JOIN `+store.LegacyTablePrefix+`master_configs m ON m.id=b.master_id
 WHERE b.app_id=$1 AND b.asset_id=$2 AND b.host_name=$3 AND b.host_ip=$4 FOR SHARE OF b,m`,
		v.App, h.id, h.name, h.ip).Scan(&grant, &id, &revision, &endpoint, &minion)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (!h.canUse(id) || !usableSaltEndpoint(endpoint) || !exactSaltMinion.MatchString(minion)) {
		return "", 0, nil
	}
	return grant, revision, err
}

const saltFileRuleFields = `asset_id,source,destination,sha256,grant_id::text,master_revision,rule_version::text`

func scanSaltFileRule(row interface{ Scan(...any) error }) (saltFileRuleView, error) {
	var r saltFileRuleView
	err := row.Scan(&r.AssetID, &r.Source, &r.Destination, &r.SHA256, &r.BindingVersion, &r.MasterRevision, &r.RuleVersion)
	return r, err
}

func listSaltFileRules(ctx context.Context, tx *sql.Tx, app, asset, grant string, revision int64) (httpx.JSONMap, error) {
	rows, err := tx.QueryContext(ctx, "SELECT "+saltFileRuleFields+
		" FROM "+store.LegacyTablePrefix+"salt_file_rules WHERE app_id=$1 AND asset_id=$2 ORDER BY source,destination", app, asset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	rules := []saltFileRuleView{}
	for rows.Next() {
		r, err := scanSaltFileRule(rows)
		if err != nil {
			return nil, err
		}
		r.Current = grant != "" && r.BindingVersion == grant && r.MasterRevision == revision && ValidSaltFileRule(r.Source, r.Destination, r.SHA256)
		rules = append(rules, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	history := []httpx.JSONMap{}
	if grant != "" {
		jobs, err := tx.QueryContext(ctx, `SELECT j.id,j.destination,j.created_at
 FROM `+store.LegacyTablePrefix+`salt_file_targets t JOIN `+store.LegacyTablePrefix+`salt_file_jobs j ON j.id=t.job
 WHERE j.app_id=$1 AND t.asset_id=$2 AND t.grant_id=$3 AND t.master_revision=$4
 ORDER BY t.updated_at DESC,t.job DESC LIMIT 20`, app, asset, grant, revision)
		if err != nil {
			return nil, err
		}
		defer jobs.Close()
		for jobs.Next() {
			var id, destination string
			var submitted time.Time
			if err := jobs.Scan(&id, &destination, &submitted); err != nil {
				return nil, err
			}
			history = append(history, httpx.JSONMap{"jid": id, "destination": destination, "submittedAt": submitted})
		}
		if err := jobs.Err(); err != nil {
			return nil, err
		}
	}
	backups := []httpx.JSONMap{}
	if grant != "" {
		versions, err := tx.QueryContext(ctx, `SELECT b.original_path,b.version_path,b.rule_version::text,b.updated_at,
 CASE WHEN b.state='copying' AND b.deadline<=clock_timestamp() THEN 'unknown' ELSE b.state END
 FROM `+store.LegacyTablePrefix+`salt_file_backups b JOIN `+store.LegacyTablePrefix+`salt_file_rules r ON r.rule_version=b.rule_version AND r.grant_id=b.grant_id
 WHERE b.app_id=$1 AND b.asset_id=$2 AND b.grant_id=$3 AND b.master_revision=$4
 ORDER BY b.updated_at DESC,b.version_path LIMIT 20`, app, asset, grant, revision)
		if err != nil {
			return nil, err
		}
		defer versions.Close()
		for versions.Next() {
			var original, path, rule, state string
			var at time.Time
			if err := versions.Scan(&original, &path, &rule, &at, &state); err != nil {
				return nil, err
			}
			backups = append(backups, httpx.JSONMap{"destination": original, "versionPath": path, "ruleVersion": rule, "checkedAt": at, "state": state})
		}
		if err := versions.Err(); err != nil {
			return nil, err
		}
	}
	return httpx.JSONMap{"list": rules, "recentJobs": history, "recentBackups": backups}, nil
}

func saveSaltFileRule(ctx context.Context, tx *sql.Tx, v httpx.PortalViewer, in saltFileRuleInput, grant string, revision int64) (saltFileRuleView, bool, error) {
	var reserved bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`salt_file_backups
 WHERE app_id=$1 AND asset_id=$2 AND version_path=$3) OR EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`basic_salt_targets
 WHERE app_id=$1 AND asset_id=$2 AND backup_path=$3)`, v.App, in.AssetID, in.Destination).Scan(&reserved)
	if err != nil {
		return saltFileRuleView{}, false, err
	}
	if reserved {
		return saltFileRuleView{}, false, configError("该目标路径已登记为文件的历史版本")
	}
	base := ` WHERE app_id=$1 AND asset_id=$2 AND source=$3 AND destination=$4`
	keys := []any{v.App, in.AssetID, in.Source, in.Destination}
	existing, err := scanSaltFileRule(tx.QueryRowContext(ctx, "SELECT "+saltFileRuleFields+" FROM "+store.LegacyTablePrefix+"salt_file_rules"+base+" FOR UPDATE", keys...))
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return existing, false, err
	}
	if err == nil && existing.SHA256 == in.SHA256 && existing.BindingVersion == grant && existing.MasterRevision == revision {
		existing.Current = true
		return existing, false, nil
	}
	if in.ExpectedVersion != existing.RuleVersion {
		return existing, false, configError("配置文件规则已变更，请刷新后再试")
	}
	query := `INSERT INTO ` + store.LegacyTablePrefix + `salt_file_rules(app_id,asset_id,source,destination,sha256,grant_id,master_revision,actor,rule_version,updated_at)
 VALUES($1,$2,$3,$4,$5,$6::uuid,$7,$8,gen_random_uuid(),clock_timestamp())`
	args := append(keys, in.SHA256, grant, revision, v.ID)
	if existing.RuleVersion != "" {
		query = `UPDATE ` + store.LegacyTablePrefix + `salt_file_rules SET sha256=$5,grant_id=$6::uuid,master_revision=$7,
 actor=$8,rule_version=gen_random_uuid(),updated_at=clock_timestamp()` + base + " AND rule_version::text=$9"
		args = append(args, in.ExpectedVersion)
	}
	updated, err := scanSaltFileRule(tx.QueryRowContext(ctx, query+" RETURNING "+saltFileRuleFields, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return updated, false, configError("配置文件规则已变更，请刷新后再试")
	}
	updated.Current = err == nil
	return updated, err == nil, err
}
