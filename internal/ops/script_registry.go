package ops

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/exec"
	"hiops/internal/httpx"
)

const (
	ScriptStatusUnconfirmed     = "unconfirmed"
	ScriptStatusDraft           = "draft"
	ScriptStatusPendingApproval = "pending_approval"
	ScriptStatusApproved        = "approved"
	ScriptStatusRevoked         = "revoked"
)

// ScriptApprovalGuardSchema (Migration v126, PerEnvironment: true) enforces database-level
// script approval integrity (Issue 7c/d): any UPDATE modifying execution-relevant fields of an
// approved script automatically resets script_status to 'draft' and clears approval metadata,
// and a CHECK constraint forbids storing an 'approved' row without a valid 64-hex SHA-256 digest.
const ScriptApprovalGuardSchema = `
UPDATE ops_script_t
SET script_status = 'draft', approved_by = '', approved_at = NULL
WHERE lower(coalesce(script_status, '')) = 'approved'
  AND lower(coalesce(sha256, '')) !~ '^[0-9a-f]{64}$';

DO $$
BEGIN
 IF NOT EXISTS (
  SELECT 1 FROM pg_constraint
  WHERE conrelid = 'ops_script_t'::regclass
    AND conname = 'ops_script_approved_digest_chk'
 ) THEN
  ALTER TABLE ops_script_t
   ADD CONSTRAINT ops_script_approved_digest_chk
   CHECK (lower(coalesce(script_status, '')) <> 'approved' OR lower(coalesce(sha256, '')) ~ '^[0-9a-f]{64}$');
 END IF;
END $$;

CREATE OR REPLACE FUNCTION ops_script_reset_approval() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF lower(coalesce(OLD.script_status, '')) = 'approved'
    AND (
      coalesce(NEW.content, ''),
      lower(coalesce(NEW.type, '')),
      coalesce(NEW.execute_user, ''),
      coalesce(NEW.param_rules, '{}'::jsonb),
      coalesce(NEW.outputs, '[]'::jsonb),
      coalesce(NEW.parameters, ''),
      lower(coalesce(NEW.sha256, ''))
    ) IS DISTINCT FROM (
      coalesce(OLD.content, ''),
      lower(coalesce(OLD.type, '')),
      coalesce(OLD.execute_user, ''),
      coalesce(OLD.param_rules, '{}'::jsonb),
      coalesce(OLD.outputs, '[]'::jsonb),
      coalesce(OLD.parameters, ''),
      lower(coalesce(OLD.sha256, ''))
    ) THEN
  NEW.script_status := 'draft';
  NEW.approved_by := '';
  NEW.approved_at := NULL;
 END IF;
 RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS ops_script_reset_approval ON ops_script_t;
CREATE TRIGGER ops_script_reset_approval BEFORE UPDATE ON ops_script_t
 FOR EACH ROW EXECUTE FUNCTION ops_script_reset_approval();
`

// DropScriptResetApprovalTriggerSchema (Migration v158, PerEnvironment: true, 任务书 Z5) drops
// the legacy trigger that reset approved scripts back to draft on edit, while keeping the
// ops_script_approved_digest_chk 64-hex SHA-256 CHECK constraint so Agent digest integrity stays enforced.
const DropScriptResetApprovalTriggerSchema = `
DO $$
BEGIN
  IF to_regclass('ops_script_t') IS NOT NULL THEN
    EXECUTE 'DROP TRIGGER IF EXISTS ops_script_reset_approval ON ops_script_t';
  END IF;
  IF to_regclass('ops_scripts') IS NOT NULL THEN
    EXECUTE 'DROP TRIGGER IF EXISTS ops_script_reset_approval ON ops_scripts';
  END IF;
END $$;
DROP FUNCTION IF EXISTS ops_script_reset_approval();
`

