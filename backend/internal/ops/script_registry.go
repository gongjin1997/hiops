package ops

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
	"hiops/internal/ops/scriptread"
	"hiops/internal/store"
)

// ScriptSummary is sufficient for selection and parameter mapping.
type ScriptSummary struct {
	SizeBytes      int64             `json:"sizeBytes"`
	Source         scriptread.File   `json:"-"`
	ID             string            `json:"id"`
	EnvID          string            `json:"envId"`
	Name           string            `json:"scriptName"`
	Description    string            `json:"scriptDesc"`
	Type           string            `json:"type"`
	Digest         string            `json:"sha256"`
	ExecuteUser    string            `json:"executeUser,omitempty"`
	Grade          string            `json:"grade"`
	ParamRules     map[string]string `json:"paramRules"`
	PlatformParams []string          `json:"platformParams,omitempty" label:"执行时由平台填写的参数"`
	OptionalParams []string          `json:"optionalParams,omitempty" label:"允许留空的用户参数"`
	Status         string            `json:"status"`
	StatusLabel    string            `json:"statusLabel"`
	ApprovedDigest string            `json:"approvedSha256,omitempty"`
	DigestMismatch bool              `json:"digestMismatch,omitempty"`
	Warning        string            `json:"warning,omitempty"`
	ApprovedBy     string            `json:"approvedBy,omitempty"`
	ApprovedAt     string            `json:"approvedAt,omitempty"`
	RevokedBy      string            `json:"revokedBy,omitempty"`
	RevokedAt      string            `json:"revokedAt,omitempty"`
	RevokeComment  string            `json:"revokeComment,omitempty"`
	Revision       int64             `json:"revision"`
	CreatedBy      string            `json:"createdBy,omitempty"`
	CreatedAt      string            `json:"createdAt,omitempty"`
	UpdatedBy      string            `json:"updatedBy,omitempty"`
	UpdatedAt      string            `json:"updatedAt,omitempty"`
}

// ScriptSettings holds editable registration fields.
type ScriptSettings struct {
	Name        string `json:"scriptName" label:"脚本名称" desc:"1 至 32 位中文、字母、数字或 . _ -" required:"true" minLength:"1" maxLength:"32"`
	Description string `json:"scriptDesc" label:"脚本说明" desc:"脚本用途与备注说明"`
	Type        string `json:"type" label:"脚本类型" desc:"脚本解释器类型，支持 shell 或 python" required:"true" enum:"shell,python"`

	ExecuteUser string            `json:"executeUser" label:"默认执行账号" desc:"可选的默认系统执行账号名" maxLength:"32"`
	Grade       string            `json:"grade" label:"脚本等级" desc:"脚本风险等级，留空默认为 ordinary" enum:"ordinary,danger,update"`
	ParamRules  map[string]string `json:"paramRules" label:"参数校验规则" desc:"参数名到正则表达式的校验规则映射，最多 64 项"`
}

type ScriptNodeSyncStatus struct {
	HostName   string `json:"hostName"`
	NodeID     string `json:"nodeId,omitempty"`
	Registered bool   `json:"registered"`
	Reason     string `json:"reason,omitempty"`
}

type ScriptPrecheckResult struct {
	Ready        bool                   `json:"ready"`
	ScriptID     string                 `json:"scriptId,omitempty"`
	ScriptName   string                 `json:"scriptName,omitempty"`
	ScriptStatus string                 `json:"scriptStatus"`
	Digest       string                 `json:"sha256,omitempty"`
	Reason       string                 `json:"reason,omitempty"`
	ActionHint   string                 `json:"actionHint,omitempty"`
	Nodes        []ScriptNodeSyncStatus `json:"nodes"`
	MissingNodes []string               `json:"missingNodes"`
}

func bumpScriptRegistryRevisionTx(ctx context.Context, tx *sql.Tx, envID string) (int64, error) {
	var rev int64
	err := tx.QueryRowContext(ctx, `INSERT INTO ops_script_registry_meta(environment_id,revision)
 VALUES($1,2)
 ON CONFLICT (environment_id) DO UPDATE SET revision = ops_script_registry_meta.revision + 1, updated_at = now()
 RETURNING revision`, envID).Scan(&rev)
	return rev, err
}

