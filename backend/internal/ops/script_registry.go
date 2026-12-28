package ops

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

const (
	ScriptStatusUnconfirmed     = "unconfirmed"
	ScriptStatusDraft           = "draft"
	ScriptStatusPendingApproval = "pending_approval"
	ScriptStatusApproved        = "approved"
	ScriptStatusRevoked         = "revoked"
)

type ScriptRecord struct {
	ID              string            `json:"id"`
	EnvID           string            `json:"envId"`
	Name            string            `json:"scriptName"`
	Description     string            `json:"scriptDesc"`
	Type            string            `json:"type"`
	Content         string            `json:"content"`
	Digest          string            `json:"sha256"`
	ExecuteUser     string            `json:"executeUser,omitempty"`
	Grade           string            `json:"grade"`
	ParamRules      map[string]string `json:"paramRules"`
	Status          string            `json:"status"`
	StatusLabel     string            `json:"statusLabel"`
	ApprovedDigest  string            `json:"approvedSha256,omitempty"`
	DigestMismatch  bool              `json:"digestMismatch,omitempty"`
	Warning         string            `json:"warning,omitempty"`
	SubmittedBy     string            `json:"submittedBy,omitempty"`
	SubmittedAt     string            `json:"submittedAt,omitempty"`
	ApprovedBy      string            `json:"approvedBy,omitempty"`
	ApprovedAt      string            `json:"approvedAt,omitempty"`
	RevokedBy       string            `json:"revokedBy,omitempty"`
	RevokedAt       string            `json:"revokedAt,omitempty"`
	ApprovalComment string            `json:"approvalComment,omitempty"`
	Revision        int64             `json:"revision"`
	CreatedBy       string            `json:"createdBy,omitempty"`
	CreatedAt       string            `json:"createdAt,omitempty"`
	UpdatedBy       string            `json:"updatedBy,omitempty"`
	UpdatedAt       string            `json:"updatedAt,omitempty"`
}

// OpsScriptMutationRequest is the request payload for POST /ops/scripts and
// PUT /ops/scripts/{scriptId} (P5-24 G01/G05).
type OpsScriptMutationRequest struct {
	Name        string            `json:"scriptName" label:"脚本名称" desc:"1 至 32 位中文、字母、数字或 . _ -" required:"true" minLength:"1" maxLength:"32"`
	Description string            `json:"scriptDesc" label:"脚本说明" desc:"脚本用途与备注说明"`
	Type        string            `json:"type" label:"脚本类型" desc:"脚本解释器类型，支持 shell 或 python" required:"true" enum:"shell,python"`
	Content     string            `json:"content" label:"脚本内容" desc:"脚本文本内容，非空且不超过 64 KiB" required:"true" minLength:"1" maxLength:"65536"`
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

// NormalizeScriptStatus enforces a single status semantics across listing, prechecks,
// job admission, and bundle signing: blank/NULL/legacy values are NEVER treated as approved;
// they are classified as "unconfirmed" ("待确认（升级前登记）") and must be submitted and approved.
func NormalizeScriptStatus(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ScriptStatusDraft:
		return ScriptStatusDraft
	case ScriptStatusPendingApproval:
		return ScriptStatusPendingApproval
	case ScriptStatusApproved:
		return ScriptStatusApproved
	case ScriptStatusRevoked, "disabled":
		return ScriptStatusRevoked
	default:
		return ScriptStatusUnconfirmed
	}
}

func ScriptStatusLabel(status string) string {
	switch NormalizeScriptStatus(status) {
	case ScriptStatusDraft:
		return "草稿"
	case ScriptStatusPendingApproval:
		return "待批准"
	case ScriptStatusApproved:
		return "已登记"
	case ScriptStatusRevoked:
		return "已撤销"
	default:
		return "待确认（升级前登记）"
	}
}

func bumpScriptRegistryRevisionTx(ctx context.Context, tx *sql.Tx, envID string) (int64, error) {
	var rev int64
	err := tx.QueryRowContext(ctx, `INSERT INTO ops_script_registry_meta(app_id, revision, updated_at)
 VALUES($1, 2, now())
 ON CONFLICT (app_id) DO UPDATE SET revision = ops_script_registry_meta.revision + 1, updated_at = now()
 RETURNING revision`, envID).Scan(&rev)
	return rev, err
}