// ScriptRegistrySchema extends ops_script_t with approval lifecycle metadata,
// parameter validation rules, and tracks per-node signed registry sync state (P3-07, 方案 3.7).
const ScriptRegistrySchema = `
ALTER TABLE ops_script_t ADD COLUMN IF NOT EXISTS sha256 text NOT NULL DEFAULT '';
ALTER TABLE ops_script_t ADD COLUMN IF NOT EXISTS execute_user text NOT NULL DEFAULT '';
ALTER TABLE ops_script_t ADD COLUMN IF NOT EXISTS param_rules jsonb NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE ops_script_t ADD COLUMN IF NOT EXISTS outputs jsonb NOT NULL DEFAULT '[]'::jsonb;
ALTER TABLE ops_script_t ADD COLUMN IF NOT EXISTS submitted_by text NOT NULL DEFAULT '';
ALTER TABLE ops_script_t ADD COLUMN IF NOT EXISTS submitted_at timestamptz;
ALTER TABLE ops_script_t ADD COLUMN IF NOT EXISTS approved_by text NOT NULL DEFAULT '';
ALTER TABLE ops_script_t ADD COLUMN IF NOT EXISTS approved_at timestamptz;
ALTER TABLE ops_script_t ADD COLUMN IF NOT EXISTS revoked_by text NOT NULL DEFAULT '';
ALTER TABLE ops_script_t ADD COLUMN IF NOT EXISTS revoked_at timestamptz;
ALTER TABLE ops_script_t ADD COLUMN IF NOT EXISTS approval_comment text NOT NULL DEFAULT '';
ALTER TABLE ops_script_t ADD COLUMN IF NOT EXISTS registry_revision bigint NOT NULL DEFAULT 1;

CREATE TABLE IF NOT EXISTS ops_script_registry_meta(
 app_id text PRIMARY KEY,
 revision bigint NOT NULL DEFAULT 1,
 updated_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS ops_node_script_sync(
 node_id text PRIMARY KEY,
 project_id text NOT NULL DEFAULT '',
 node_name text NOT NULL DEFAULT '',
 synced_revision bigint NOT NULL DEFAULT 0,
 synced_digests jsonb NOT NULL DEFAULT '[]'::jsonb,
 synced_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS ops_node_script_sync_project ON ops_node_script_sync(project_id, node_name);
`

type ScriptRecord struct {
	ID              string            `json:"id"`
	AppID           string            `json:"appId"`
	Name            string            `json:"scriptName"`
	Description     string            `json:"scriptDesc"`
	Type            string            `json:"type"`
	Content         string            `json:"content"`
	Digest          string            `json:"sha256"`
	ExecuteUser     string            `json:"executeUser,omitempty"`
	Grade           string            `json:"grade"`
	ParamRules      map[string]string `json:"paramRules"`
	Outputs         []string          `json:"outputs"`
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
	Outputs     []string          `json:"outputs" label:"公开输出变量" desc:"脚本允许公开提取的输出变量名列表"`
}

// ScriptMutationInput preserves backwards compatibility for existing callers.
type ScriptMutationInput = OpsScriptMutationRequest

