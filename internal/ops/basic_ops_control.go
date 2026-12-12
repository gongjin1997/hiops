package ops

import (
	"context"
	"crypto/sha256"
	"database/sql"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"hiops/internal/agentproto"
	"hiops/internal/approval"
	auditpkg "hiops/internal/audit"
	"hiops/internal/delivery/wire"
	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/release"
	"hiops/internal/software"
	"hiops/internal/store"
)

//go:embed basic_operations.sql
var basicNodeOperationsSchema string

type basicServer struct {
	HostName string `json:"hostName"`
	Address  string `json:"ip1"`
}

type basicParameters struct {
	Mode        string                 `json:"mode,omitempty"`
	Group       string                 `json:"group,omitempty"`
	Name        string                 `json:"fileName,omitempty"`
	Destination string                 `json:"destFile,omitempty"`
	Replace     *bool                  `json:"replace,omitempty"`
	Source      string                 `json:"source,omitempty"`
	Package     string                 `json:"packageID,omitempty"`
	Path        string                 `json:"fileUrl,omitempty"`
	ScriptType  string                 `json:"scriptType,omitempty"`
	Script      string                 `json:"script,omitempty"`
	Parameters  []basicScriptParameter `json:"parameter,omitempty"`
}

type basicScriptParameter struct {
	Key         string `json:"key"`
	Value       string `json:"value"`
	Description string `json:"desc,omitempty"`
}

type basicJobInput struct {
	Name       string          `json:"jobName"`
	Type       string          `json:"taskExeType"`
	Mode       *int            `json:"jobType"`
	Timeout    int             `json:"timeout"`
	Servers    []basicServer   `json:"serverList"`
	User       string          `json:"executeUser"`
	ApplyType  int             `json:"applyType"`
	Reference  string          `json:"fourName"`
	AgentTag   int             `json:"agentTag"`
	Parameters basicParameters `json:"jobParameters"`
}

// Original forms submit both JSON numbers and decimal strings (including applyType="0").
func (in *basicJobInput) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for _, k := range []string{"jobType", "timeout", "applyType", "agentTag"} {
		raw := fields[k]
		if len(raw) > 0 && raw[0] == '"' {
			var s string
			if err := json.Unmarshal(raw, &s); err != nil {
				return err
			}
			v, err := strconv.ParseInt(s, 10, 32)
			if err != nil {
				return err
			}
			fields[k] = json.RawMessage(strconv.FormatInt(v, 10))
		}
	}
	normalized, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	type plain basicJobInput
	return json.Unmarshal(normalized, (*plain)(in))
}

var basicName = regexp.MustCompile(`^[\p{Han}a-zA-Z0-9._-]+$`)
var basicIdentity = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
var basicDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func BasicInvalid(message string) error { return &httpx.ReleaseError{Status: 422, Message: message} }

func basicControlResponse(w http.ResponseWriter, r *http.Request, value any, err error) {
	if err == nil {
		wire.Write(w, r, wire.Response{Code: "200", Message: "SUCCESS", Data: value})
		return
	}
	var problem *httpx.ReleaseError
	if errors.As(err, &problem) && problem.Status == 422 {
		wire.Write(w, r, wire.Response{Code: "201", Message: problem.Message})
		return
	}
	httpx.ChangeHTTP(w, err)
}

func (s *Service) RegisterBasicJobs(m *http.ServeMux) {
	m.Handle("GET "+httpx.LegacyPrefix+"/opsSalt/api/salt/downLoadMasterFile", s.LegacyAccess(http.HandlerFunc(s.downloadBasicObservation)))
	for _, kind := range []string{"sendfile", "pushfile", "runscript"} {
		h := s.LegacyAccess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var input basicJobInput
			if e := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20)).Decode(&input); e != nil {
				basicControlResponse(w, r, nil, BasicInvalid("作业请求格式错误"))
				return
			}
			job, e := s.startBasicJob(r, kind, input)
			basicControlResponse(w, r, job, e)
		}))
		m.Handle("POST "+httpx.LegacyPrefix+"/foundation/api/basicom/"+kind+"/start", h)
	}
}