func currentScriptRegistryRevisionTx(ctx context.Context, tx *sql.Tx, envID string) (int64, error) {
	var rev int64
	err := tx.QueryRowContext(ctx, `SELECT revision FROM ops_script_registry_meta WHERE environment_id=$1`, envID).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return 1, nil
	}
	return rev, err
}

// Normalize validates the same script definition for product and library inputs.
func (in *ScriptSettings) Normalize() *httpx.FieldErrors {
	var fe httpx.FieldErrors
	in.Name = strings.TrimSpace(in.Name)
	if !dictName.MatchString(in.Name) {
		fe.Add("scriptName", "脚本名称无效（1-32 位中文、字母、数字或 ._ -）")
	}
	in.Type = agentproto.CanonicalScriptType(in.Type)
	if in.Type != "shell" && in.Type != "python" {
		fe.Add("type", "脚本类型仅支持 shell 或 python")
	}
	in.ExecuteUser = strings.TrimSpace(in.ExecuteUser)
	if in.ExecuteUser != "" && (!basicIdentity.MatchString(in.ExecuteUser) || len(in.ExecuteUser) > 32) {
		fe.Add("executeUser", "执行账号格式无效")
	}
	if in.Grade == "" {
		in.Grade = "ordinary"
	}
	if in.Grade != "ordinary" && in.Grade != "danger" && in.Grade != "update" {
		fe.Add("grade", "脚本等级无效")
	}
	if len(in.ParamRules) > agentproto.MaxScriptParams {
		fe.Add("paramRules", "脚本参数规则数量超出上限")
		return &fe
	}
	rules := make(map[string]string, len(in.ParamRules))
	for k, expr := range in.ParamRules {
		k = strings.TrimSpace(k)
		if _, exists := rules[k]; exists {
			fe.Add("paramRules", "脚本参数名称重复")
			break
		}
		if _, err := agentproto.CompileScriptParamRule(k, expr); err != nil {
			fe.Add("paramRules", err.Error())
			break
		}
		rules[k] = expr
	}
	in.ParamRules = rules
	return &fe
}

func (rec *ScriptSummary) scan(envID string, scan func(dest ...any) error) error {
	rec.EnvID = envID
	var rawRules []byte
	var storedDigest string
	var approvedAt, revokedAt, createdAt, updatedAt sql.NullTime
	dest := []any{
		&rec.Source.ID, &rec.Source.Scope, &rec.SizeBytes, &rec.ID, &rec.Name, &rec.Description, &rec.Type, &rec.Digest, &storedDigest,
		&rec.ExecuteUser, &rec.Grade, &rawRules, &rec.Status,
		&rec.ApprovedBy, &approvedAt, &rec.RevokedBy, &revokedAt,
		&rec.RevokeComment, &rec.Revision, &rec.CreatedBy, &createdAt, &rec.UpdatedBy, &updatedAt,
	}
	if err := scan(dest...); err != nil {
		return err
	}
	rec.Source.Digest, rec.Source.Size = rec.Digest, rec.SizeBytes
	rec.StatusLabel = scriptread.StatusLabel(rec.Status)
	storedDigest = strings.ToLower(strings.TrimSpace(storedDigest))
	if rec.Status == scriptread.Approved {
		rec.ApprovedDigest = storedDigest
	}
	if storedDigest == "" || storedDigest != rec.Digest {
		rec.DigestMismatch = true
		rec.Warning = "内容与登记时不一致"
	}
	rec.ParamRules = map[string]string{}
	if len(rawRules) > 0 {
		_ = json.Unmarshal(rawRules, &rec.ParamRules)
	}
	for name, expression := range rec.ParamRules {
		if scriptread.IsPlatformParam(name) {
			rec.PlatformParams = append(rec.PlatformParams, name)
		} else if rule, err := agentproto.CompileScriptParamRule(name, expression); err == nil && rule.MatchString("") {
			rec.OptionalParams = append(rec.OptionalParams, name)
		}
	}
	slices.Sort(rec.PlatformParams)
	slices.Sort(rec.OptionalParams)
	if approvedAt.Valid {
		rec.ApprovedAt = approvedAt.Time.UTC().Format(time.RFC3339)
	}
	if revokedAt.Valid {
		rec.RevokedAt = revokedAt.Time.UTC().Format(time.RFC3339)
	}
	if createdAt.Valid {
		rec.CreatedAt = createdAt.Time.UTC().Format(time.RFC3339)
	}
	if updatedAt.Valid {
		rec.UpdatedAt = updatedAt.Time.UTC().Format(time.RFC3339)
	}
	return nil
}

