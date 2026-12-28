package stack

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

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
	Request                      *http.Request
	Env, App, ID, Actor, Confirm string
	Select                       func(ctx context.Context, tx *sql.Tx, template, version, revision string) (string, map[string]string, error)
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
	if s.ID == "" || s.Env == "" || s.App == "" {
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
	b.Config = contract.StackOpsConfig{TemplateID: template, TemplateVersion: version, Commands: []contract.StackOpsCommand{}, StatusChecks: []contract.StackOpsCheck{}}
	if lock {
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1,0))`, "basic-script:"+s.App); err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, `SELECT id FROM deploy_template_stack_checks
               WHERE app_id=$1 AND template_id=$2 AND template_version=$3 ORDER BY id FOR SHARE`, s.App, template, version); err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, `SELECT id FROM deploy_template_stack_commands
               WHERE app_id=$1 AND template_id=$2 AND template_version=$3 ORDER BY id FOR SHARE`, s.App, template, version); err != nil {
			return nil, err
		}
	}
	b.Config, err = GetTemplateStackOpsTx(ctx, tx, s.App, template, version)
	if err != nil {
		return nil, err
	}
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(
         SELECT FROM deploy_template_stack_commands WHERE app_id=$1 AND template_id=$2 AND template_version NOT IN ('',$3)
         UNION ALL SELECT FROM deploy_template_stack_checks WHERE app_id=$1 AND template_id=$2 AND template_version NOT IN ('',$3))`, s.App, template, version).Scan(&b.Config.HasNewerOpsConfig); err != nil {
		return nil, err
	}
	if len(b.Members) > 0 {
		ids := []string{s.Env, s.App, s.ID, template, version, b.Run, b.Revision}
		for _, m := range b.Members {
			ids = append(ids, m.MemberID, m.NodeID, m.HostName, m.Address)
		}
		data, _ := json.Marshal([]any{ids, b.Config.StatusChecks})
		b.Binding = store.TokenDigest(string(data))
		cmdSpecs, err := buildCommandBindingSnapshotTx(ctx, tx, s.App, b.Config.Commands, lock)
		if err != nil {
			return nil, err
		}
		data, err = json.Marshal([]any{append([]string{"command"}, ids...), cmdSpecs})
		if err != nil {
			return nil, err
		}
		b.CommandBinding = store.TokenDigest(string(data))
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
 JOIN ops_basic_targets b ON t.external_ref='basic:'||$1||':'||b.id
  AND b.status='success' AND b.receipt->'success'='true'::jsonb AND b.node_name=t.target_key
 JOIN ops_basic_jobs j ON j.job=b.job AND j.kind='runscript' AND j.requester='execution-kernel'
  AND j.parameters->>'scriptDigest'=$5 AND a.idempotency_key<>''
  AND j.fingerprint=encode(sha256(convert_to('kernel:'||t.run_id||':'||t.step_id||':'||t.target_key||':'||a.idempotency_key,'UTF8')),'hex')
 JOIN ops_jobs o ON o.job_oid=b.job AND o.appid=$2 AND o.four_name=$3 AND o.created_by='execution-kernel'
 JOIN node_agents n ON n.id=b.node_id AND n.environment_id=$1 AND n.name=b.node_name
  AND coalesce(n.address,'')=b.address AND n.token_hash=b.credential_hash AND n.disabled_at IS NULL AND n.retired_at IS NULL
 WHERE t.run_id=$3 AND t.step_id=$4 AND t.target_kind='host' AND t.status='succeeded'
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
		rows, err := tx.QueryContext(ctx, opsMembersSQL, b.Env, b.App, b.Run, step, digest)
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

// commandBindingEntry captures only the execution-relevant semantic fields of a
// template stack command and its referenced registered script. Ephemeral row IDs,
// timestamps, and independent statusChecks are deliberately excluded so editing
// statusChecks (which rewrites table rows on save) never invalidates commandBinding,
// while any semantic command or script drift does.
type commandBindingEntry struct {
	CommandName     string            `json:"commandName"`
	ScriptID        string            `json:"scriptId"`
	ExecUser        string            `json:"execUser"`
	TimeoutSeconds  int               `json:"timeoutSeconds"`
	ParamMappings   map[string]string `json:"paramMappings"`
	ScriptExists    bool              `json:"scriptExists"`
	ScriptStatus    string            `json:"scriptStatus"`
	ScriptRevision  int64             `json:"scriptRevision"`
	ScriptType      string            `json:"scriptType"`
	ScriptDigest    string            `json:"scriptDigest"`
	ContentDigest   string            `json:"contentDigest"`
	ScriptExecUser  string            `json:"scriptExecUser"`
	ScriptParamRule string            `json:"scriptParamRule"`
}

type commandScriptSnapshot struct {
	exists       bool
	status       string
	revision     int64
	scriptType   string
	storedDigest string
	actualDigest string
	execUser     string
	paramRules   string
}

func canonicalParamRules(raw []byte) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return "{}"
	}
	var parsed map[string]string
	if json.Unmarshal(raw, &parsed) == nil && parsed != nil {
		if norm, err := json.Marshal(parsed); err == nil {
			return string(norm)
		}
	}
	return trimmed
}