func (s *Service) downloadBasicObservation(w http.ResponseWriter, r *http.Request) {
	host, filename := r.URL.Query().Get("hostName"), r.URL.Query().Get("targetFile")
	if !release.CatalogString(host, 128) || !agentproto.ValidOperationPath(filename) {
		basicControlResponse(w, r, nil, BasicInvalid("主机或收集路径无效"))
		return
	}
	var location string
	err := s.DB.QueryRowContext(r.Context(), `SELECT t.receipt->>'message' FROM ops_basic_targets t JOIN ops_basic_jobs j ON j.job=t.job
 WHERE t.node_name=$2 AND j.kind='pushfile' AND j.parameters->>'path'=$3 AND t.status='success' AND (
  (t.transport='agent' AND EXISTS(SELECT 1 FROM node_agents n WHERE n.id=t.node_id AND n.project_id=$1
   AND n.name=t.node_name AND n.address=t.address AND n.environment=t.environment AND n.token_hash=t.credential_hash AND n.disabled_at IS NULL))
  OR
  (t.transport='salt' AND EXISTS(SELECT 1 FROM node_basic_salt_ops o
   JOIN node_salt_minion_bindings b ON b.app_id=o.app_id AND b.asset_id=o.asset_id AND b.grant_id=o.grant_id AND b.master_id=o.master_id
   JOIN node_salt_masters m ON m.id=b.master_id AND m.revision=o.master_revision
   WHERE o.target=t.id AND o.app_id=$4 AND o.kind='pushfile'))
 )
 ORDER BY t.finished_at DESC,t.id LIMIT 1`, s.LegacyProject(), host, filename, s.LegacyAppID()).Scan(&location)
	if errors.Is(err, sql.ErrNoRows) {
		basicControlResponse(w, r, nil, BasicInvalid("当前环境没有该主机文件的已确认回执"))
		return
	}
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	software.ServeFile(w, r, s.DB, location)
}

func validateBasicJob(in *basicJobInput) error {
	if !basicName.MatchString(in.Name) || utf8.RuneCountInString(in.Name) > 32 || !basicIdentity.MatchString(in.Type) || len(in.Type) > 32 ||
		in.Mode == nil || (*in.Mode != 0 && *in.Mode != 1) || len(in.Servers) == 0 || len(in.Servers) > 32 {
		return BasicInvalid("请核对作业名称、执行类型及目标机器列表")
	}
	if in.Timeout == 0 {
		in.Timeout = 300
	}
	if in.Timeout < 100 || in.Timeout > 9999 || len(in.User) > 32 || in.User != "" && !basicIdentity.MatchString(in.User) ||
		in.ApplyType < 0 || in.ApplyType > 3 || in.AgentTag < 0 || in.AgentTag > 1 || len(in.Reference) > 50 || in.Reference != "" && !basicIdentity.MatchString(in.Reference) {
		return BasicInvalid("作业超时时间、执行用户或申请信息无效")
	}
	names := make(map[string]bool)
	for _, server := range in.Servers {
		if !release.CatalogString(server.HostName, 128) || !release.CatalogString(server.Address, 512) || names[server.HostName] {
			return BasicInvalid("主机名称、地址无效或重复")
		}
		names[server.HostName] = true
	}
	return nil
}