const scriptSummaryColumns = `file_id,file_scope,size_bytes,id, coalesce(script_name,''), coalesce(script_desc,''),
 coalesce(type,'shell'), CASE WHEN text_nonblank THEN file_digest ELSE '' END, coalesce(sha256,''), coalesce(execute_user,''),
 coalesce(grade,'ordinary'), coalesce(param_rules,'{}'::jsonb),
 script_status, approved_by, approved_at,
 revoked_by, revoked_at, revoke_comment, registry_revision,
 coalesce(created_by,''), created_date, coalesce(last_updated_by,''), last_updated_date`

func ListScriptsTx(ctx context.Context, tx *sql.Tx, envID, q, status string) ([]ScriptSummary, error) {
	return store.Rows(ctx, tx, func(rows *sql.Rows, rec *ScriptSummary) error {
		return rec.scan(envID, rows.Scan)
	}, `SELECT `+scriptSummaryColumns+` FROM ops_script_sources
 WHERE environment_id=$1 AND ($2='' OR strpos(lower(script_name),lower($2))>0 OR strpos(lower(script_desc),lower($2))>0)
 AND ($3='' OR script_status=$3)
 ORDER BY created_date DESC NULLS LAST, id`, envID, strings.TrimSpace(q), strings.ToLower(strings.TrimSpace(status)))
}

func GetScriptTx(ctx context.Context, tx *sql.Tx, envID, id string) (ScriptSummary, error) {
	row := tx.QueryRowContext(ctx, `SELECT `+scriptSummaryColumns+` FROM ops_script_sources WHERE environment_id=$1 AND id=$2`, envID, id)
	var rec ScriptSummary
	err := rec.scan(envID, row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return ScriptSummary{}, &httpx.ReleaseError{Status: 404, Message: "脚本不存在"}
	}
	return rec, err
}

// CreateScriptTx registers a script from a product version.
func CreateScriptTx(ctx context.Context, tx *sql.Tx, envID, actor, key string, file scriptread.File, in ScriptSettings) (ScriptSummary, error) {
	if fe := in.Normalize(); fe.Any() {
		return ScriptSummary{}, BasicInvalid(fe.Error())
	}
	return saveScriptTx(ctx, tx, envID, "", actor, key, file, OpsScriptUpdateRequest{ScriptSettings: in})
}

// The lock serializes edits with product registrations. Read the specific
// script revision after taking it: changes to other scripts don't invalidate a draft.
func lockScriptRevision(ctx context.Context, tx *sql.Tx, env, id string, revision int64) (string, error) {
	if err := store.LockScripts(ctx, tx, env, false); err != nil {
		return "", err
	}
	if id == "" {
		return "", nil
	}
	var status string
	var current int64
	err := tx.QueryRowContext(ctx, `SELECT script_status,registry_revision FROM ops_scripts WHERE environment_id=$1 AND id=$2 FOR UPDATE`, env, id).Scan(&status, &current)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", &httpx.ReleaseError{Status: 404, Message: "脚本不存在"}
	case err != nil:
		return "", err
	case current != revision:
		return "", &httpx.ReleaseError{Status: 409, Message: "脚本登记已被修改，请刷新后重新核对"}
	}
	return status, nil
}

