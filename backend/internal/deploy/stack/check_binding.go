package stack

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"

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

func (s CheckScope) Read(ctx context.Context, tx *sql.Tx, lock bool) (*OpsBinding, error) {
	if s.ID == "" || s.Env == "" {
		return nil, sql.ErrNoRows
	}
	var local bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM env_storages WHERE environment_id=$1 AND namespace=current_schema())`, s.Env).Scan(&local); err != nil {
		return nil, err
	}
	if !local {
		return nil, sql.ErrNoRows
	}
	suffix := ""
	if lock {
		if err := contract.LockModelWrites(ctx, tx); err != nil {
			return nil, err
		}
		suffix = " FOR UPDATE"
	}
	// Stacks of a run group have no template of their own and no operations.
	b := &OpsBinding{CheckScope: s, Members: []CheckMember{}}
	var template, version, creator string
	var state []byte
	err := tx.QueryRowContext(ctx, `SELECT template_id,template_version,template_revision,execution_run_id,created_by,ops_check
 FROM deploy_stacks WHERE id=$1 AND template_id<>''`+suffix, s.ID).Scan(&template, &version, &b.Revision, &b.Run, &creator, &state)
	if err != nil {
		return nil, err
	}
	if state != nil {
		if err := json.Unmarshal(state, &b.State); err != nil {
			return nil, fmt.Errorf("读取堆栈 %s 的检查状态: %w", s.ID, err)
		}
	}
	b.Members, err = b.runMembers(ctx, tx, template, version, creator)
	if err != nil {
		return nil, err
	}
	if b.Members == nil {
		b.Members = []CheckMember{}
	}
	if lock {
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1,0))`, "basic-script:"+s.Env); err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, `SELECT id FROM deploy_template_stack_checks
               WHERE environment_id=$1 AND template_id=$2 AND template_version=$3 ORDER BY id FOR SHARE`, s.Env, template, version); err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, `SELECT id FROM deploy_template_stack_commands
               WHERE environment_id=$1 AND template_id=$2 AND template_version=$3 ORDER BY id FOR SHARE`, s.Env, template, version); err != nil {
			return nil, err
		}
	}
	b.Config, err = GetTemplateStackOpsTx(ctx, tx, s.Env, template, version)
	if err != nil {
		return nil, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(
         SELECT FROM deploy_template_stack_commands WHERE environment_id=$1 AND template_id=$2 AND template_version <>$3
         UNION ALL SELECT FROM deploy_template_stack_checks WHERE environment_id=$1 AND template_id=$2 AND template_version <>$3)`, s.Env, template, version).Scan(&b.Config.HasNewerOpsConfig); err != nil {
		return nil, err
	}
	if len(b.Members) > 0 {
		ids := []string{s.Env, s.ID, template, version, b.Run, b.Revision}
		for _, m := range b.Members {
			ids = append(ids, m.MemberID, m.NodeID, m.HostName, m.Address)
		}
		data, _ := json.Marshal([]any{ids, b.Config.StatusChecks})
		b.Binding = store.TokenDigest(string(data))
		b.CommandBinding, err = b.commandBinding(ctx, tx, ids, lock)
		if err != nil {
			return nil, err
		}
	} else {
		b.UnavailableReason = noMembers
	}
	return b, nil
}

// Only deployment steps from the pinned template may establish membership.
// A target key alone is not evidence: follow its final successful attempt
// through the kernel-created transport job back to its current node.
const opsMembersSQL = `SELECT t.id,t.target_key,n.id,coalesce(n.address,'')
 FROM exec_targets t JOIN exec_attempts a ON a.target_id=t.id AND a.step_id=t.step_id AND a.run_id=t.run_id
  AND a.attempt_no=t.attempt_count AND a.external_ref=t.external_ref AND a.status='succeeded'
 JOIN ops_job_targets b ON t.external_ref='basic:'||$1||':'||b.id
  AND b.status='success' AND b.receipt->'success'='true'::jsonb AND b.node_name=t.target_key
 JOIN ops_jobs j ON j.id=b.job AND j.kind='runscript' AND j.requester='execution-kernel'
  AND j.parameters->>'scriptDigest'=$4 AND a.idempotency_key<>''
  AND j.fingerprint=encode(sha256(convert_to('kernel:'||t.run_id||':'||t.step_id||':'||t.target_key||':'||a.idempotency_key,'UTF8')),'hex')
 AND j.app_id=$1 AND j.run_id=$2
 JOIN node_agents n ON n.id=b.node_id AND n.environment_id=$1 AND n.name=b.node_name
  AND coalesce(n.address,'')=b.address AND n.token_hash=b.credential_hash AND n.disabled_at IS NULL AND n.retired_at IS NULL
 WHERE t.run_id=$2 AND t.step_id=$3 AND t.target_kind='host' AND t.status='succeeded'
 ORDER BY t.target_key COLLATE "C",t.id`

func (b *OpsBinding) runMembers(ctx context.Context, tx *sql.Tx, tpl, v, creator string) ([]CheckMember, error) {
	if b.Select == nil {
		return nil, nil
	}
	var ready bool
	err := tx.QueryRowContext(ctx, `SELECT r.status IN ('succeeded','succeeded_with_warnings') FROM exec_runs r
       WHERE r.id=$1 AND r.environment_id=$2 AND r.kind='template' AND r.source_ref=$3 AND r.actor=$6
       AND r.inputs_json=jsonb_build_object('templateId',$3::text,'templateVersion',$4::text,'templateRevision',$5::text)`,
		b.Run, b.Env, tpl, v, b.Revision, creator).Scan(&ready)
	if err != nil {
		return nil, err
	}
	if !ready {
		return nil, nil
	}
	hostKey, steps, err := b.Select(ctx, tx, tpl, v, b.Revision)
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(steps))
	for k := range steps {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var members []CheckMember
	for _, key := range keys {
		digest := steps[key]
		var step string
		var hosts []byte
		var count int
		err = tx.QueryRowContext(ctx, `SELECT s.id,s.input_json->'hosts',
           (SELECT count(*) FROM exec_targets t WHERE t.step_id=s.id)
           FROM exec_steps s WHERE s.run_id=$1 AND s.step_key=$2 AND s.executor_type='script' AND s.status='succeeded'
           AND EXISTS(SELECT FROM deploy_stacks d WHERE d.id=$4
             AND (NOT d.parameters ? $5 OR d.parameters->>$5=array_to_string(ARRAY(SELECT jsonb_array_elements_text(s.input_json->'hosts')),',')))
           AND jsonb_typeof(s.input_json->'hosts')='array' AND s.input_json->>'scriptDigest' ~ '^[0-9a-f]{64}$'
           AND s.input_json->>'scriptDigest'=$3`, b.Run, key, digest, b.ID, hostKey).Scan(&step, &hosts, &count)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		var names []string
		if json.Unmarshal(hosts, &names) != nil || len(names) != count || count == 0 || count > 100 {
			return nil, nil
		}
		slices.Sort(names)
		rows, err := tx.QueryContext(ctx, opsMembersSQL, b.Env, b.Run, step, digest)
		if err != nil {
			return nil, err
		}
		found := []CheckMember{}
		for rows.Next() {
			var m CheckMember
			if err = rows.Scan(&m.MemberID, &m.HostName, &m.NodeID, &m.Address); err != nil {
				rows.Close()
				return nil, err
			}
			found = append(found, m)
		}
		rows.Close()
		if err = rows.Err(); err != nil {
			return nil, err
		}
		if len(found) != count || members != nil && len(members) != count {
			return nil, nil
		}
		for i, m := range found {
			if m.HostName != names[i] || m.HostName == "" || i > 0 && names[i] == names[i-1] || m.NodeID == "" || m.Address == "" ||
				members != nil && (m.NodeID != members[i].NodeID || m.HostName != members[i].HostName) {
				return nil, nil
			}
		}
		if members == nil {
			members = found
		}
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