type ScriptNodeSyncStatus struct {
	HostName   string `json:"hostName"`
	Channel    string `json:"channel"`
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

type LegacyImportResult struct {
	Imported int            `json:"imported"`
	Skipped  int            `json:"skipped"`
	Scripts  []ScriptRecord `json:"scripts"`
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

func scriptRegistryColumnsExist(ctx context.Context, tx *sql.Tx) bool {
	var ok bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM information_schema.columns
 WHERE table_schema = ANY(current_schemas(false)) AND table_name='ops_scripts' AND column_name='param_rules'
)`).Scan(&ok); err != nil {
		return false
	}
	return ok
}

func bumpScriptRegistryRevisionTx(ctx context.Context, tx *sql.Tx, app string) (int64, error) {
	var rev int64
	err := tx.QueryRowContext(ctx, `INSERT INTO ops_script_registry_meta(app_id, revision, updated_at)
 VALUES($1, 2, now())
 ON CONFLICT (app_id) DO UPDATE SET revision = ops_script_registry_meta.revision + 1, updated_at = now()
 RETURNING revision`, app).Scan(&rev)
	return rev, err
}

func currentScriptRegistryRevisionTx(ctx context.Context, tx *sql.Tx, app string) (int64, error) {
	var rev int64
	err := tx.QueryRowContext(ctx, `SELECT revision FROM ops_script_registry_meta WHERE app_id=$1`, app).Scan(&rev)
	if errors.Is(err, sql.ErrNoRows) {
		return 1, nil
	}
	return rev, err
}

func validateScriptMutationFields(in OpsScriptMutationRequest) *httpx.FieldErrors {
	var fe httpx.FieldErrors
	name := strings.TrimSpace(in.Name)
	if !dictName.MatchString(name) {
		fe.Add("scriptName", "脚本名称无效（1-32 位中文、字母、数字或 ._ -）")
	}
	st := agentproto.CanonicalScriptType(in.Type)
	if st != "shell" && st != "python" {
		fe.Add("type", "脚本类型仅支持 shell 或 python")
	}
	if strings.TrimSpace(in.Content) == "" || len(in.Content) > 64<<10 || strings.ContainsRune(in.Content, '\x00') {
		fe.Add("content", "脚本内容不能为空且不超过 64KB")
	}
	execUser := strings.TrimSpace(in.ExecuteUser)
	if execUser != "" && (!basicIdentity.MatchString(execUser) || len(execUser) > 32) {
		fe.Add("executeUser", "执行账号格式无效")
	}
	grade := in.Grade
	if grade == "" {
		grade = "ordinary"
	}
	if grade != "ordinary" && grade != "danger" && grade != "update" {
		fe.Add("grade", "脚本等级无效")
	}
	if len(in.ParamRules) > 64 {
		fe.Add("paramRules", "脚本参数规则数量超出上限")
	} else {
		for k, expr := range in.ParamRules {
			k = strings.TrimSpace(k)
			if !agentproto.ValidScriptParamName(k) || len(expr) == 0 || len(expr) > 256 {
				fe.Add("paramRules", "脚本参数名或正则规则无效")
				break
			}
			if _, err := regexp.Compile("^(?:" + expr + ")$"); err != nil {
				fe.Add("paramRules", "脚本参数正则表达式无效")
				break
			}
		}
	}
	if len(in.Outputs) > 0 && !agentproto.ValidIACScriptNames(in.Outputs) {
		fe.Add("outputs", "脚本公开输出变量名无效")
	}
	return &fe
}

func validateScriptMutation(in *ScriptMutationInput) error {
	in.Name = strings.TrimSpace(in.Name)
	if !dictName.MatchString(in.Name) {
		return BasicInvalid("脚本名称无效（1-32 位中文、字母、数字或 ._ -）")
	}
	in.Type = agentproto.CanonicalScriptType(in.Type)
	if in.Type != "shell" && in.Type != "python" {
		return BasicInvalid("脚本类型仅支持 shell 或 python")
	}
	if strings.TrimSpace(in.Content) == "" || len(in.Content) > 64<<10 || strings.ContainsRune(in.Content, '\x00') {
		return BasicInvalid("脚本内容不能为空且不超过 64KB")
	}
	in.ExecuteUser = strings.TrimSpace(in.ExecuteUser)
	if in.ExecuteUser != "" && (!basicIdentity.MatchString(in.ExecuteUser) || len(in.ExecuteUser) > 32) {
		return BasicInvalid("执行账号格式无效")
	}
	if in.Grade == "" {
		in.Grade = "ordinary"
	}
	if in.Grade != "ordinary" && in.Grade != "danger" && in.Grade != "update" {
		return BasicInvalid("脚本等级无效")
	}
	if len(in.ParamRules) > 64 {
		return BasicInvalid("脚本参数规则数量超出上限")
	}
	cleanRules := map[string]string{}
	for k, expr := range in.ParamRules {
		k = strings.TrimSpace(k)
		if !agentproto.ValidScriptParamName(k) || len(expr) == 0 || len(expr) > 256 {
			return BasicInvalid("脚本参数名或正则规则无效: " + k)
		}
		if _, err := regexp.Compile("^(?:" + expr + ")$"); err != nil {
			return BasicInvalid("脚本参数正则表达式无效: " + k)
		}
		cleanRules[k] = expr
	}
	in.ParamRules = cleanRules
	if len(in.Outputs) > 0 && !agentproto.ValidIACScriptNames(in.Outputs) {
		return BasicInvalid("脚本公开输出变量名无效")
	}
	if in.Outputs == nil {
		in.Outputs = []string{}
	}
	return nil
}

func scanScriptRecord(scan func(dest ...any) error) (ScriptRecord, error) {
	var rec ScriptRecord
	var rawRules, rawOutputs []byte
	var rawStatus sql.NullString
	var storedDigest string
	var submittedAt, approvedAt, revokedAt, createdAt, updatedAt sql.NullTime
	if err := scan(
		&rec.ID, &rec.AppID, &rec.Name, &rec.Description, &rec.Type, &rec.Content, &storedDigest,
		&rec.ExecuteUser, &rec.Grade, &rawRules, &rawOutputs, &rawStatus,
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
	rec.Outputs = []string{}
	if len(rawOutputs) > 0 {
		_ = json.Unmarshal(rawOutputs, &rec.Outputs)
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
 coalesce(grade,'ordinary'), coalesce(param_rules,'{}'::jsonb), coalesce(outputs,'[]'::jsonb),
 script_status, coalesce(submitted_by,''), submitted_at, coalesce(approved_by,''), approved_at,
 coalesce(revoked_by,''), revoked_at, coalesce(approval_comment,''), coalesce(registry_revision,1),
 coalesce(created_by,''), created_date, coalesce(last_updated_by,''), last_updated_date`

func ListScriptsTx(ctx context.Context, tx *sql.Tx, app, q, status string) ([]ScriptRecord, error) {
	rows, err := tx.QueryContext(ctx, `SELECT `+scriptSelectColumns+`
 FROM ops_scripts WHERE appid=$1
 ORDER BY created_date DESC NULLS LAST, id`, app)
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

func GetScriptTx(ctx context.Context, tx *sql.Tx, app, id string) (ScriptRecord, error) {
	row := tx.QueryRowContext(ctx, `SELECT `+scriptSelectColumns+` FROM ops_scripts WHERE appid=$1 AND id=$2`, app, id)
	rec, err := scanScriptRecord(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return ScriptRecord{}, &httpx.ReleaseError{Status: 404, Message: "脚本不存在"}
	}
	return rec, err
}

func CreateScriptTx(ctx context.Context, tx *sql.Tx, app, actor string, in ScriptMutationInput) (ScriptRecord, error) {
	if err := validateScriptMutation(&in); err != nil {
		return ScriptRecord{}, err
	}
	if err := CheckBasicScriptRules(ctx, tx, in.Content); err != nil {
		return ScriptRecord{}, err
	}
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "basic-script:"+app); err != nil {
		return ScriptRecord{}, err
	}
	var duplicate bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ops_scripts WHERE appid=$1 AND script_name=$2)`, app, in.Name).Scan(&duplicate); err != nil {
		return ScriptRecord{}, err
	}
	if duplicate {
		return ScriptRecord{}, BasicInvalid("脚本名称已存在: " + in.Name)
	}
	var rawID [16]byte
	if _, err := rand.Read(rawID[:]); err != nil {
		return ScriptRecord{}, err
	}
	id := hex.EncodeToString(rawID[:])
	digest := agentproto.ScriptContentDigest(in.Content)
	rulesJSON, _ := json.Marshal(in.ParamRules)
	outputsJSON, _ := json.Marshal(in.Outputs)
	legacyParams := legacyParamListFromRules(in.ParamRules)
	// Z5: saving a script immediately registers it as executable (approved + SHA-256 + bumped revision)
	// so hiops-agent nodes pull the signed script registry without any separate submit/approve step.
	rev, err := bumpScriptRegistryRevisionTx(ctx, tx, app)
	if err != nil {
		return ScriptRecord{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_scripts
 (id,appid,script_name,script_desc,type,content,sha256,execute_user,parameters,param_rules,outputs,grade,script_status,approved_by,approved_at,registry_revision,created_by,created_date,last_updated_by,last_updated_date)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb,$11::jsonb,$12,$13,$14::text,now(),$15,$14::text,now(),$14::text,now())`, id, app, in.Name, in.Description, in.Type, in.Content, digest, in.ExecuteUser,
		legacyParams, string(rulesJSON), string(outputsJSON), in.Grade, ScriptStatusApproved, actor, rev); err != nil {
		return ScriptRecord{}, err
	}
	return GetScriptTx(ctx, tx, app, id)
}