func (s *Service) startBasicJob(r *http.Request, kind string, in basicJobInput) (string, error) {
	if e := validateBasicJob(&in); e != nil {
		return "", e
	}
	key := r.Header.Get("Idempotency-Key")
	if len(key) > 256 {
		return "", BasicInvalid("幂等标识过长")
	}
	ctx := r.Context()
	project, app, actor := s.LegacyProject(), s.LegacyAppID(), r.Header.Get("userid")
	payload, e := json.Marshal(in)
	if e != nil {
		return "", e
	}
	sum := sha256.Sum256(append([]byte(kind+"\x00"), payload...))
	fingerprint := hex.EncodeToString(sum[:])
	tx, e := s.DB.BeginTx(ctx, nil)
	if e != nil {
		return "", e
	}
	defer tx.Rollback()
	if e = store.LockReleaseProject(ctx, tx, project); e != nil {
		return "", e
	}
	var isAdmin bool
	var role string
	e = tx.QueryRowContext(ctx, `SELECT u.is_admin, coalesce(m.role,'')
 FROM iam_users u LEFT JOIN iam_memberships m ON m.project_id=$1 AND m.user_id=u.id
 WHERE u.id=$2 AND u.account_status='active'`, project, actor).Scan(&isAdmin, &role)
	if errors.Is(e, sql.ErrNoRows) || e == nil && !isAdmin && store.RoleRanks[role] < store.RoleRanks["operator"] {
		return "", &httpx.ReleaseError{Status: 403, Message: "需要当前环境的操作权限"}
	}
	if e != nil {
		return "", e
	}
	if key != "" {
		var prior, priorFingerprint, priorApp string
		e = tx.QueryRowContext(ctx, `SELECT j.job,j.fingerprint,coalesce(o.appid,'')
 FROM ops_basic_jobs j JOIN ops_jobs o ON o.job_oid=j.job WHERE j.requester=$1 AND j.request_key=$2`, actor, key).
			Scan(&prior, &priorFingerprint, &priorApp)
		if e == nil {
			if priorFingerprint != fingerprint || kind == "sendfile" && priorApp != app {
				return "", httpx.ReleaseConflict("相同幂等标识对应不同作业")
			}
			return prior, nil
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return "", e
		}
	}
	operation := map[string]string{"sendfile": approval.RiskSendFile, "pushfile": approval.RiskPushFile, "runscript": approval.RiskRunScript}[kind]
	if e = approval.CheckOperationRisk(r, tx, actor, project, operation, app); e != nil {
		return "", e
	}
	id := store.UID()
	if _, e = tx.ExecContext(ctx, `INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,four_name,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,$2,$3,$4,'running',$5,$6,$7,$8,$9,$9,clock_timestamp(),clock_timestamp(),clock_timestamp())`, id, in.Name, app, in.Type, string(payload), in.Timeout, in.ApplyType, in.Reference, actor); e != nil {
		return "", e
	}
	var work agentproto.OperationWork
	work.User = in.User
	work.Timeout = in.Timeout
	blobPath, e := s.basicWorkParameters(ctx, tx, app, actor, kind, in.Parameters, &work)
	if e != nil {
		return "", e
	}
	params, e := json.Marshal(work)
	if e != nil {
		return "", e
	}
	if _, e = tx.ExecContext(ctx, `INSERT INTO ops_basic_jobs(job,kind,parameters,requester,request_key,fingerprint,deadline)
 VALUES($1,$2,$3,$4,nullif($5,''),$6,clock_timestamp()+make_interval(secs=>$7))`, id, kind, string(params), actor, key, fingerprint, in.Timeout); e != nil {
		return "", e
	}
	if blobPath != "" {
		result, e := tx.ExecContext(ctx, `UPDATE ops_basic_jobs j SET payload=f.contents,size_bytes=octet_length(f.contents),digest=encode(f.sha256,'hex')
 FROM software_transfer_files f JOIN software_artifacts catalog ON catalog.id=$4 AND catalog.artifact_type <> 'software_version' AND catalog.app_id=f.appid
 WHERE j.job=$1 AND f.appid=$2 AND f.pathname=$3
 AND (coalesce(catalog.digest,'')='' OR lower(catalog.digest)=md5(f.contents) OR lower(catalog.digest)=encode(sha256(f.contents),'hex'))
 AND (catalog.size_bytes <= 0 OR catalog.size_bytes=octet_length(f.contents))`, id, app, blobPath, in.Parameters.Package)
		if e != nil {
			return "", e
		}
		n, e := result.RowsAffected()
		if e != nil {
			return "", e
		}
		if n != 1 {
			return "", BasicInvalid("文件内容不可用")
		}
	}
	if _, e = s.DispatchBasicJobTx(ctx, tx, project, app, actor, id, kind, in, work, in.AgentTag == 0); e != nil {
		return "", e
	}
	if _, e = tx.ExecContext(ctx, `INSERT INTO ops_job_logs(id,job_oid,running_log,created_date,created_by)
 VALUES($1,$1,jsonb_build_array(jsonb_build_object('taskType','start','message','作业已登记','time',to_char(clock_timestamp(),'YYYY-MM-DD HH24:MI:SS')))::text,clock_timestamp(),$2)`, id, actor); e != nil {
		return "", e
	}
	if e = auditpkg.Record(ctx, tx, project, actor, operation, id); e != nil {
		return "", e
	}
	return id, tx.Commit()
}

