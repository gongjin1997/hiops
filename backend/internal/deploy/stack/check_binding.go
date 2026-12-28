package stack

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/lib/pq"

	"hiops/internal/deploy/contract"
	"hiops/internal/store"
)

var (
	ErrCheckChanged = errors.New("堆栈成员、检查配置或发起次序已变更，请刷新")
	ErrCheckDenied  = errors.New("当前环境或运维授权已失效")
	ErrCheckUnbound = errors.New("无法确认堆栈与完整主机组的绑定")
	ErrCheckConfig  = errors.New("状态检查配置或脚本登记不可用，请核对原版本")
	ErrNoChecks     = errors.New("这个模板没有配置状态检查")
)

type CheckScope struct {
	Request                 *http.Request
	Env, ID, Actor, Confirm string
	Select                  func(ctx context.Context, tx *sql.Tx, template, version, revision string) (string, map[string]string, error)
}

type CheckMember struct {
	MemberID string `json:"memberId" label:"成员编号"`
	HostName string `json:"hostName" label:"主机名"`
	NodeID   string `json:"-"`
	Address  string `json:"-"`
}

const noMembers = "无法确认堆栈全部成员都已接入 hiops-agent、属于当前环境并使用固定模板版本，不能检查状态或执行运维命令"

type OpsBinding struct {
	CheckScope
	Run, Revision     string // the execution and the template revision of the stack
	Config            contract.StackOpsConfig
	Members           []CheckMember
	Binding           string
	CommandBinding    string
	UnavailableReason string
	State             CheckState
}

// RunJoin 核对堆栈 d 和执行 r 的来源、版本及发起人。环境由请求限定。
const RunJoin = `r.id=d.execution_run_id AND r.kind='template' AND r.actor=d.created_by
 AND r.source_ref=d.template_id||d.run_group_id
 AND r.inputs_json=CASE WHEN d.run_group_id=''
   THEN jsonb_build_object('templateId',d.template_id,'templateVersion',d.template_version,'templateRevision',d.template_revision)
   ELSE jsonb_build_object('runGroupId',d.run_group_id,'runGroupVersion',d.run_group_version,'members',d.members) END`

// 运维详情需要完整配置。单独的命令、回执和状态检查只读取各自用到的行。
type OpsRead uint8

const (
	OpsOverview OpsRead = iota
	CommandReceipt
	RunCommand
	runChecks
)

func (mode OpsRead) locks() bool  { return mode == RunCommand || mode == runChecks }
func (mode OpsRead) checks() bool { return mode == OpsOverview || mode == runChecks }

func (s CheckScope) Read(ctx context.Context, tx *sql.Tx, mode OpsRead) (*OpsBinding, error) {
	if s.ID == "" || s.Env == "" {
		return nil, sql.ErrNoRows
	}
	lock := mode.locks()
	suffix := ""
	if lock {
		if err := contract.LockModelWrites(ctx, tx); err != nil {
			return nil, err
		}
		suffix = " FOR UPDATE OF d"
	}
	// Stacks of a run group have no template of their own and no operations.
	b := &OpsBinding{CheckScope: s}
	var template, version string
	var ready bool
	var state []byte
	err := tx.QueryRowContext(ctx, `SELECT d.template_id,d.template_version,d.template_revision,d.execution_run_id,
 r.status IN ('succeeded','succeeded_with_warnings'),CASE WHEN $3 THEN d.ops_check END
 FROM deploy_stacks d JOIN exec_runs r ON `+RunJoin+` AND r.environment_id=$2
 WHERE d.id=$1 AND d.template_id<>'' AND EXISTS(
 SELECT FROM env_storages WHERE environment_id=$2 AND namespace=current_schema())`+suffix, s.ID, s.Env, mode.checks()).Scan(&template, &version, &b.Revision, &b.Run, &ready, &state)
	if err != nil {
		return nil, err
	}
	if state != nil {
		if err := json.Unmarshal(state, &b.State); err != nil {
			return nil, fmt.Errorf("读取堆栈 %s 的检查状态: %w", s.ID, err)
		}
	}
	if ready && b.Select != nil {
		b.Members, err = b.runMembers(ctx, tx, template, version)
		if err != nil {
			return nil, err
		}
	}
	if b.Members == nil {
		b.Members = []CheckMember{}
	}
	if lock {
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1,0))`, "basic-script:"+s.Env); err != nil {
			return nil, err
		}
	}
	b.Config, err = readTemplateStackOps(ctx, tx, s.Env, template, version, mode)
	if err != nil {
		return nil, err
	}
	if mode == OpsOverview {
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(
         SELECT FROM deploy_template_stack_commands WHERE environment_id=$1 AND template_id=$2 AND template_version <>$3
         UNION ALL SELECT FROM deploy_template_stack_checks WHERE environment_id=$1 AND template_id=$2 AND template_version <>$3)`, s.Env, template, version).Scan(&b.Config.HasNewerOpsConfig); err != nil {
			return nil, err
		}
	}
	if len(b.Members) == 0 {
		b.UnavailableReason = noMembers
		return b, nil
	}
	ids := []string{s.Env, s.ID, template, version, b.Run, b.Revision}
	for _, m := range b.Members {
		ids = append(ids, m.MemberID, m.NodeID, m.HostName, m.Address)
	}
	if mode.checks() {
		data, _ := json.Marshal([]any{ids, b.Config.StatusChecks})
		b.Binding = store.TokenDigest(string(data))
	}
	if mode != runChecks {
		b.CommandBinding, err = b.commandBinding(ctx, tx, ids, lock)
		if err != nil {
			return nil, err
		}
	}
	return b, nil
}