// saveScriptTx registers normalized input on both create and update.
func saveScriptTx(ctx context.Context, tx *sql.Tx, envID, id, actor, key string, file scriptread.File, in OpsScriptUpdateRequest) (ScriptSummary, error) {
	// A metadata-only edit keeps the exact immutable source. The revision is
	// checked again under the write lock after the streaming risk check.
	if file.ID == "" {
		if id == "" {
			return ScriptSummary{}, BasicInvalid("请先上传脚本文件")
		}
		current, err := GetScriptTx(ctx, tx, envID, id)
		if err != nil {
			return ScriptSummary{}, err
		}
		if current.Revision != in.Revision || current.DigestMismatch {
			return ScriptSummary{}, &httpx.ReleaseError{Status: 409, Message: "脚本登记已变化，请刷新后重新核对"}
		}
		file = current.Source
	}
	if err := CheckBasicScriptRules(ctx, tx, envID, key, file); err != nil {
		return ScriptSummary{}, err
	}
	if _, err := lockScriptRevision(ctx, tx, envID, id, in.Revision); err != nil {
		return ScriptSummary{}, err
	}
	var duplicate bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ops_scripts WHERE environment_id=$1 AND script_name=$2 AND id<>$3)`, envID, in.Name, id).Scan(&duplicate); err != nil {
		return ScriptSummary{}, err
	}
	if duplicate {
		return ScriptSummary{}, BasicInvalid("脚本名称已存在: " + in.Name)
	}
	rev, err := bumpScriptRegistryRevisionTx(ctx, tx, envID)
	if err != nil {
		return ScriptSummary{}, err
	}

	const create = `INSERT INTO ops_scripts
 (environment_id,id,script_name,script_desc,type,file_id,sha256,execute_user,param_rules,grade,script_status,registry_revision,approved_by,approved_at,created_by,created_date,last_updated_by,last_updated_date,platform_file)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb,$10,$11,$12,$13::text,now(),$13::text,now(),$13::text,now(),$14)`
	const update = `UPDATE ops_scripts
 SET script_name=$3, script_desc=$4, type=$5,file_id=$6,platform_file=$14,sha256=$7, execute_user=$8,
     param_rules=$9::jsonb, grade=$10, script_status=$11, registry_revision=$12,
     approved_by=$13::text, approved_at=now(), revoked_by='', revoked_at=NULL, revoke_comment='',
     last_updated_by=$13::text, last_updated_date=now()
 WHERE environment_id=$1 AND id=$2`
	statement := update
	if id == "" {
		id, statement = store.UID(), create
	} else if _, err := tx.ExecContext(ctx, `UPDATE artifact_files SET retired_at=now()
      WHERE id=(SELECT file_id FROM ops_scripts WHERE environment_id=$1 AND id=$2 AND NOT platform_file) AND scope=$1 AND id<>$3
      AND NOT EXISTS(SELECT 1 FROM ops_scripts s WHERE s.environment_id=$1 AND s.id<>$2 AND s.file_id=artifact_files.id)`, envID, id, file.ID); err != nil {
		return ScriptSummary{}, err
	}
	rules, _ := json.Marshal(in.ParamRules)
	if err := store.RequireOne(tx.ExecContext(ctx, statement, envID, id, in.Name, in.Description, in.Type, file.ID, file.Digest, in.ExecuteUser, string(rules), in.Grade, scriptread.Approved, rev, actor, file.Scope == "")); err != nil {
		return ScriptSummary{}, err
	}
	return GetScriptTx(ctx, tx, envID, id)
}

func revokeScriptTx(ctx context.Context, tx *sql.Tx, envID, id, actor string, in OpsScriptRevokeRequest) (ScriptSummary, error) {
	status, err := lockScriptRevision(ctx, tx, envID, id, in.Revision)
	if err != nil {
		return ScriptSummary{}, err
	}
	if status != scriptread.Approved {
		return ScriptSummary{}, BasicInvalid("仅已登记状态的脚本可以撤销（当前状态：" + scriptread.StatusLabel(status) + "）")
	}
	rev, err := bumpScriptRegistryRevisionTx(ctx, tx, envID)
	if err != nil {
		return ScriptSummary{}, err
	}
	if err := store.RequireOne(tx.ExecContext(ctx, `UPDATE ops_scripts
 SET script_status=$3, revoked_by=$4::text, revoked_at=now(), revoke_comment=$5,
     registry_revision=$6, last_updated_by=$4::text, last_updated_date=now()
 WHERE environment_id=$1 AND id=$2`, envID, id, scriptread.Revoked, actor, strings.TrimSpace(in.Comment), rev)); err != nil {
		return ScriptSummary{}, err
	}
	return GetScriptTx(ctx, tx, envID, id)
}

// BuildSignedScriptRegistryTx builds and signs the bundle of all approved scripts
// and revoked script digests for one hiops-agent node using its per-node random signing key.
func BuildSignedScriptRegistryTx(ctx context.Context, tx *sql.Tx, envID, nodeID string, signingKey []byte, keyVersion int) (agentproto.SignedScriptRegistry, error) {
	rev, err := currentScriptRegistryRevisionTx(ctx, tx, envID)
	if err != nil {
		return agentproto.SignedScriptRegistry{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, coalesce(script_name,''), coalesce(type,'shell'),file_digest,size_bytes,text_nonblank,
 coalesce(sha256,''), coalesce(execute_user,''), coalesce(param_rules,'{}'::jsonb), coalesce(script_status,''),registry_revision
 FROM ops_script_sources
 WHERE environment_id=$1 ORDER BY id`, envID)
	if err != nil {
		return agentproto.SignedScriptRegistry{}, err
	}
	defer rows.Close()
	entries := make([]agentproto.SignedScriptEntry, 0)
	approvedDigests := map[string]bool{}
	rawRevoked := make([]string, 0)
	for rows.Next() {
		var id, name, kind, digest, storedDigest, execUser, status string
		var revision, size int64
		var nonblank bool
		var rawRules []byte
		if err := rows.Scan(&id, &name, &kind, &digest, &size, &nonblank, &storedDigest, &execUser, &rawRules, &status, &revision); err != nil {
			return agentproto.SignedScriptRegistry{}, err
		}
		if status == scriptread.Revoked {
			d := strings.ToLower(strings.TrimSpace(storedDigest))
			if d == "" {
				d = digest
			}
			if len(d) == 64 {
				rawRevoked = append(rawRevoked, d)
			}
			continue
		}
		// Only explicitly approved scripts whose current content SHA-256 matches the
		// approved sha256 stored at approval time are signed and distributed to nodes (Issue 7b).
		if status != scriptread.Approved || id == "" || revision < 1 || !nonblank {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(storedDigest), digest) {
			continue
		}
		st := agentproto.CanonicalScriptType(kind)
		if st != "shell" && st != "python" {
			continue
		}
		paramRules := map[string]string{}
		if len(rawRules) > 0 {
			_ = json.Unmarshal(rawRules, &paramRules)
		}
		approvedDigests[digest] = true
		// 同一内容的多份登记可能对应不同参数规则，节点按原登记编号选取。
		entries = append(entries, agentproto.SignedScriptEntry{
			ScriptID:       id,
			ScriptRevision: revision,
			ScriptName:     name,
			Environment:    envID,
			ExecuteUser:    execUser,
			ScriptType:     st,
			Digest:         digest,
			SizeBytes:      size,
			Parameters:     paramRules,
		})
	}
	if err := rows.Err(); err != nil {
		return agentproto.SignedScriptRegistry{}, err
	}
	revokedDigests := make([]string, 0, len(rawRevoked))
	for _, d := range rawRevoked {
		if !approvedDigests[d] {
			revokedDigests = append(revokedDigests, d)
		}
	}
	bundle := agentproto.SignedScriptRegistry{
		Version:        agentproto.ScriptRegistryVersion,
		NodeID:         nodeID,
		ProjectID:      envID,
		KeyVersion:     keyVersion,
		Revision:       rev,
		IssuedAt:       time.Now().UTC(),
		RevokedDigests: revokedDigests,
		Scripts:        entries,
	}
	if err := agentproto.SignScriptRegistry(&bundle, signingKey); err != nil {
		return agentproto.SignedScriptRegistry{}, err
	}
	return bundle, nil
}

