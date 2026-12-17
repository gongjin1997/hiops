package stack

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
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
	FromCatalog                  bool
	Env, App, ID, Actor, Confirm string
	Select                       func(context.Context, *sql.Tx, string, string, string, string, string) (string, map[string][2]string, error)
}

type CheckMember struct {
	MemberID string `json:"memberId"`
	HostName string `json:"hostName"`
	NodeID   string `json:"-"`
	Address  string `json:"-"`
}

type CommandTarget struct {
	MemberID string `json:"memberId" label:"成员编号"`
	HostName string `json:"hostName" label:"主机名"`
	Channel  string `json:"channel" label:"执行通道" enum:"agent,salt"`
	NodeID   string `json:"-"`
	Address  string `json:"-"`
}

const (
	modernSaltCommandUnavailableReason    = "现代堆栈暂仅支持全部已验证 Go Agent 成员，当前包含 Salt 通道或混合成员，整组运维命令不可用"
	modernUnboundCommandUnavailableReason = "无法确认堆栈全部成员与当前环境已绑定 Go Agent 节点及固定模板版本的归属，整组运维命令不可用"
)

type OpsBinding struct {
	CheckScope
	Legacy                   bool
	Doc                      contract.Document
	Config                   contract.StackOpsConfig
	Members                  []CheckMember
	Binding                  string
	CommandTargets           []CommandTarget
	CommandBinding           string
	CommandUnavailableReason string
	State                    CheckState
}

func sameScope(doc contract.Document, env, app string) bool {
	if alias, ok := doc["appid"]; ok && alias != app {
		return false
	}
	if doc["appId"] != app || app == "" || env == "" {
		return false
	}
	for _, key := range []string{"envId", "environmentId", "projectId"} {
		if v, ok := doc[key]; ok && v != "" && v != env {
			return false
		}
	}
	return true
}