// 每一步的所有目标必须成功，且最终回执、脚本和当前节点都一致。分组后每个节点
// 应恰有每步一条回执，成员编号取步骤键最小的一步，和模板中的步骤顺序无关。
const opsMembersSQL = `WITH selected AS MATERIALIZED (
  SELECT s.id,s.step_key,k.value AS digest,s.input_json->'hosts' AS hosts,
         (SELECT count(*) FROM exec_targets t WHERE t.step_id=s.id) AS total
  FROM jsonb_each_text($3::jsonb) k
  JOIN exec_steps s ON s.run_id=$2 AND s.step_key=k.key AND s.executor_type='script' AND s.status='succeeded'
  WHERE jsonb_typeof(s.input_json->'hosts')='array' AND k.value ~ '^[0-9a-f]{64}$' AND s.input_json->>'scriptDigest'=k.value
)
SELECT (array_agg(t.id ORDER BY s.step_key COLLATE "C"))[1],t.target_key,n.id,n.address,count(*),max(s.total)
FROM selected s JOIN deploy_stacks d ON d.id=$4 AND (NOT d.parameters ? $5 OR
  d.parameters->>$5=array_to_string(ARRAY(SELECT jsonb_array_elements_text(s.hosts)),','))
JOIN exec_targets t ON t.step_id=s.id AND t.run_id=$2 AND t.target_kind='host' AND t.status='succeeded'
  AND t.id<>'' AND s.hosts ? t.target_key
JOIN exec_attempts a ON a.target_id=t.id AND a.step_id=t.step_id AND a.run_id=t.run_id
  AND a.attempt_no=t.attempt_count AND a.external_ref=t.external_ref AND a.status='succeeded'
JOIN ops_job_targets b ON starts_with(t.external_ref,'basic:'||$1||':')
  AND b.id=substr(t.external_ref,length('basic:'||$1||':')+1)
  AND b.status='success' AND b.receipt->'success'='true'::jsonb AND b.node_name=t.target_key
JOIN ops_jobs j ON j.id=b.job AND j.kind='runscript' AND j.requester='execution-kernel'
  AND j.parameters->>'scriptDigest'=s.digest AND a.idempotency_key<>''
  AND j.fingerprint=encode(sha256(convert_to('kernel:'||t.run_id||':'||t.step_id||':'||t.target_key||':'||a.idempotency_key,'UTF8')),'hex')
  AND j.app_id=$1 AND j.run_id=$2
JOIN node_agents n ON n.id=b.node_id AND n.environment_id=$1 AND n.name=b.node_name
  AND n.address=b.address AND n.address<>'' AND n.token_hash=b.credential_hash AND n.disabled_at IS NULL AND n.retired_at IS NULL
WHERE s.total BETWEEN 1 AND 100 AND s.total=jsonb_array_length(s.hosts)
GROUP BY t.target_key,n.id,n.address ORDER BY t.target_key COLLATE "C"`

func (b *OpsBinding) runMembers(ctx context.Context, tx *sql.Tx, tpl, v string) ([]CheckMember, error) {
	hostKey, steps, err := b.Select(ctx, tx, tpl, v, b.Revision)
	if err != nil || len(steps) == 0 {
		return nil, err
	}
	data, err := json.Marshal(steps)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, opsMembersSQL, b.Env, b.Run, string(data), b.ID, hostKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var members []CheckMember
	var total int
	for rows.Next() {
		var m CheckMember
		var proofs int
		if err := rows.Scan(&m.MemberID, &m.HostName, &m.NodeID, &m.Address, &proofs, &total); err != nil {
			return nil, err
		}
		if proofs != len(steps) || m.MemberID == "" || m.HostName == "" || m.NodeID == "" {
			return nil, nil
		}
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(members) != total {
		return nil, nil
	}
	return members, nil
}

// 命令按名称唯一且已排序。只绑定执行参数和引用的脚本，不绑定检查项、行号或保存时间。
func (b *OpsBinding) commandBinding(ctx context.Context, tx *sql.Tx, members []string, lock bool) (string, error) {
	commands := make([][]any, 0, len(b.Config.Commands))
	scripts := make([]string, 0, len(b.Config.Commands))
	for _, c := range b.Config.Commands {
		commands = append(commands, []any{c.CommandName, c.ScriptID, c.ExecUser, c.TimeoutSeconds, c.ParamMappings})
		scripts = append(scripts, c.ScriptID)
	}
	var registry json.RawMessage
	if len(scripts) > 0 {
		// 多条命令可以引用同一个脚本。按固定顺序锁定，每个脚本只核对一次正文，正文不出库。
		query := `SELECT coalesce(jsonb_object_agg(id,registration),'{}') FROM (
  SELECT id,jsonb_build_array(script_status,registry_revision,type,sha256,
    encode(sha256(convert_to(content,'UTF8')),'hex'),execute_user,param_rules) AS registration
  FROM ops_scripts WHERE appid=$1 AND id=ANY($2::text[]) ORDER BY id`
		if lock {
			query += " FOR SHARE"
		}
		if err := tx.QueryRowContext(ctx, query+") s", b.Env, pq.Array(scripts)).Scan(&registry); err != nil {
			return "", err
		}
	}
	data, err := json.Marshal([]any{"command", members, commands, registry})
	if err != nil {
		return "", err
	}
	return store.TokenDigest(string(data)), nil
}