func UpdateScriptTx(ctx context.Context, tx *sql.Tx, app, id, actor string, in ScriptMutationInput) (ScriptRecord, error) {
	if err := validateScriptMutation(&in); err != nil {
		return ScriptRecord{}, err
	}
	if err := CheckBasicScriptRules(ctx, tx, in.Content); err != nil {
		return ScriptRecord{}, err
	}
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "basic-script:"+app); err != nil {
		return ScriptRecord{}, err
	}
	if _, err := GetScriptTx(ctx, tx, app, id); err != nil {
		return ScriptRecord{}, err
	}
	var duplicate bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ops_scripts WHERE appid=$1 AND script_name=$2 AND id<>$3)`, app, in.Name, id).Scan(&duplicate); err != nil {
		return ScriptRecord{}, err
	}
	if duplicate {
		return ScriptRecord{}, BasicInvalid("脚本名称已存在: " + in.Name)
	}
	digest := agentproto.ScriptContentDigest(in.Content)
	rulesJSON, _ := json.Marshal(in.ParamRules)
	outputsJSON, _ := json.Marshal(in.Outputs)
	legacyParams := legacyParamListFromRules(in.ParamRules)
	// Z5: editing & saving a script directly re-registers its updated digest and rules as executable
	// and bumps registry_revision so hiops-agent nodes immediately pull the updated signed registry.
	rev, err := bumpScriptRegistryRevisionTx(ctx, tx, app)
	if err != nil {
		return ScriptRecord{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE ops_scripts
 SET script_name=$3, script_desc=$4, type=$5, content=$6, sha256=$7, execute_user=$8,
     parameters=$9, param_rules=$10::jsonb, outputs=$11::jsonb, grade=$12,
     script_status=$13, approved_by=$15::text, approved_at=now(), revoked_by='', revoked_at=NULL,
     registry_revision=$14, last_updated_by=$15::text, last_updated_date=now()
 WHERE appid=$1 AND id=$2`, app, id, in.Name, in.Description, in.Type, in.Content, digest, in.ExecuteUser,
		legacyParams, string(rulesJSON), string(outputsJSON), in.Grade, ScriptStatusApproved, rev, actor); err != nil {
		return ScriptRecord{}, err
	}
	return GetScriptTx(ctx, tx, app, id)
}