// RecordNodeScriptSyncTx records which approved script digests a hiops-agent has verified and cached locally.
func RecordNodeScriptSyncTx(ctx context.Context, tx *sql.Tx, envID, nodeID, nodeName string, ack agentproto.ScriptRegistryAck) error {
	clean := make([]string, 0, len(ack.Digests))
	seen := map[string]bool{}
	for _, d := range ack.Digests {
		d = strings.ToLower(strings.TrimSpace(d))
		if len(d) == 64 && !seen[d] {
			seen[d] = true
			clean = append(clean, d)
		}
	}
	slices.Sort(clean)
	raw, _ := json.Marshal(clean)
	_, err := tx.ExecContext(ctx, `INSERT INTO ops_node_script_sync(node_id,environment_id,node_name,synced_revision,synced_digests,synced_at)
 VALUES($1,$2,$3,$4,$5::jsonb,now())
 ON CONFLICT (environment_id,node_id) DO UPDATE SET
  node_name=EXCLUDED.node_name,
  synced_revision=EXCLUDED.synced_revision,
  synced_digests=EXCLUDED.synced_digests,
  synced_at=now()`, nodeID, envID, nodeName, ack.Revision, string(raw))
	return err
}

// PrecheckScriptTargetsTx uses the registration selected by the operator.
func PrecheckScriptTargetsTx(ctx context.Context, tx *sql.Tx, env, scriptID string, hosts []string) (ScriptPrecheckResult, error) {
	return checkScriptTargets(ctx, tx, env, scriptID, hosts, false)
}