func currentScriptRegistryRevisionTx(ctx context.Context, tx *sql.Tx, envID string) (int64, error) {
	var rev int64
	err := tx.QueryRowContext(ctx, `SELECT revision FROM ops_script_registry_meta WHERE app_id=$1`, envID).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return 1, nil
	}
	return rev, err
}

func (in *OpsScriptMutationRequest) normalize() *httpx.FieldErrors {
	var fe httpx.FieldErrors
	in.Name = strings.TrimSpace(in.Name)
	if !dictName.MatchString(in.Name) {
		fe.Add("scriptName", "脚本名称无效（1-32 位中文、字母、数字或 ._ -）")
	}
	in.Type = agentproto.CanonicalScriptType(in.Type)
	if in.Type != "shell" && in.Type != "python" {
		fe.Add("type", "脚本类型仅支持 shell 或 python")
	}
	if strings.TrimSpace(in.Content) == "" || len(in.Content) > 64<<10 || strings.ContainsRune(in.Content, '\x00') {
		fe.Add("content", "脚本内容不能为空且不超过 64KB")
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
	if len(in.ParamRules) > 64 {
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
		if !agentproto.ValidScriptParamName(k) || len(expr) == 0 || len(expr) > 256 {
			fe.Add("paramRules", "脚本参数名或正则规则无效")
			break
		}
		if _, err := regexp.Compile("^(?:" + expr + ")$"); err != nil {
			fe.Add("paramRules", "脚本参数正则表达式无效")
			break
		}
		rules[k] = expr
	}
	in.ParamRules = rules
	return &fe
}

func scanScriptRecord(scan func(dest ...any) error) (ScriptRecord, error) {
	var rec ScriptRecord
	var rawRules []byte
	var rawStatus sql.NullString
	var storedDigest string
	var submittedAt, approvedAt, revokedAt, createdAt, updatedAt sql.NullTime
	if err := scan(
		&rec.ID, &rec.EnvID, &rec.Name, &rec.Description, &rec.Type, &rec.Content, &storedDigest,
		&rec.ExecuteUser, &rec.Grade, &rawRules, &rawStatus,
		&rec.SubmittedBy, &submittedAt, &rec.ApprovedBy, &approvedAt, &rec.RevokedBy, &revokedAt,
		&rec.ApprovalComment, &rec.Revision, &rec.CreatedBy, &createdAt, &rec.UpdatedBy, &updatedAt,
	); err != nil {
		return rec, err
	}
	rec.Status = NormalizeScriptStatus(rawStatus.String)
	rec.StatusLabel = ScriptStatusLabel(rec.Status)
	actualDigest := agentproto.ScriptContentDigest(rec.Content)
	storedDigest = strings.ToLower(strings.TrimSpace(storedDigest))
	rec.Digest = actualDigest
	if rec.Status == ScriptStatusApproved {
		rec.ApprovedDigest = storedDigest
		if storedDigest == "" || storedDigest != actualDigest {
			rec.DigestMismatch = true
			rec.Warning = "内容与登记时不一致"
		}
	}
	rec.ParamRules = map[string]string{}
	if len(rawRules) > 0 {
		_ = json.Unmarshal(rawRules, &rec.ParamRules)
	}
	if submittedAt.Valid {
		rec.SubmittedAt = submittedAt.Time.UTC().Format(time.RFC3339)
	}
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
	return rec, nil
}

const scriptSelectColumns = `id, coalesce(appid,''), coalesce(script_name,''), coalesce(script_desc,''),
 coalesce(type,'shell'), coalesce(content,''), coalesce(sha256,''), coalesce(execute_user,''),
 coalesce(grade,'ordinary'), coalesce(param_rules,'{}'::jsonb),
 script_status, coalesce(submitted_by,''), submitted_at, coalesce(approved_by,''), approved_at,
 coalesce(revoked_by,''), revoked_at, coalesce(approval_comment,''), coalesce(registry_revision,1),
 coalesce(created_by,''), created_date, coalesce(last_updated_by,''), last_updated_date`

func ListScriptsTx(ctx context.Context, tx *sql.Tx, envID, q, status string) ([]ScriptRecord, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+scriptSelectColumns+`
 FROM ops_scripts WHERE appid=$1
 ORDER BY created_date DESC NULLS LAST, id`, envID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	wantQ := strings.ToLower(strings.TrimSpace(q))
	wantStatus := strings.ToLower(strings.TrimSpace(status))
	out := make([]ScriptRecord, 0)
	for rows.Next() {
		rec, err := scanScriptRecord(rows.Scan)
		if err != nil {
			return nil, err
		}
		if wantStatus != "" && rec.Status != wantStatus {
			continue
		}
		if wantQ != "" && !strings.Contains(strings.ToLower(rec.Name), wantQ) && !strings.Contains(strings.ToLower(rec.Description), wantQ) {
			continue
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func GetScriptTx(ctx context.Context, tx *sql.Tx, envID, id string) (ScriptRecord, error) {
	row := tx.QueryRowContext(ctx, `SELECT `+scriptSelectColumns+` FROM ops_scripts WHERE appid=$1 AND id=$2`, envID, id)
	return scriptRow(row)
}

func scriptRow(row *sql.Row) (ScriptRecord, error) {
	rec, err := scanScriptRecord(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return ScriptRecord{}, &httpx.ReleaseError{Status: 404, Message: "脚本不存在"}
	}
	return rec, err
}

// CreateScriptTx registers a script created alongside a delivery version.
func CreateScriptTx(ctx context.Context, tx *sql.Tx, envID, actor string, in OpsScriptMutationRequest) (ScriptRecord, error) {
	if fe := in.normalize(); fe.Any() {
		return ScriptRecord{}, BasicInvalid(fe.Error())
	}
	return saveScriptTx(ctx, tx, envID, "", actor, in)
}

// Job submission takes the shared side of the same lock while reading the registration.
func lockScriptRegistryTx(ctx context.Context, tx *sql.Tx, envID string) error {
	_, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "basic-script:"+envID)
	return err
}

// saveScriptTx registers normalized input on both create and update.
func saveScriptTx(ctx context.Context, tx *sql.Tx, envID, id, actor string, in OpsScriptMutationRequest) (ScriptRecord, error) {
	if err := CheckBasicScriptRules(ctx, tx, in.Content); err != nil {
		return ScriptRecord{}, err
	}
	if err := lockScriptRegistryTx(ctx, tx, envID); err != nil {
		return ScriptRecord{}, err
	}
	var duplicate bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ops_scripts WHERE appid=$1 AND script_name=$2 AND id<>$3)`, envID, in.Name, id).Scan(&duplicate); err != nil {
		return ScriptRecord{}, err
	}
	if duplicate {
		return ScriptRecord{}, BasicInvalid("脚本名称已存在: " + in.Name)
	}
	rev, err := bumpScriptRegistryRevisionTx(ctx, tx, envID)
	if err != nil {
		return ScriptRecord{}, err
	}

	const create = `INSERT INTO ops_scripts
 (appid,id,script_name,script_desc,type,content,sha256,execute_user,parameters,param_rules,grade,script_status,registry_revision,approved_by,approved_at,created_by,created_date,last_updated_by,last_updated_date)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb,$11,$12,$13,$14::text,now(),$14::text,now(),$14::text,now())`
	const update = `UPDATE ops_scripts
 SET script_name=$3, script_desc=$4, type=$5, content=$6, sha256=$7, execute_user=$8,
     parameters=$9, param_rules=$10::jsonb, grade=$11, script_status=$12, registry_revision=$13,
     approved_by=$14::text, approved_at=now(), revoked_by='', revoked_at=NULL, approval_comment='',
     last_updated_by=$14::text, last_updated_date=now()
 WHERE appid=$1 AND id=$2`
	statement := update
	if id == "" {
		id, statement = store.UID(), create
	}
	rules, _ := json.Marshal(in.ParamRules)
	row := tx.QueryRowContext(ctx, statement+" RETURNING "+scriptSelectColumns, envID, id, in.Name, in.Description, in.Type, in.Content,
		agentproto.ScriptContentDigest(in.Content), in.ExecuteUser, legacyParamListFromRules(in.ParamRules), string(rules), in.Grade, ScriptStatusApproved, rev, actor)
	return scriptRow(row)
}

func revokeScriptTx(ctx context.Context, tx *sql.Tx, envID, id, actor, comment string) (ScriptRecord, error) {
	if err := lockScriptRegistryTx(ctx, tx, envID); err != nil {
		return ScriptRecord{}, err
	}
	rec, err := GetScriptTx(ctx, tx, envID, id)
	if err != nil {
		return ScriptRecord{}, err
	}
	if rec.Status != ScriptStatusApproved {
		return ScriptRecord{}, BasicInvalid("仅已登记状态的脚本可以撤销（当前状态：" + rec.StatusLabel + "）")
	}
	rev, err := bumpScriptRegistryRevisionTx(ctx, tx, envID)
	if err != nil {
		return ScriptRecord{}, err
	}
	row := tx.QueryRowContext(ctx, `UPDATE ops_scripts
 SET script_status=$3, revoked_by=$4::text, revoked_at=now(), approval_comment=$5,
     registry_revision=$6, last_updated_by=$4::text, last_updated_date=now()
 WHERE appid=$1 AND id=$2 RETURNING `+scriptSelectColumns, envID, id, ScriptStatusRevoked, actor, strings.TrimSpace(comment), rev)
	return scriptRow(row)
}

// BuildSignedScriptRegistryTx builds and signs the bundle of all approved scripts
// and revoked script digests for one hiops-agent node using its per-node random signing key.
func BuildSignedScriptRegistryTx(ctx context.Context, tx *sql.Tx, envID, nodeID string, signingKey []byte, keyVersion int) (agentproto.SignedScriptRegistry, error) {
	rev, err := currentScriptRegistryRevisionTx(ctx, tx, envID)
	if err != nil {
		return agentproto.SignedScriptRegistry{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, coalesce(script_name,''), coalesce(type,'shell'), coalesce(content,''),
 coalesce(sha256,''), coalesce(execute_user,''), coalesce(param_rules,'{}'::jsonb), coalesce(script_status,'')
 FROM ops_scripts
 WHERE appid=$1
 ORDER BY registry_revision DESC, created_date DESC, id DESC`, envID)
	if err != nil {
		return agentproto.SignedScriptRegistry{}, err
	}
	defer rows.Close()
	entries := make([]agentproto.SignedScriptEntry, 0)
	approvedDigests := map[string]bool{}
	seenEntryKey := map[string]bool{}
	rawRevoked := make([]string, 0)
	for rows.Next() {
		var id, name, kind, content, storedDigest, execUser, status string
		var rawRules []byte
		if err := rows.Scan(&id, &name, &kind, &content, &storedDigest, &execUser, &rawRules, &status); err != nil {
			return agentproto.SignedScriptRegistry{}, err
		}
		normStatus := NormalizeScriptStatus(status)
		if normStatus == ScriptStatusRevoked {
			d := strings.ToLower(strings.TrimSpace(storedDigest))
			if d == "" && content != "" {
				d = agentproto.ScriptContentDigest(content)
			}
			if len(d) == 64 {
				rawRevoked = append(rawRevoked, d)
			}
			continue
		}
		// Only explicitly approved scripts whose current content SHA-256 matches the
		// approved sha256 stored at approval time are signed and distributed to nodes (Issue 7b).
		if !strings.EqualFold(strings.TrimSpace(status), ScriptStatusApproved) || strings.TrimSpace(content) == "" {
			continue
		}
		digest := agentproto.ScriptContentDigest(content)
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
		// Keep ONLY the highest registry_revision entry per (executeUser, scriptType, digest) so
		// same-digest parameter-rule upgrades never cause duplicate-digest errors on Agent (B01).
		dedupKey := execUser + "|" + st + "|" + digest
		if seenEntryKey[dedupKey] {
			continue
		}
		seenEntryKey[dedupKey] = true
		entries = append(entries, agentproto.SignedScriptEntry{
			ScriptID:    id,
			ScriptName:  name,
			Environment: envID,
			ExecuteUser: execUser,
			ScriptType:  st,
			Digest:      digest,
			Content:     content,
			Parameters:  paramRules,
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
 ON CONFLICT (node_id) DO UPDATE SET
  environment_id=EXCLUDED.environment_id,
  node_name=EXCLUDED.node_name,
  synced_revision=EXCLUDED.synced_revision,
  synced_digests=EXCLUDED.synced_digests,
  synced_at=now()`, nodeID, envID, nodeName, ack.Revision, string(raw))
	return err
}

// PrecheckScriptTargetsTx checks script approval status and whether target hiops-agent nodes
// have synced the approved script digest in their signed local registration cache.
func PrecheckScriptTargetsTx(ctx context.Context, tx *sql.Tx, envID, scriptID, scriptType, content string, targetHosts []string) (ScriptPrecheckResult, error) {
	res := ScriptPrecheckResult{
		Nodes:        []ScriptNodeSyncStatus{},
		MissingNodes: []string{},
	}
	var rec ScriptRecord
	var found bool
	if strings.TrimSpace(scriptID) != "" {
		r, err := GetScriptTx(ctx, tx, envID, strings.TrimSpace(scriptID))
		if err == nil {
			rec = r
			found = true
		} else {
			var re *httpx.ReleaseError
			if !errors.As(err, &re) || re.Status != 404 {
				return res, err
			}
		}
	} else if content != "" {
		st := agentproto.CanonicalScriptType(scriptType)
		types := []string{st}
		if st == "shell" {
			types = []string{"shell", "sh"}
		} else if st == "python" {
			types = []string{"python", "python3"}
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+scriptSelectColumns+`
 FROM ops_scripts WHERE appid=$1 AND content=$2 ORDER BY created_date DESC NULLS LAST, id`, envID, content)
		if err != nil {
			return res, err
		}
		for rows.Next() {
			cand, scanErr := scanScriptRecord(rows.Scan)
			if scanErr != nil {
				rows.Close()
				return res, scanErr
			}
			if slices.Contains(types, strings.ToLower(strings.TrimSpace(cand.Type))) {
				rec = cand
				found = true
				break
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return res, err
		}
		rows.Close()
	}
	if !found {
		res.Ready = false
		res.ScriptStatus = "missing"
		res.Digest = agentproto.ScriptContentDigest(content)
		res.Reason = "脚本未在脚本仓库中登记"
		res.ActionHint = "请前往「运维作业 › 脚本仓库」新建并保存登记该脚本后再试"
		return res, nil
	}
	res.ScriptID = rec.ID
	res.ScriptName = rec.Name
	res.ScriptStatus = rec.Status
	res.Digest = rec.Digest
	if rec.Status != ScriptStatusApproved {
		res.Ready = false
		res.Reason = fmt.Sprintf("脚本「%s」当前状态为「%s」，尚未登记为可执行", rec.Name, ScriptStatusLabel(rec.Status))
		res.ActionHint = "请前往「运维作业 › 脚本仓库」重新保存登记后再试"
		return res, nil
	}
	if rec.DigestMismatch {
		res.Ready = false
		res.Reason = fmt.Sprintf("脚本「%s」内容与登记摘要不一致，已禁止执行", rec.Name)
		res.ActionHint = "请前往「运维作业 › 脚本仓库」重新保存登记后再试"
		return res, nil
	}

	for _, rawHost := range targetHosts {
		host := strings.TrimSpace(rawHost)
		if host == "" {
			continue
		}
		var nodeID string
		err := tx.QueryRowContext(ctx, `SELECT id FROM node_agents WHERE environment_id=$1 AND name=$2 AND disabled_at IS NULL AND retired_at IS NULL ORDER BY id LIMIT 1`, envID, host).Scan(&nodeID)
		if err == nil {
			synced := false
			reason := ""
			var rawDigests []byte
			serr := tx.QueryRowContext(ctx, `SELECT synced_digests FROM ops_node_script_sync WHERE node_id=$1`, nodeID).Scan(&rawDigests)
			if errors.Is(serr, sql.ErrNoRows) {
				reason = "节点尚未同步签名脚本登记缓存"
			} else if serr != nil {
				return res, serr
			} else {
				var digests []string
				_ = json.Unmarshal(rawDigests, &digests)
				if slices.Contains(digests, rec.Digest) {
					synced = true
				} else {
					reason = "节点本地签名缓存未包含当前脚本摘要"
				}
			}
			res.Nodes = append(res.Nodes, ScriptNodeSyncStatus{
				HostName:   host,
				NodeID:     nodeID,
				Registered: synced,
				Reason:     reason,
			})
			if !synced {
				res.MissingNodes = append(res.MissingNodes, host)
			}
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return res, err
		}
		res.Nodes = append(res.Nodes, ScriptNodeSyncStatus{
			HostName:   host,
			Registered: false,
			Reason:     "主机没有接入 hiops-agent",
		})
		res.MissingNodes = append(res.MissingNodes, host)
	}
	if len(res.MissingNodes) > 0 {
		res.Ready = false
		res.Reason = fmt.Sprintf("目标节点 [%s] 尚未同步已登记脚本「%s」的本地登记缓存", strings.Join(res.MissingNodes, ", "), rec.Name)
		res.ActionHint = "请确认目标节点在线并完成脚本同步，或前往「运维作业 › 脚本仓库」核对脚本登记与下发状态"
		return res, nil
	}
	res.Ready = true
	return res, nil
}

func legacyParamListFromRules(rules map[string]string) string {
	list := make([]map[string]string, 0, len(rules))
	keys := make([]string, 0, len(rules))
	for k := range rules {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		list = append(list, map[string]string{"key": k, "regex": rules[k]})
	}
	raw, _ := json.Marshal(list)
	return string(raw)
}

// verifyAgentTargetsScriptSyncedTx enforces submit-time target-node pre-check for
// hiops-agent targets executing approved scripts managed via the approval workflow.
func verifyAgentTargetsScriptSyncedTx(ctx context.Context, tx *sql.Tx, environmentID, app, digest string, targets []exec.Target) error {
	if len(targets) == 0 || digest == "" {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT coalesce(script_name,''), coalesce(script_status,''), approved_at IS NOT NULL, coalesce(sha256,''), coalesce(content,'')
 FROM ops_scripts WHERE appid=$1`, app)
	if err != nil {
		return err
	}
	var (
		found          bool
		scriptName     string
		scriptStatus   string
		hasApproved    bool
		digestMismatch bool
	)
	for rows.Next() {
		var name, st, sha, body string
		var approvedFlag bool
		if err := rows.Scan(&name, &st, &approvedFlag, &sha, &body); err != nil {
			rows.Close()
			return err
		}
		actual := agentproto.ScriptContentDigest(body)
		if actual == digest || strings.EqualFold(strings.TrimSpace(sha), digest) {
			found = true
			scriptName = name
			scriptStatus = NormalizeScriptStatus(st)
			hasApproved = approvedFlag
			digestMismatch = scriptStatus == ScriptStatusApproved && (!strings.EqualFold(strings.TrimSpace(sha), actual) || actual != digest)
			break
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if !found {
		return nil
	}
	if scriptStatus != ScriptStatusApproved {
		return BasicInvalid(fmt.Sprintf("脚本「%s」当前状态为「%s」，尚未登记为可执行，请前往「运维作业 › 脚本仓库」保存登记后再试", scriptName, ScriptStatusLabel(scriptStatus)))
	}
	if digestMismatch {
		return BasicInvalid(fmt.Sprintf("脚本「%s」内容与登记摘要不一致，已禁止执行，请前往「运维作业 › 脚本仓库」重新保存登记后再试", scriptName))
	}
	ids := make([]string, len(targets))
	for i, tgt := range targets {
		ids[i] = tgt.NodeID
	}
	// A sync acknowledgment belongs to the node in the named environment at
	// that time. A previous name must not attest to the current registration.
	syncRows, err := tx.QueryContext(ctx, `SELECT node_id,environment_id,node_name,coalesce(synced_digests @> jsonb_build_array($2::text), false)
 FROM ops_node_script_sync WHERE node_id=ANY($1) ORDER BY node_id FOR SHARE`, pq.Array(ids), digest)
	if err != nil {
		return err
	}
	defer syncRows.Close()
	type receipt struct {
		environmentID, name string
		synced              bool
	}
	byID := make(map[string]receipt, len(ids))
	for syncRows.Next() {
		var id string
		var rec receipt
		if err := syncRows.Scan(&id, &rec.environmentID, &rec.name, &rec.synced); err != nil {
			return err
		}
		byID[id] = rec
	}
	if err := syncRows.Err(); err != nil {
		return err
	}
	var missing []string
	for _, tgt := range targets {
		rec, ok := byID[tgt.NodeID]
		if !ok && !hasApproved {
			continue
		}
		if !ok || rec.environmentID != environmentID || rec.name != tgt.HostName || !rec.synced {
			missing = append(missing, tgt.HostName)
		}
	}
	if len(missing) > 0 {
		return BasicInvalid(fmt.Sprintf("目标节点 [%s] 尚未同步已登记脚本「%s」的本地登记缓存，请确认节点在线完成同步，或前往「运维作业 › 脚本仓库」核对脚本登记状态", strings.Join(missing, ", "), scriptName))
	}
	return nil
}