func (s *Service) basicWorkParameters(ctx context.Context, tx *sql.Tx, app, user, kind string, p basicParameters, work *agentproto.OperationWork) (string, error) {
	switch kind {
	case "pushfile":
		if !agentproto.ValidOperationPath(p.Path) {
			return "", BasicInvalid("收集文件路径无效")
		}
		work.Path = p.Path
	case "runscript":
		if e := CheckBasicScriptRules(ctx, tx, p.Script); e != nil {
			return "", e
		}
		kind := strings.ToLower(p.ScriptType)
		if len(p.Script) == 0 || len(p.Script) > 64<<10 || kind != "shell" && kind != "sh" && kind != "python" && kind != "python3" || len(p.Parameters) > 64 {
			return "", BasicInvalid("脚本类型、内容或参数无效")
		}
		if len(p.Parameters) == 0 && (kind == "shell" || kind == "sh") {
			switch strings.TrimSpace(p.Script) {
			case "hostname", "uptime", "uname -s", "uname -m":
				work.Check = strings.TrimSpace(p.Script)
				return "", nil
			}
		}
		var scriptName, storedSha string
		var rawStatus sql.NullString
		e := tx.QueryRowContext(ctx, "SELECT coalesce(script_name,''), script_status, coalesce(sha256,'') FROM ops_scripts WHERE appid=$1 AND lower(type)=$2 AND content=$3 ORDER BY created_date DESC NULLS LAST LIMIT 1", app, kind, p.Script).Scan(&scriptName, &rawStatus, &storedSha)
		if errors.Is(e, sql.ErrNoRows) {
			return "", BasicInvalid("当前环境的脚本仓库未登记该脚本，请前往「运维作业 › 脚本仓库」新建并提交批准后再试")
		}
		if e != nil {
			return "", e
		}
		if st := NormalizeScriptStatus(rawStatus.String); st != ScriptStatusApproved {
			return "", BasicInvalid("脚本「" + scriptName + "」当前状态为「" + ScriptStatusLabel(st) + "」，尚未批准，请前往「运维作业 › 脚本仓库」提交并完成批准后再试")
		}
		scriptDigest := release.ReleaseHash([]byte(p.Script))
		if !strings.EqualFold(strings.TrimSpace(storedSha), scriptDigest) {
			return "", BasicInvalid("脚本「" + scriptName + "」内容与批准时不一致，已禁止执行，请前往「运维作业 › 脚本仓库」重新审阅并批准后再试")
		}
		work.ScriptType = kind
		work.ScriptDigest = scriptDigest
		work.Parameters = make(map[string]string, len(p.Parameters))
		for _, v := range p.Parameters {
			if len(v.Key) > 64 || !basicIdentity.MatchString(v.Key) || len(v.Value) == 0 || len(v.Value) > 2048 || strings.ContainsRune(v.Value, '\x00') {
				return "", BasicInvalid("脚本参数无效")
			}
			if _, exists := work.Parameters[v.Key]; exists {
				return "", BasicInvalid("脚本参数重复")
			}
			work.Parameters[v.Key] = v.Value
		}
	case "sendfile":
		mode, e := strconv.ParseUint(p.Mode, 8, 32)
		if e != nil || mode > 0777 || p.Replace == nil || !basicName.MatchString(p.Name) || !basicIdentity.MatchString(p.Package) || len(p.Package) > 128 || p.Group != "" && !basicIdentity.MatchString(p.Group) {
			return "", BasicInvalid("分发文件、权限或来源参数无效")
		}
		var name, objectKey string
		e = tx.QueryRowContext(ctx, "SELECT filename,storage_location FROM software_artifacts WHERE id=$1 AND artifact_type <> 'software_version' AND app_id=$2 AND lower(source)=lower($3)", p.Package, app, p.Source).Scan(&name, &objectKey)
		if errors.Is(e, sql.ErrNoRows) {
			return "", BasicInvalid("当前环境没有登记该源文件")
		}
		if e != nil {
			return "", e
		}
		if !basicName.MatchString(name) || name != p.Name {
			return "", BasicInvalid("文件名称与登记记录不符")
		}
		dest := p.Destination
		if strings.HasSuffix(dest, "/") {
			dest = strings.TrimSuffix(dest, "/")
		}
		if dest != "" && !agentproto.ValidOperationPath(dest) {
			return "", BasicInvalid("目标目录无效")
		}
		if !strings.Contains(p.Destination, ".") {
			dest = path.Join(dest, name)
		}
		if !agentproto.ValidOperationPath(dest) {
			return "", BasicInvalid("目标文件路径无效")
		}
		work.Path, work.Backup, work.Mode, work.Group = dest, *p.Replace, uint32(mode), p.Group
		logical := "/" + strings.TrimPrefix(objectKey, "/")
		if !agentproto.ValidOperationPath(logical) {
			return "", BasicInvalid("源存储路径无效")
		}
		var exists bool
		if e = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM software_transfer_files WHERE appid=$1 AND pathname=$2)", app, logical).Scan(&exists); e != nil {
			return "", e
		}
		if exists {
			return logical, nil
		}
		storage := s.Storage.WithTx(tx)
		if !storage.Configured() || storage.DefaultBucket == "" {
			return "", BasicInvalid("当前环境没有该文件内容或已登记的对象存储")
		}
		body, n, e := storage.OpenObject(ctx, storage.DefaultBucket, strings.TrimPrefix(logical, "/"))
		if e != nil {
			return "", BasicInvalid("环境仓库读取文件失败")
		}
		defer body.Close()
		if e = software.SaveStream(ctx, tx, app, user, logical, body, n); e != nil {
			return "", BasicInvalid("源文件未完整读取")
		}
		return logical, nil
	}
	return "", nil
}