func (s CheckScope) Read(ctx context.Context, tx *sql.Tx, lock bool) (*OpsBinding, error) {
	if s.ID == "" || s.Env == "" || s.App == "" {
		return nil, sql.ErrNoRows
	}
	var local bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM env_storages e JOIN pg_namespace n ON n.nspname=e.namespace
       WHERE e.environment_id=$1 AND e.namespace=current_schema() AND
         (SELECT count(*) FROM pg_class WHERE relnamespace=n.oid AND oid IN
          (to_regclass('deploy_stacks'),to_regclass('deploy_stack_entries'),to_regclass('deploy_stack_groups'),to_regclass('deploy_template_stack_checks'),
           to_regclass('deploy_template_stack_commands'),to_regclass('deploy_templates'),to_regclass('deploy_template_versions')))=7)`, s.Env).Scan(&local); err != nil {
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
	var modern, old []byte
	err := tx.QueryRowContext(ctx, `SELECT
     (SELECT payload-'parameters'-'run' FROM deploy_stacks WHERE family='dp_stack_v1' AND id=$1`+suffix+`),
     (SELECT payload FROM deploy_stack_entries WHERE id=$1`+suffix+`)`, s.ID).Scan(&modern, &old)
	if err != nil {
		return nil, err
	}
	if (len(old) > 0) == (len(modern) > 0) {
		return nil, sql.ErrNoRows
	}
	b := &OpsBinding{CheckScope: s, Legacy: len(old) > 0, Members: []CheckMember{}}
	raw := modern
	if b.Legacy {
		raw = old
	}
	b.Doc, err = contract.DecodeDocument(raw)
	if err != nil || !sameScope(b.Doc, s.Env, s.App) {
		return nil, sql.ErrNoRows
	}
	var template, version string
	if b.Legacy {
		if id, ok := b.Doc["stackId"]; ok && id != s.ID {
			return nil, sql.ErrNoRows
		}
		b.Doc["stackId"] = s.ID
		if s.FromCatalog {
			cmd, e := selectStackCommand(b.Doc, CatalogStatusName)
			if e != nil || !stackStatusCommand(b.Doc, cmd) {
				return nil, ErrCheckChanged
			}
		}
		template, version, err = stackTemplateIdentity(ctx, tx, s.Env, s.App, b.Doc)
		if err != nil {
			return nil, err
		}
		if template != "" && version != "" {
			if err = pinLegacyVersion(ctx, tx, s.Env, s.App, template, version); err != nil {
				var invalid contract.ModelError
				if errors.As(err, &invalid) {
					return nil, sql.ErrNoRows
				}
				return nil, err
			}
			b.Members, err = b.legacyMembers(ctx, tx)
		}
	} else {
		if s.FromCatalog || b.Doc["id"] != s.ID || b.Doc.String("runGroupId") != "" || b.Doc["members"] != nil {
			return nil, sql.ErrNoRows
		}
		template, _ = b.Doc["templateId"].(string)
		version, _ = b.Doc["templateVersion"].(string)
		if template == "" || version == "" {
			return nil, sql.ErrNoRows
		}
		b.Members, err = b.runMembers(ctx, tx, template, version)
	}
	if err != nil {
		return nil, err
	}
	if b.Members == nil {
		b.Members = []CheckMember{}
	}
	b.Config = contract.StackOpsConfig{TemplateID: template, TemplateVersion: version, Commands: []contract.StackOpsCommand{}, StatusChecks: []contract.StackOpsCheck{}}
	if template != "" && version != "" {
		if lock {
			if contract.ScriptTableExists(ctx, tx) {
				if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared(hashtextextended($1,0))`, "basic-script:"+s.App); err != nil {
					return nil, err
				}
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
	}
	if len(b.Members) > 0 {
		ids := []string{s.Env, s.App, s.ID, template, version, b.Doc.String("executionRunId"), b.Doc.String("templateRevision"), b.Doc.String("groupId")}
		for _, m := range b.Members {
			ids = append(ids, m.MemberID, m.NodeID, m.HostName, m.Address)
		}
		data, _ := json.Marshal([]any{ids, b.Config.StatusChecks})
		b.Binding = store.TokenDigest(string(data))
	}
	if !b.Legacy {
		if len(b.Members) > 0 {
			b.CommandTargets = make([]CommandTarget, len(b.Members))
			cmdIDs := []string{"stack-cmd-binding-v2", s.Env, s.App, s.ID, template, version, b.Doc.String("executionRunId"), b.Doc.String("templateRevision")}
			for i, m := range b.Members {
				b.CommandTargets[i] = CommandTarget{
					MemberID: m.MemberID,
					HostName: m.HostName,
					Channel:  "agent",
					NodeID:   m.NodeID,
					Address:  m.Address,
				}
				cmdIDs = append(cmdIDs, m.MemberID, m.NodeID, m.HostName, m.Address, "agent")
			}
			cmdSpecs, err := buildCommandBindingSnapshotTx(ctx, tx, s.App, b.Config.Commands, lock)
			if err != nil {
				return nil, err
			}
			cmdData, err := json.Marshal([]any{cmdIDs, cmdSpecs})
			if err != nil {
				return nil, err
			}
			b.CommandBinding = store.TokenDigest(string(cmdData))
			b.CommandUnavailableReason = ""
		} else {
			b.CommandTargets = []CommandTarget{}
			if b.CommandUnavailableReason == "" {
				b.CommandUnavailableReason = modernUnboundCommandUnavailableReason
			}
		}
	}
	if b.Doc["opsCheck"] != nil {
		data, _ := json.Marshal(b.Doc["opsCheck"])
		if json.Unmarshal(data, &b.State) != nil || b.State.Sequence < 0 {
			return nil, ErrCheckChanged
		}
	}
	return b, nil
}

// An old entry is a member, not a whole group. Its stored host and address
// must identify one current agent. A Salt-only member can still use commands.
func (b *OpsBinding) legacyMembers(ctx context.Context, tx *sql.Tx) ([]CheckMember, error) {
	host, addr := b.Doc.String("hostName"), b.Doc.String("hostIp")
	if host == "" || addr == "" {
		return nil, nil
	}
	var id string
	err := tx.QueryRowContext(ctx, `SELECT coalesce(min(n.id),'') FROM node_agents n WHERE n.project_id=$1 AND n.name=$2
        AND n.address=$3 AND n.disabled_at IS NULL AND n.retired_at IS NULL AND NOT EXISTS (
          SELECT FROM cmdb_inventory_assets a WHERE a.project_id=$1 AND a.node_id=n.id AND a.retired_at IS NOT NULL)
        HAVING count(*)=1`, b.Env, host, addr).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return []CheckMember{{MemberID: b.ID, HostName: host, Address: addr, NodeID: id}}, nil
}