func checkScriptTargets(ctx context.Context, tx *sql.Tx, env, scriptID string, hosts []string, lock bool) (ScriptPrecheckResult, error) {
	res := ScriptPrecheckResult{Nodes: []ScriptNodeSyncStatus{}, MissingNodes: []string{}}
	scriptID = strings.TrimSpace(scriptID)
	if scriptID == "" {
		return res, BasicInvalid("请选择已登记的脚本")
	}
	if len(hosts) == 0 {
		return res, BasicInvalid("请选择目标主机")
	}
	names := make([]string, len(hosts))
	for i, h := range hosts {
		names[i] = strings.TrimSpace(h)
		if names[i] == "" {
			return res, BasicInvalid("目标主机名不能为空")
		}
	}
	rec, err := scriptread.CheckTargets(ctx, tx, env, scriptID, names, lock)
	if err != nil {
		return res, err
	}
	res.ScriptStatus = rec.Status
	if rec.Status == "missing" {
		res.Reason = "脚本未在脚本仓库中登记"
		res.ActionHint = "请前往「运维作业 › 脚本仓库」新建并保存登记该脚本后再试"
		return res, nil
	}
	res.ScriptID, res.ScriptName, res.Digest = scriptID, rec.Name, rec.Digest
	if !rec.Valid {
		res.Reason = fmt.Sprintf("脚本「%s」内容或修订与登记时不一致，已禁止执行", rec.Name)
		if rec.Status != scriptread.Approved {
			res.Reason = fmt.Sprintf("脚本「%s」当前状态为「%s」，尚未登记为可执行", rec.Name, scriptread.StatusLabel(rec.Status))
		}
		res.ActionHint = "请前往「运维作业 › 脚本仓库」重新保存登记后再试"
		return res, nil
	}
	for _, host := range names {
		item, ok := rec.Nodes[host]
		row := ScriptNodeSyncStatus{HostName: host, NodeID: item.NodeID, Registered: item.State == "included"}
		switch {
		case !ok:
			row.Reason = "主机没有接入 hiops-agent"
		case item.State == "stale":
			row.Reason = "节点上的脚本登记已过期"
		case item.State == "missing":
			row.Reason = "节点本地签名缓存未包含当前脚本摘要"
		case !row.Registered:
			row.Reason = "节点尚未同步签名脚本登记缓存"
		}
		res.Nodes = append(res.Nodes, row)
		if !row.Registered {
			res.MissingNodes = append(res.MissingNodes, host)
		}
	}
	if len(res.MissingNodes) > 0 {
		res.Reason = fmt.Sprintf("目标节点 [%s] 尚未同步已登记脚本「%s」的本地登记缓存", strings.Join(res.MissingNodes, ", "), rec.Name)
		res.ActionHint = "请确认目标节点在线并完成脚本同步，或前往「运维作业 › 脚本仓库」核对脚本登记与下发状态"
		return res, nil
	}
	res.Ready = true
	return res, nil
}