func CheckBasicScriptRules(ctx context.Context, tx *sql.Tx, script string) error {
	_, err := basicScriptRuleDigest(ctx, tx, &script)
	return err
}

func basicScriptRuleDigest(ctx context.Context, tx *sql.Tx, script *string) (string, error) {
	rules, err := exec.ReadScriptRules(ctx, tx)
	if err != nil {
		return "", err
	}
	digest, err := rules.Check(script)
	if err != nil {
		return "", BasicInvalid(err.Error())
	}
	return digest, nil
}

type basicTargetPlan struct {
	server                              basicServer
	nodeID, environment, credentialHash string
	transport                           string
	salt                                basicSaltTargetPlan
	saltOp                              basicSaltOpPlan
}

func ResolveBasicNativeTargets(ctx context.Context, tx *sql.Tx, project string, servers []basicServer, allowSalt bool) ([]basicTargetPlan, error) {
	input := make([]exec.Target, len(servers))
	for i, server := range servers {
		input[i] = exec.Target{
			HostName:    server.HostName,
			Address:     server.Address,
			Environment: project,
		}
	}
	resolved, err := exec.ResolveHostChannelsTx(ctx, tx, project, input, allowSalt)
	if err != nil {
		if errors.Is(err, exec.ErrHostRetired) {
			return nil, BasicInvalid("目标主机已退役，不能作为运维作业或部署目标")
		}
		if errors.Is(err, exec.ErrHostUnregistered) {
			return nil, BasicInvalid("目标主机未唯一登记在当前环境")
		}
		return nil, err
	}
	targets := make([]basicTargetPlan, len(resolved))
	for i, item := range resolved {
		targets[i] = basicTargetPlan{
			server:         basicServer{HostName: item.HostName, Address: item.Address},
			nodeID:         item.NodeID,
			environment:    item.NodeEnvironment,
			credentialHash: item.CredentialHash,
			transport:      string(item.Channel),
		}
	}
	return targets, nil
}