// Only deployment steps from the pinned template may establish membership.
// A target key alone is not evidence: follow its final successful attempt
// through the kernel-created transport job back to its current node.
const opsMembersSQL = `SELECT t.id,t.target_key,n.id,coalesce(n.address,'')
 FROM exec_targets t JOIN exec_attempts a ON a.target_id=t.id AND a.step_id=t.step_id AND a.run_id=t.run_id
  AND a.attempt_no=t.attempt_count AND a.external_ref=t.external_ref AND a.status='succeeded'
 JOIN ops_basic_targets b ON t.external_ref='basic:'||$1||':'||b.id AND b.transport='agent'
  AND b.status='success' AND b.receipt->'success'='true'::jsonb AND b.node_name=t.target_key
 JOIN ops_basic_jobs j ON j.job=b.job AND j.kind='runscript' AND j.requester='execution-kernel'
  AND j.parameters->>'scriptDigest'=$5 AND a.idempotency_key<>''
  AND j.fingerprint=encode(sha256(convert_to('kernel:'||t.run_id||':'||t.step_id||':'||t.target_key||':'||a.idempotency_key,'UTF8')),'hex')
 JOIN ops_jobs o ON o.job_oid=b.job AND o.appid=$2 AND o.four_name=$3 AND o.created_by='execution-kernel'
 JOIN node_agents n ON n.id=b.node_id AND n.project_id=$1 AND n.name=b.node_name AND n.environment=b.environment
  AND coalesce(n.address,'')=b.address AND n.token_hash=b.credential_hash AND n.disabled_at IS NULL AND n.retired_at IS NULL
 WHERE t.run_id=$3 AND t.step_id=$4 AND t.target_kind='host' AND t.status='succeeded'
  AND NOT EXISTS(SELECT FROM cmdb_inventory_assets i WHERE i.project_id=$1 AND i.node_id=n.id AND i.retired_at IS NOT NULL)
 ORDER BY t.target_key COLLATE "C",t.id`

const opsSaltMemberProbeSQL = `SELECT EXISTS(
 SELECT 1
 FROM exec_targets t JOIN exec_attempts a ON a.target_id=t.id AND a.step_id=t.step_id AND a.run_id=t.run_id
  AND a.attempt_no=t.attempt_count AND a.external_ref=t.external_ref AND a.status='succeeded'
 JOIN ops_basic_targets b ON t.external_ref='basic:'||$1||':'||b.id AND b.transport='salt'
  AND b.status='success' AND b.receipt->'success'='true'::jsonb AND b.node_name=t.target_key
 JOIN ops_basic_jobs j ON j.job=b.job AND j.kind='runscript' AND j.requester='execution-kernel'
  AND j.parameters->>'scriptDigest'=$5 AND a.idempotency_key<>''
  AND j.fingerprint=encode(sha256(convert_to('kernel:'||t.run_id||':'||t.step_id||':'||t.target_key||':'||a.idempotency_key,'UTF8')),'hex')
 JOIN ops_jobs o ON o.job_oid=b.job AND o.appid=$2 AND o.four_name=$3 AND o.created_by='execution-kernel'
 WHERE t.run_id=$3 AND t.step_id=$4 AND t.target_kind='host' AND t.status='succeeded'
)`