func RevokeScriptTx(ctx context.Context, tx *sql.Tx, app, id, actor, comment string) (ScriptRecord, error) {
	rec, err := GetScriptTx(ctx, tx, app, id)
	if err != nil {
		return ScriptRecord{}, err
	}
	if rec.Status != ScriptStatusApproved && rec.Status != ScriptStatusPendingApproval {
		return ScriptRecord{}, BasicInvalid("仅已登记状态的脚本可以撤销（当前状态：" + ScriptStatusLabel(rec.Status) + "）")
	}
	rev, err := bumpScriptRegistryRevisionTx(ctx, tx, app)
	if err != nil {
		return ScriptRecord{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE ops_scripts
 SET script_status=$3, revoked_by=$4::text, revoked_at=now(), approval_comment=$5,
     registry_revision=$6, last_updated_by=$4::text, last_updated_date=now()
 WHERE appid=$1 AND id=$2`, app, id, ScriptStatusRevoked, actor, strings.TrimSpace(comment), rev); err != nil {
		return ScriptRecord{}, err
	}
	return GetScriptTx(ctx, tx, app, id)
}

// BuildSignedScriptRegistryTx builds and signs the bundle of all approved scripts
// and revoked script digests for one hiops-agent node using its per-node random signing key.
func BuildSignedScriptRegistryTx(ctx context.Context, tx *sql.Tx, project, app, nodeID, nodeEnv string, signingKey []byte, keyVersion int, legacyImported bool) (agentproto.SignedScriptRegistry, error) {
	rev, err := currentScriptRegistryRevisionTx(ctx, tx, app)
	if err != nil {
		return agentproto.SignedScriptRegistry{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, coalesce(script_name,''), coalesce(type,'shell'), coalesce(content,''),
 coalesce(sha256,''), coalesce(execute_user,''), coalesce(param_rules,'{}'::jsonb), coalesce(outputs,'[]'::jsonb), coalesce(script_status,'')
 FROM ops_scripts
 WHERE appid=$1
 ORDER BY registry_revision DESC, created_date DESC, id DESC`, app)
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
		var rawRules, rawOutputs []byte
		if err := rows.Scan(&id, &name, &kind, &content, &storedDigest, &execUser, &rawRules, &rawOutputs, &status); err != nil {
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
		outputs := []string{}
		if len(rawOutputs) > 0 {
			_ = json.Unmarshal(rawOutputs, &outputs)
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
			Application: app,
			Environment: nodeEnv,
			ExecuteUser: execUser,
			ScriptType:  st,
			Digest:      digest,
			Content:     content,
			Parameters:  paramRules,
			Outputs:     outputs,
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
		ProjectID:      project,
		KeyVersion:     keyVersion,
		Revision:       rev,
		IssuedAt:       time.Now().UTC(),
		LegacyImported: legacyImported,
		RevokedDigests: revokedDigests,
		Scripts:        entries,
	}
	if err := agentproto.SignScriptRegistry(&bundle, signingKey); err != nil {
		return agentproto.SignedScriptRegistry{}, err
	}
	return bundle, nil
}

// RecordNodeScriptSyncTx records which approved script digests a hiops-agent has verified and cached locally.
func RecordNodeScriptSyncTx(ctx context.Context, tx *sql.Tx, project, nodeID, nodeName string, ack agentproto.ScriptRegistryAck) error {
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
	_, err := tx.ExecContext(ctx, `INSERT INTO ops_node_script_sync(node_id,project_id,node_name,synced_revision,synced_digests,synced_at)
 VALUES($1,$2,$3,$4,$5::jsonb,now())
 ON CONFLICT (node_id) DO UPDATE SET
  project_id=EXCLUDED.project_id,
  node_name=EXCLUDED.node_name,
  synced_revision=EXCLUDED.synced_revision,
  synced_digests=EXCLUDED.synced_digests,
  synced_at=now()`, nodeID, project, nodeName, ack.Revision, string(raw))
	return err
}

// PrecheckScriptTargetsTx checks script approval status and whether target hiops-agent nodes
// have synced the approved script digest in their signed local registration cache.
func PrecheckScriptTargetsTx(ctx context.Context, tx *sql.Tx, project, app, scriptID, scriptType, content string, targetHosts []string) (ScriptPrecheckResult, error) {
	res := ScriptPrecheckResult{
		Nodes:        []ScriptNodeSyncStatus{},
		MissingNodes: []string{},
	}
	var rec ScriptRecord
	var found bool
	if strings.TrimSpace(scriptID) != "" {
		r, err := GetScriptTx(ctx, tx, app, strings.TrimSpace(scriptID))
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
 FROM ops_scripts WHERE appid=$1 AND content=$2 ORDER BY created_date DESC NULLS LAST, id`, app, content)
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

	hasSyncTable := false
	_ = tx.QueryRowContext(ctx, `SELECT to_regclass('ops_node_script_sync') IS NOT NULL`).Scan(&hasSyncTable)
	for _, rawHost := range targetHosts {
		host := strings.TrimSpace(rawHost)
		if host == "" {
			continue
		}
		var nodeID string
		err := tx.QueryRowContext(ctx, `SELECT id FROM node_agents WHERE project_id=$1 AND name=$2 AND disabled_at IS NULL AND retired_at IS NULL ORDER BY id LIMIT 1`, project, host).Scan(&nodeID)
		if err == nil {
			synced := false
			reason := ""
			if hasSyncTable {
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
			} else {
				reason = "节点脚本同步表尚未初始化"
			}
			res.Nodes = append(res.Nodes, ScriptNodeSyncStatus{
				HostName:   host,
				Channel:    "agent",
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
			Channel:    "unknown",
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

// OpsLegacyScriptEntry describes one legacy host-local script registration entry
// decoded by POST /environments/{project}/ops/scripts/import-legacy (P5-24 G01).
type OpsLegacyScriptEntry struct {
	Application string            `json:"application,omitempty" label:"应用标识" desc:"历史登记条目所属应用标识"`
	Environment string            `json:"environment,omitempty" label:"部署目标" desc:"历史登记条目所属部署目标"`
	ExecuteUser string            `json:"executeUser,omitempty" label:"执行账号" desc:"脚本执行系统账号"`
	Digest      string            `json:"sha256,omitempty" label:"内容摘要" desc:"可选的 64 位 SHA-256 校验摘要" maxLength:"64"`
	ScriptType  string            `json:"scriptType" label:"脚本类型" desc:"脚本类型，支持 shell 或 python" required:"true" enum:"shell,python"`
	File        string            `json:"file,omitempty" label:"历史文件路径" desc:"仅离线文件导入使用，HTTP 导入不读取服务端本地文件"`
	Content     string            `json:"content,omitempty" label:"脚本内容" desc:"HTTP 导入时提供的脚本正文内容"`
	ScriptName  string            `json:"scriptName,omitempty" label:"脚本名称" desc:"可选的脚本名称，留空时自动生成" maxLength:"32"`
	Parameters  map[string]string `json:"parameters,omitempty" label:"参数校验规则" desc:"参数名到正则规则的映射"`
	Outputs     []string          `json:"outputs,omitempty" label:"公开输出变量" desc:"脚本公开输出变量名列表"`
}

type legacyNodeOperationEntry = OpsLegacyScriptEntry

// ImportLegacyNodeScriptRegistryTx imports legacy host-local JSON registration files
// into ops_script_t as approved scripts during migration (P3-07, 方案 3.7).
func ImportLegacyNodeScriptRegistryTx(ctx context.Context, tx *sql.Tx, app, actor string, rawJSON []byte, readFile func(string) ([]byte, error)) (LegacyImportResult, error) {
	var out LegacyImportResult
	var entries []legacyNodeOperationEntry
	dec := json.NewDecoder(bytes.NewReader(rawJSON))
	if err := dec.Decode(&entries); err != nil || dec.Decode(new(any)) != io.EOF || len(entries) == 0 {
		return out, BasicInvalid("节点历史脚本登记文件格式无效或为空")
	}
	if len(entries) > 256 {
		return out, BasicInvalid("单次导入的脚本数量超过 256 条上限")
	}
	if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "basic-script:"+app); err != nil {
		return out, err
	}
	rev, err := bumpScriptRegistryRevisionTx(ctx, tx, app)
	if err != nil {
		return out, err
	}
	for idx, entry := range entries {
		if entry.Application != "" && entry.Application != app {
			out.Skipped++
			continue
		}
		st := agentproto.CanonicalScriptType(entry.ScriptType)
		if st != "shell" && st != "python" {
			return out, BasicInvalid(fmt.Sprintf("第 %d 条登记脚本类型无效: %s", idx+1, entry.ScriptType))
		}
		content := entry.Content
		if content == "" && entry.File != "" && readFile != nil {
			data, ferr := readFile(entry.File)
			if ferr != nil {
				return out, BasicInvalid(fmt.Sprintf("第 %d 条登记脚本文件读取失败: %v", idx+1, ferr))
			}
			content = string(data)
		}
		if strings.TrimSpace(content) == "" {
			return out, BasicInvalid(fmt.Sprintf("第 %d 条登记脚本缺少内容或可读取的本地文件", idx+1))
		}
		computed := agentproto.ScriptContentDigest(content)
		if entry.Digest != "" && !strings.EqualFold(entry.Digest, computed) {
			return out, BasicInvalid(fmt.Sprintf("第 %d 条登记脚本内容与声明摘要不符", idx+1))
		}
		var existingID, existingStatus, existingDigest string
		err := tx.QueryRowContext(ctx, `SELECT id, coalesce(script_status,''), coalesce(sha256,'') FROM ops_scripts WHERE appid=$1 AND lower(type)=$2 AND (sha256=$3 OR content=$4) LIMIT 1`, app, st, computed, content).Scan(&existingID, &existingStatus, &existingDigest)
		if err == nil && existingID != "" {
			// If already approved with matching digest, skip mutating security fields (idempotent & preserves trigger guard).
			if NormalizeScriptStatus(existingStatus) != ScriptStatusApproved || !strings.EqualFold(strings.TrimSpace(existingDigest), computed) {
				rulesJSON, _ := json.Marshal(nonNilMap(entry.Parameters))
				outputsJSON, _ := json.Marshal(nonNilSlice(entry.Outputs))
				_, uerr := tx.ExecContext(ctx, `UPDATE ops_scripts
 SET sha256=$3, execute_user=CASE WHEN coalesce(execute_user,'')='' THEN $4 ELSE execute_user END,
     param_rules=CASE WHEN param_rules='{}'::jsonb THEN $5::jsonb ELSE param_rules END,
     outputs=CASE WHEN outputs='[]'::jsonb THEN $6::jsonb ELSE outputs END,
     script_status='approved', approved_by=CASE WHEN coalesce(approved_by,'')='' THEN $7::text ELSE approved_by END,
     approved_at=coalesce(approved_at,now()), registry_revision=$8, last_updated_by=$7::text, last_updated_date=now()
 WHERE appid=$1 AND id=$2`, app, existingID, computed, strings.TrimSpace(entry.ExecuteUser), string(rulesJSON), string(outputsJSON), actor, rev)
				if uerr != nil {
					return out, uerr
				}
			}
			rec, gerr := GetScriptTx(ctx, tx, app, existingID)
			if gerr != nil {
				return out, gerr
			}
			out.Skipped++
			out.Scripts = append(out.Scripts, rec)
			continue
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return out, err
		}
		name := strings.TrimSpace(entry.ScriptName)
		if name == "" || !dictName.MatchString(name) {
			name = fmt.Sprintf("migrated-%s-%d", computed[:8], idx+1)
		}
		if len([]rune(name)) > 32 {
			name = string([]rune(name)[:32])
		}
		var rawID [16]byte
		_, _ = rand.Read(rawID[:])
		id := hex.EncodeToString(rawID[:])
		rules := nonNilMap(entry.Parameters)
		outputs := nonNilSlice(entry.Outputs)
		rulesJSON, _ := json.Marshal(rules)
		outputsJSON, _ := json.Marshal(outputs)
		legacyParams := legacyParamListFromRules(rules)
		if _, err := tx.ExecContext(ctx, `INSERT INTO ops_scripts
 (id,appid,script_name,script_desc,type,content,sha256,execute_user,parameters,param_rules,outputs,grade,script_status,approved_by,approved_at,approval_comment,registry_revision,created_by,created_date,last_updated_by,last_updated_date)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::jsonb,$11::jsonb,'ordinary','approved',$12::text,now(),'迁移自节点历史登记文件',$13,$12::text,now(),$12::text,now())`, id, app, name, "迁移导入自节点历史登记文件", st, content, computed, strings.TrimSpace(entry.ExecuteUser),
			legacyParams, string(rulesJSON), string(outputsJSON), actor, rev); err != nil {
			return out, err
		}
		rec, err := GetScriptTx(ctx, tx, app, id)
		if err != nil {
			return out, err
		}
		out.Imported++
		out.Scripts = append(out.Scripts, rec)
	}
	if err := MarkLegacyScriptsImportedTx(ctx, tx, app); err != nil {
		return out, err
	}
	return out, nil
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

func nonNilMap(in map[string]string) map[string]string {
	if in == nil {
		return map[string]string{}
	}
	return in
}

func nonNilSlice(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

// verifyAgentTargetsScriptSyncedTx enforces submit-time target-node pre-check for
// hiops-agent targets executing approved scripts managed via the approval workflow.
func verifyAgentTargetsScriptSyncedTx(ctx context.Context, tx *sql.Tx, app, digest string, targets []exec.Target) error {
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
	var hasSyncTable bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('ops_node_script_sync') IS NOT NULL`).Scan(&hasSyncTable); err != nil || !hasSyncTable {
		return err
	}
	ids := make([]string, len(targets))
	for i, tgt := range targets {
		ids[i] = tgt.NodeID
	}
	// A sync acknowledgment belongs to the node in the named environment at
	// that time. A previous name must not attest to the current registration.
	syncRows, err := tx.QueryContext(ctx, `SELECT node_id,project_id,node_name,coalesce(synced_digests @> jsonb_build_array($2::text), false)
 FROM ops_node_script_sync WHERE node_id=ANY($1) ORDER BY node_id FOR SHARE`, pq.Array(ids), digest)
	if err != nil {
		return err
	}
	defer syncRows.Close()
	type receipt struct {
		project, name string
		synced        bool
	}
	byID := make(map[string]receipt, len(ids))
	for syncRows.Next() {
		var id string
		var rec receipt
		if err := syncRows.Scan(&id, &rec.project, &rec.name, &rec.synced); err != nil {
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
		if !ok || rec.project != tgt.Environment || rec.name != tgt.HostName || !rec.synced {
			missing = append(missing, tgt.HostName)
		}
	}
	if len(missing) > 0 {
		return BasicInvalid(fmt.Sprintf("目标节点 [%s] 尚未同步已登记脚本「%s」的本地登记缓存，请确认节点在线完成同步，或前往「运维作业 › 脚本仓库」核对脚本登记状态", strings.Join(missing, ", "), scriptName))
	}
	return nil
}