func basicExecWorkKind(kind string) exec.WorkKind {
	switch kind {
	case "sendfile":
		return exec.WorkFile
	case "pushfile":
		return exec.WorkCollect
	default:
		return exec.WorkScript
	}
}

// DispatchBasicJobTx routes a basic ops / template / stack job batch through the
// unified internal/exec TxRouter, supporting mixed Go Agent and Salt targets in
// a single batch without callers choosing channels.
func (s *Service) DispatchBasicJobTx(ctx context.Context, tx *sql.Tx, project, app, actor, job, kind string, in basicJobInput, work agentproto.OperationWork, allowSalt bool) ([]exec.Receipt, error) {
	mode := 0
	if in.Mode != nil {
		mode = *in.Mode
	}
	parent := store.UID()
	createTask := func(id, previous, taskType, state string, order int) error {
		_, e := tx.ExecContext(ctx, `INSERT INTO ops_tasks(id,job_oid,status,task_type,order_by_task,parent_oid,timeout_second,created_date)
 VALUES($1,$2,$3,$4,$5,nullif($6,''),$7,clock_timestamp())`, id, job, state, taskType, order, previous, in.Timeout)
		return e
	}
	if e := createTask(parent, "", "start", "success", 0); e != nil {
		return nil, e
	}
	targets := make([]exec.Target, len(in.Servers))
	order := 0
	for i, server := range in.Servers {
		if i == 0 || mode == 1 {
			next := store.UID()
			order += i + 1
			if err := createTask(next, parent, in.Type, "new", order); err != nil {
				return nil, err
			}
			parent = next
		}
		targets[i] = exec.Target{
			HostName:    server.HostName,
			Address:     server.Address,
			Environment: project,
			Metadata: map[string]string{
				"task_id": parent,
				"ordinal": strconv.Itoa(order),
			},
		}
	}
	if e := createTask(store.UID(), parent, "end", "new", order+1); e != nil {
		return nil, e
	}

	router := exec.TxRouter{
		Resolve: func(ctx context.Context, tx *sql.Tx, tgts []exec.Target, w exec.Work) ([]exec.Target, error) {
			resolved, err := exec.ResolveHostChannelsTx(ctx, tx, w.Environment, tgts, w.AllowSalt)
			if errors.Is(err, exec.ErrHostRetired) {
				return nil, BasicInvalid("目标主机已退役，不能作为运维作业或部署目标")
			}
			if errors.Is(err, exec.ErrHostUnregistered) {
				return nil, BasicInvalid("目标主机未唯一登记在当前环境")
			}
			return resolved, err
		},
		Agent: func(ctx context.Context, tx *sql.Tx, tgts []exec.Target, w exec.Work) ([]exec.Receipt, error) {
			if kind == "runscript" && work.ScriptDigest != "" && scriptRegistryColumnsExist(ctx, tx) {
				if err := verifyAgentTargetsScriptSyncedTx(ctx, tx, app, work.ScriptDigest, tgts); err != nil {
					return nil, err
				}
			}
			receipts := make([]exec.Receipt, len(tgts))
			for i, tgt := range tgts {
				taskID := tgt.Metadata["task_id"]
				ord, _ := strconv.Atoi(tgt.Metadata["ordinal"])
				if _, err := tx.ExecContext(ctx, "INSERT INTO ops_task_hosts(task_oid,host_name) VALUES($1,$2)", taskID, tgt.HostName); err != nil {
					return nil, err
				}
				targetID := store.UID()
				if _, err := tx.ExecContext(ctx, `INSERT INTO ops_basic_targets
 (id,job,task,node_id,node_name,address,environment,credential_hash,ordinal,status,transport)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'queued','agent')`, targetID, w.ID, taskID, tgt.NodeID, tgt.HostName, tgt.Address, tgt.NodeEnvironment, tgt.CredentialHash, ord); err != nil {
					return nil, err
				}
				receipts[i] = exec.Receipt{
					HostID:   tgt.NodeID,
					HostName: tgt.HostName,
					Address:  tgt.Address,
					Channel:  exec.ChannelAgent,
					TargetID: targetID,
					JobID:    w.ID,
					Status:   "queued",
				}
			}
			return receipts, nil
		},
		Salt: func(ctx context.Context, tx *sql.Tx, tgts []exec.Target, w exec.Work) ([]exec.Receipt, error) {
			plans := make([]basicTargetPlan, len(tgts))
			for i, tgt := range tgts {
				plans[i] = basicTargetPlan{
					server:      basicServer{HostName: tgt.HostName, Address: tgt.Address},
					environment: tgt.NodeEnvironment,
					transport:   string(exec.ChannelSalt),
				}
			}
			if kind == "sendfile" {
				if err := s.ResolveBasicSaltTargets(ctx, tx, w.Actor, w.ID, work, plans); err != nil {
					return nil, err
				}
			} else {
				if err := s.ResolveBasicSaltOps(ctx, tx, w.Actor, kind, work, plans); err != nil {
					return nil, err
				}
			}
			receipts := make([]exec.Receipt, len(tgts))
			for i, tgt := range tgts {
				taskID := tgt.Metadata["task_id"]
				ord, _ := strconv.Atoi(tgt.Metadata["ordinal"])
				if _, err := tx.ExecContext(ctx, "INSERT INTO ops_task_hosts(task_oid,host_name) VALUES($1,$2)", taskID, tgt.HostName); err != nil {
					return nil, err
				}
				targetID := store.UID()
				if _, err := tx.ExecContext(ctx, `INSERT INTO ops_basic_targets
 (id,job,task,node_id,node_name,address,environment,credential_hash,ordinal,status,transport)
 VALUES($1,$2,$3,NULL,$4,$5,$6,NULL,$7,'queued','salt')`, targetID, w.ID, taskID, tgt.HostName, tgt.Address, tgt.NodeEnvironment, ord); err != nil {
					return nil, err
				}
				if kind == "sendfile" {
					if err := plans[i].salt.insert(ctx, tx, targetID); err != nil {
						return nil, err
					}
				} else {
					if err := plans[i].saltOp.insert(ctx, tx, targetID); err != nil {
						return nil, err
					}
				}
				hostID := plans[i].salt.asset
				if hostID == "" {
					hostID = plans[i].saltOp.asset
				}
				receipts[i] = exec.Receipt{
					HostID:   hostID,
					HostName: tgt.HostName,
					Address:  tgt.Address,
					Channel:  exec.ChannelSalt,
					TargetID: targetID,
					JobID:    w.ID,
					Status:   "queued",
				}
			}
			return receipts, nil
		},
	}

	execWork := exec.Work{
		ID:           job,
		Environment:  project,
		App:          app,
		Actor:        actor,
		Kind:         basicExecWorkKind(kind),
		JobType:      in.Type,
		Mode:         mode,
		AllowSalt:    allowSalt,
		ScriptType:   work.ScriptType,
		ScriptDigest: work.ScriptDigest,
		Parameters:   work.Parameters,
		RunAs:        work.User,
		Group:        work.Group,
		FileMode:     work.Mode,
		Backup:       work.Backup,
		DestPath:     work.Path,
		TimeoutSec:   in.Timeout,
		Extra:        work,
	}
	return router.DispatchTx(ctx, tx, targets, execWork)
}