func (b *OpsBinding) runMembers(ctx context.Context, tx *sql.Tx, tpl, v string) ([]CheckMember, error) {
	doc := b.Doc
	run, revision := doc.String("executionRunId"), doc.String("templateRevision")
	if run == "" || revision == "" || b.Select == nil {
		return nil, nil
	}
	var ready bool
	err := tx.QueryRowContext(ctx, `SELECT r.status IN ('succeeded','succeeded_with_warnings') FROM exec_runs r
       WHERE r.id=$1 AND r.env_id=$2 AND r.kind='template' AND r.source_ref=$3 AND r.actor=$6
       AND r.inputs_json=jsonb_build_object('templateId',$3::text,'templateVersion',$4::text,'templateRevision',$5::text)
       AND NOT EXISTS(SELECT FROM deploy_stacks WHERE family='dp_stack_v1' AND id<>$7 AND payload->>'executionRunId'=$1)`,
		run, b.Env, tpl, v, revision, doc.String("createdBy"), b.ID).Scan(&ready)
	if err != nil {
		return nil, err
	}
	if !ready {
		return nil, nil
	}
	hostKey, steps, err := b.Select(ctx, tx, b.Env, b.App, tpl, v, revision)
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
		spec := steps[key]
		var step, digest string
		var hosts []byte
		var count int
		err = tx.QueryRowContext(ctx, `SELECT s.id,s.input_json->>'scriptDigest',s.input_json->'hosts',
           (SELECT count(*) FROM exec_targets t WHERE t.step_id=s.id)
           FROM exec_steps s WHERE s.run_id=$1 AND s.step_key=$2 AND s.executor_type='script' AND s.status='succeeded'
           AND EXISTS(SELECT FROM deploy_stacks d WHERE d.family='dp_stack_v1' AND d.id=$6
             AND (NOT (d.payload->'parameters' ? $7) OR NOT (d.payload ? 'parameters')
               OR d.payload->'parameters'->>$7=array_to_string(ARRAY(SELECT jsonb_array_elements_text(s.input_json->'hosts')),',')))
           AND jsonb_typeof(s.input_json->'hosts')='array' AND s.input_json->>'scriptDigest' ~ '^[0-9a-f]{64}$'
           AND (s.input_json->>'scriptDigest'=$3 OR ($3='' AND EXISTS(
             SELECT FROM ops_scripts x WHERE x.appid=$4 AND x.id=$5 AND lower(x.sha256)=s.input_json->>'scriptDigest'
              AND x.script_name=s.input_json->>'scriptName')))`, run, key, spec[1], b.App, spec[0], b.ID, hostKey).Scan(&step, &digest, &hosts, &count)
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
		rows, err := tx.QueryContext(ctx, opsMembersSQL, b.Env, b.App, run, step, digest)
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
			var hasSalt bool
			if err := tx.QueryRowContext(ctx, opsSaltMemberProbeSQL, b.Env, b.App, run, step, digest).Scan(&hasSalt); err == nil && hasSalt {
				b.CommandUnavailableReason = modernSaltCommandUnavailableReason
			}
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

// Only a version recorded in the same application's model can be pinned
// when creating manual legacy groups and members.
func pinLegacyVersion(ctx context.Context, tx *sql.Tx, env, app, id, v string) error {
	var valid bool
	err := tx.QueryRowContext(ctx, `WITH candidates AS (
       SELECT payload AS parent,payload AS doc,true AS current FROM deploy_templates WHERE family='dp_appmodel_t' AND id=$2
       UNION ALL
       SELECT payload,doc,false FROM deploy_template_versions CROSS JOIN LATERAL jsonb_array_elements(
          CASE WHEN jsonb_typeof(payload->'versions')='array' THEN payload->'versions' ELSE '[]' END) x(doc) WHERE id=$2
     )
     SELECT count(*)>0 AND count(*) FILTER (WHERE NOT current)<=1
       AND bool_and(coalesce(parent->>'appId'=$1,false) AND NOT EXISTS(
          SELECT FROM (VALUES(parent),(doc)) parts(obj) CROSS JOIN
           (VALUES('appId',$1),('appid',$1),('templateId',$2),('amId',$2),('id',$2),
                  ('envId',$4),('environmentId',$4),('projectId',$4)) expect(k,v)
          WHERE coalesce(obj->>k,'') NOT IN ('',v)))
       AND bool_and(coalesce(nullif(doc->>'version',''),$3)=$3 AND coalesce(nullif(doc->>'amVersion',''),$3)=$3)
     FROM candidates WHERE doc->>'version'=$3 OR doc->>'amVersion'=$3`, app, id, v, env).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return contract.ModelError("无法核实所属模板版本")
	}
	return nil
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
	if contract.ScriptTableExists(ctx, tx) {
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