func buildCommandBindingSnapshotTx(ctx context.Context, tx *sql.Tx, app string, commands []contract.StackOpsCommand, lock bool) ([]commandBindingEntry, error) {
	if len(commands) == 0 {
		return []commandBindingEntry{}, nil
	}
	uniqueScripts := make([]string, 0, len(commands))
	seen := make(map[string]bool, len(commands))
	for _, c := range commands {
		sid := strings.TrimSpace(c.ScriptID)
		if sid != "" && !seen[sid] {
			seen[sid] = true
			uniqueScripts = append(uniqueScripts, sid)
		}
	}
	slices.Sort(uniqueScripts)

	scripts := make(map[string]commandScriptSnapshot, len(uniqueScripts))
	suffix := ""
	if lock {
		suffix = " FOR SHARE"
	}
	q := `SELECT coalesce(script_status,''), coalesce(registry_revision,0),
			lower(trim(coalesce(type,'shell'))), lower(trim(coalesce(sha256,''))),
			coalesce(content,''), coalesce(execute_user,''), coalesce(param_rules,'{}'::jsonb)
			FROM ops_scripts WHERE appid=$1 AND id=$2` + suffix
	for _, sid := range uniqueScripts {
		var (
			rawStatus, scriptType, storedDigest, content, execUser string
			rev                                                    int64
			paramRulesRaw                                          []byte
		)
		err := tx.QueryRowContext(ctx, q, app, sid).Scan(
			&rawStatus, &rev, &scriptType, &storedDigest, &content, &execUser, &paramRulesRaw,
		)
		if errors.Is(err, sql.ErrNoRows) {
			scripts[sid] = commandScriptSnapshot{exists: false, status: "missing"}
			continue
		}
		if err != nil {
			return nil, err
		}
		if scriptType == "" {
			scriptType = "shell"
		}
		sum := sha256.Sum256([]byte(content))
		scripts[sid] = commandScriptSnapshot{
			exists:       true,
			status:       normalizeStackScriptStatus(rawStatus),
			revision:     rev,
			scriptType:   scriptType,
			storedDigest: storedDigest,
			actualDigest: hex.EncodeToString(sum[:]),
			execUser:     strings.TrimSpace(execUser),
			paramRules:   canonicalParamRules(paramRulesRaw),
		}
	}

	entries := make([]commandBindingEntry, 0, len(commands))
	for _, c := range commands {
		sid := strings.TrimSpace(c.ScriptID)
		timeout := c.TimeoutSeconds
		if timeout <= 0 {
			timeout = 300
		}
		mappings := make(map[string]string, len(c.ParamMappings))
		for k, v := range c.ParamMappings {
			mappings[k] = v
		}
		snap := scripts[sid]
		entries = append(entries, commandBindingEntry{
			CommandName:     strings.TrimSpace(c.CommandName),
			ScriptID:        sid,
			ExecUser:        strings.TrimSpace(c.ExecUser),
			TimeoutSeconds:  timeout,
			ParamMappings:   mappings,
			ScriptExists:    snap.exists,
			ScriptStatus:    snap.status,
			ScriptRevision:  snap.revision,
			ScriptType:      snap.scriptType,
			ScriptDigest:    snap.storedDigest,
			ContentDigest:   snap.actualDigest,
			ScriptExecUser:  snap.execUser,
			ScriptParamRule: snap.paramRules,
		})
	}
	slices.SortFunc(entries, func(a, b commandBindingEntry) int {
		if a.CommandName != b.CommandName {
			return strings.Compare(a.CommandName, b.CommandName)
		}
		return strings.Compare(a.ScriptID, b.ScriptID)
	})
	return entries, nil
}