func InsertBasicTargets(ctx context.Context, tx *sql.Tx, project, job string, in basicJobInput) error {
	targets, err := ResolveBasicNativeTargets(ctx, tx, project, in.Servers, false)
	if err != nil {
		return err
	}
	return InsertResolvedBasicTargets(ctx, tx, job, "", in, targets)
}

func InsertResolvedBasicTargets(ctx context.Context, tx *sql.Tx, job, kind string, in basicJobInput, targets []basicTargetPlan) error {
	parent := store.UID()
	create := func(id, previous, kind, state string, order int) error {
		_, e := tx.ExecContext(ctx, `INSERT INTO ops_tasks(id,job_oid,status,task_type,order_by_task,parent_oid,timeout_second,created_date)
 VALUES($1,$2,$3,$4,$5,nullif($6,''),$7,clock_timestamp())`, id, job, state, kind, order, previous, in.Timeout)
		return e
	}
	if e := create(parent, "", "start", "success", 0); e != nil {
		return e
	}
	order := 0
	for i, target := range targets {
		if i == 0 || *in.Mode == 1 {
			next := store.UID()
			order += i + 1
			if err := create(next, parent, in.Type, "new", order); err != nil {
				return err
			}
			parent = next
		}
		server := target.server
		if _, err := tx.ExecContext(ctx, "INSERT INTO ops_task_hosts(task_oid,host_name) VALUES($1,$2)", parent, server.HostName); err != nil {
			return err
		}
		targetID := store.UID()
		var node, credential any
		if target.transport == "agent" {
			node, credential = target.nodeID, target.credentialHash
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO ops_basic_targets
 (id,job,task,node_id,node_name,address,environment,credential_hash,ordinal,status,transport)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,'queued',$10)`, targetID, job, parent, node, server.HostName, server.Address, target.environment, credential, order, target.transport); err != nil {
			return err
		}
		if target.transport == "salt" {
			if kind == "sendfile" {
				if err := target.salt.insert(ctx, tx, targetID); err != nil {
					return err
				}
			} else {
				if err := target.saltOp.insert(ctx, tx, targetID); err != nil {
					return err
				}
			}
		}
	}
	return create(store.UID(), parent, "end", "new", order+1)
}

// QueueSaltServiceCheckScriptTx enqueues a script-type node service check for
// Salt-managed targets through the unified Salt operations queue.
func (s *Service) QueueSaltServiceCheckScriptTx(ctx context.Context, tx *sql.Tx, project, app, actor, jobID, jobName, fingerprint string, work agentproto.OperationWork, targets []exec.Target) ([]exec.Receipt, error) {
	if len(targets) == 0 {
		return nil, exec.ErrEmptyTargets
	}
	plans := make([]basicTargetPlan, len(targets))
	for i, tgt := range targets {
		plans[i] = basicTargetPlan{
			server:      basicServer{HostName: tgt.HostName, Address: tgt.Address},
			environment: tgt.NodeEnvironment,
			transport:   string(exec.ChannelSalt),
		}
	}
	if err := s.ResolveBasicSaltOps(ctx, tx, actor, "runscript", work, plans); err != nil {
		return nil, err
	}
	mode := 0
	in := basicJobInput{
		Name:    jobName,
		Type:    "runscript",
		Mode:    &mode,
		Timeout: work.Timeout,
		User:    work.User,
		Servers: make([]basicServer, len(targets)),
	}
	for i, tgt := range targets {
		in.Servers[i] = basicServer{HostName: tgt.HostName, Address: tgt.Address}
	}
	paramsRaw, err := json.Marshal(work)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,$2,$3,'runscript','run',$4,$5,0,$6,$6,clock_timestamp(),clock_timestamp(),clock_timestamp())`, jobID, jobName, app, string(paramsRaw), work.Timeout, actor); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_basic_jobs(job,kind,requester,fingerprint,parameters,deadline)
 VALUES($1,'runscript',$2,$3,$4::jsonb,clock_timestamp()+make_interval(secs=>$5::double precision))`, jobID, actor, fingerprint, string(paramsRaw), work.Timeout); err != nil {
		return nil, err
	}
	if err := InsertResolvedBasicTargets(ctx, tx, jobID, "runscript", in, plans); err != nil {
		return nil, err
	}
	receipts := make([]exec.Receipt, len(targets))
	for i, tgt := range targets {
		receipts[i] = exec.Receipt{
			HostID:   plans[i].saltOp.asset,
			HostName: tgt.HostName,
			Address:  tgt.Address,
			Channel:  exec.ChannelSalt,
			JobID:    jobID,
			Status:   "queued",
		}
	}
	return receipts, nil
}
