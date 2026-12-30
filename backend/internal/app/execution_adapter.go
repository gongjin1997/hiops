package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/hostaction"
	"hiops/internal/deploy/sqlstep"
	"hiops/internal/environment"
	execpkg "hiops/internal/exec"
	"hiops/internal/execution"
	"hiops/internal/execution/hoststep"
	"hiops/internal/ops"
	"hiops/internal/ops/jobsapi"
	"hiops/internal/outbound"
	"hiops/internal/store"

	"github.com/lib/pq"
)

// buildExecutionAdapter wires real platform domain executors (PostgreSQL sqlTool,
// hiops-agent signed runscript & sendFile, and platform/node serviceCheck) into the
// P5-15 unified Execution Kernel.
func (s *Server) buildExecutionAdapter() execution.TemplateStepAdapter {
	supported := map[string]bool{
		"sqlTool":      true,
		"script":       true,
		"sendFile":     true,
		"sendArtifact": true,
		"serviceCheck": true,
	}
	return execution.TemplateStepAdapter{
		UpdateConfig: s.configUpdateAdapter(),
		Supports: func(stepType string) bool {
			return supported[stepType] || hoststep.Fields(stepType) != nil
		},
		Dispatch: func(ctx context.Context, stepType string, req execution.DispatchRequest) (execution.DispatchResult, error) {
			if hoststep.Fields(stepType) != nil {
				envDB, err := s.Envs.Open(ctx, req.EnvID)
				if err != nil {
					return execution.DispatchResult{}, hoststep.ErrPlan
				}
				return hostaction.Dispatch(ctx, envDB, req.EnvID, stepType, req)
			}
			switch stepType {
			case "sqlTool":
				return s.dispatchKernelSQLTool(ctx, req)
			case "script":
				return s.dispatchKernelHostScript(ctx, req)
			case "sendFile":
				return s.dispatchKernelSendFile(ctx, req)
			case "sendArtifact":
				return s.dispatchKernelSendArtifact(ctx, req)
			case "serviceCheck":
				return s.dispatchKernelServiceCheck(ctx, req)
			default:
				return execution.DispatchResult{}, fmt.Errorf("步骤类型 %s 尚未配置后端执行适配器", stepType)
			}
		},
		Query: func(ctx context.Context, stepType string, req execution.QueryRequest) (execution.QueryResult, error) {
			if hoststep.Fields(stepType) != nil {
				envDB, err := s.Envs.Open(ctx, req.EnvID)
				if err != nil {
					return execution.QueryResult{}, hoststep.ErrPlan
				}
				return hostaction.Query(ctx, envDB, req.EnvID, stepType, req)
			}
			if strings.HasPrefix(req.ExternalRef, "basic:") {
				return s.queryKernelBasicTarget(ctx, req.ExternalRef)
			}
			return execution.QueryResult{Done: true, Status: execution.StatusFailed, Message: "未知外部执行引用: " + req.ExternalRef}, nil
		},
		Cancel: func(ctx context.Context, stepType string, req execution.CancelRequest) error {
			if hoststep.Fields(stepType) != nil {
				envDB, err := s.Envs.Open(ctx, req.EnvID)
				if err != nil {
					return hoststep.ErrPlan
				}
				return hostaction.Cancel(ctx, envDB, req.EnvID, req)
			}
			if strings.HasPrefix(req.ExternalRef, "basic:") {
				return s.cancelKernelBasicTarget(ctx, req.ExternalRef)
			}
			return nil
		},
	}
}

func (s *Server) dispatchKernelSQLTool(ctx context.Context, req execution.DispatchRequest) (result execution.DispatchResult, dispatchErr error) {
	var in struct {
		VersionID           string                     `json:"versionId"`
		ServiceName         string                     `json:"serviceName"`
		ParamSnapshotID     string                     `json:"paramSnapshotId"`
		Connection          version.ConnectionSpec     `json:"connection"`
		SQLFile             string                     `json:"sqlFile"`
		SQLContent          string                     `json:"sqlContent"`
		SQLVersion          string                     `json:"sqlVersion"`
		IsRollback          bool                       `json:"isRollback"`
		RollbackChain       []workflow.SQLRollbackStep `json:"rollbackChain"`
		RollbackFromVersion string                     `json:"rollbackFromSqlVersion"`
		TimeoutSeconds      int                        `json:"timeoutSeconds"`
	}
	if err := json.Unmarshal(req.StepInput, &in); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("sqlTool 输入解析失败: %w", err)
	}
	// Template and operations scripts have their own strict input schema.
	if in.ParamSnapshotID == "" {
		return s.dispatchDatabaseScript(ctx, req)
	}
	if in.Connection.Name == "" || in.SQLContent != "" {
		return execution.DispatchResult{}, errors.New("交付 SQL 需要版本脚本和清单中声明的数据库连接")
	}
	if in.IsRollback {
		chain, err := s.Workflows.LoadRollbackDispatch(ctx, req, in.ServiceName, in.ParamSnapshotID, in.RollbackChain)
		if err != nil {
			return execution.DispatchResult{}, err
		}
		first := chain[0]
		if first.VersionID != in.VersionID || first.SQLFile != in.SQLFile || first.RollbackFromSQLVersion != in.RollbackFromVersion ||
			chain[len(chain)-1].SQLVersion != in.SQLVersion || first.Connection != in.Connection {
			return execution.DispatchResult{}, errors.New("回退脚本、SQL 版本或数据库连接与计划不符")
		}
		in.RollbackChain = chain
	}
	var databaseURL, username, password string
	if in.Connection.URLParam != "" {
		snap, err := workflow.LoadParamSnapshotByID(ctx, s.DB, s.options.Delivery.CredentialKey, in.ParamSnapshotID)
		if err != nil {
			return execution.DispatchResult{}, fmt.Errorf("加载 sqlTool 参数快照失败: %w", err)
		}
		// A rollback runs SQL from the source version against the
		// database selected by the approved destination plan.
		versionID := in.VersionID
		if in.IsRollback {
			versionID = in.RollbackChain[len(in.RollbackChain)-1].ToVersionID
		}
		databaseURL, username, password = site.DatabaseParams(snap.Plain, versionID, in.ServiceName, in.Connection)
		if databaseURL == "" {
			return execution.DispatchResult{}, errors.New("未填写目标数据库连接串")
		}
	}
	var sqlText string
	if !in.IsRollback {
		const kind = "sql"
		_, content, _, ferr := version.LoadVersionFileContent(ctx, s.DB, in.VersionID, in.ServiceName, kind)
		if ferr != nil {
			return execution.DispatchResult{}, ferr
		}
		sqlText = strings.TrimSpace(content)
		if sqlText == "" {
			return execution.DispatchResult{}, fmt.Errorf("版本库中服务 %s 的 %s 文件内容为空", in.ServiceName, kind)
		}
	}

	var db *sql.DB
	if name := in.Connection.RegisteredName(); name != "" {
		c, err := s.registeredDatabase(ctx, req.EnvID, name)
		if err != nil {
			return execution.DispatchResult{}, err
		}
		db, err = c.Open(ctx)
		if err != nil {
			return execution.DispatchResult{}, err
		}
		// Never return connection metadata or driver diagnostics to run logs.
		defer func() {
			if dispatchErr != nil {
				dispatchErr = errors.New("已登记数据库连接或 SQL 执行失败，请核对连接、脚本与版本记录")
			}
		}()
	} else {
		dsn, err := sqlstep.TargetDSN(databaseURL, username, password)
		if err != nil {
			return execution.DispatchResult{}, err
		}
		connector, err := pq.NewConnector(dsn)
		if err != nil {
			return execution.DispatchResult{}, err
		}
		connector.Dialer(&kernelPQDialer{ctx: ctx})
		db = sql.OpenDB(connector)
	}
	defer db.Close()

	// B23 #1: Timeout comes from service deployTimeoutSeconds (default 300s, never hardcoded 60s).
	timeoutSec := in.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = 300
	}
	if timeoutSec > 86400 {
		timeoutSec = 86400
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()
	tx, err := db.BeginTx(runCtx, nil)
	if err != nil {
		return execution.DispatchResult{}, fmt.Errorf("连接目标 PostgreSQL 失败: %w", err)
	}
	defer tx.Rollback()

	// B23 #3: Serialize concurrent SQL executions targeting the same database using a transaction-scoped advisory lock.
	if _, err := tx.ExecContext(runCtx, `SELECT pg_advisory_xact_lock(hashtext('hiops_sql_versions'))`); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("获取目标库 SQL 版本互斥锁失败: %w", err)
	}

	if in.IsRollback {
		return executeRollbackChain(runCtx, tx, in.RollbackChain)
	}
	sum := sha256.Sum256([]byte(sqlText))
	digest := hex.EncodeToString(sum[:])

	if strings.TrimSpace(in.SQLVersion) != "" {
		if _, err := tx.ExecContext(runCtx, `CREATE TABLE IF NOT EXISTS hiops_sql_versions (
 sql_version text PRIMARY KEY, file_name text NOT NULL DEFAULT '', shasum text NOT NULL DEFAULT '',
 execute_type text NOT NULL DEFAULT 'delivery', execute_date text NOT NULL DEFAULT ''
)`); err != nil {
			return execution.DispatchResult{}, err
		}
		var prevSum string
		qErr := tx.QueryRowContext(runCtx, `SELECT shasum FROM hiops_sql_versions WHERE sql_version=$1`, in.SQLVersion).Scan(&prevSum)
		if qErr == nil {
			if prevSum == digest {
				_ = tx.Commit()
				summary := "SQL 版本已执行且摘要一致（幂等跳过，耗时 0 ms，影响 0 行）"
				out, _ := json.Marshal(map[string]any{
					"sqlVersion":        in.SQLVersion,
					"sha256":            digest,
					"skippedIdempotent": true,
					"durationMs":        int64(0),
					"rowsAffected":      int64(0),
					"summary":           summary,
				})
				return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Output: out, Message: summary}, nil
			}
			// B23 #2: Fail closed when the same sqlVersion has already executed with a different digest.
			return execution.DispatchResult{}, fmt.Errorf("SQL 版本 %s 已执行过且内容不同：已执行摘要 %s，本次摘要 %s", in.SQLVersion, prevSum, digest)
		} else if !errors.Is(qErr, sql.ErrNoRows) {
			return execution.DispatchResult{}, qErr
		}
	}

	// B23 #4: Capture SQL execution duration and affected row count.
	sqlStart := time.Now()
	res, err := tx.ExecContext(runCtx, sqlText)
	if err != nil {
		return execution.DispatchResult{}, fmt.Errorf("执行 SQL 脚本失败: %w", err)
	}
	durMS := time.Since(sqlStart).Milliseconds()
	rowsAffected, _ := res.RowsAffected()

	if strings.TrimSpace(in.SQLVersion) != "" {
		if _, err := tx.ExecContext(runCtx, `INSERT INTO hiops_sql_versions(sql_version, file_name, shasum, execute_type, execute_date)
 VALUES($1,$2,$3,'delivery',$4)`,
			in.SQLVersion, filepath.Base(in.SQLFile), digest, time.Now().UTC().Format(time.RFC3339),
		); err != nil {
			return execution.DispatchResult{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return execution.DispatchResult{}, err
	}
	summary := fmt.Sprintf("SQL 脚本在单事务内执行成功（耗时 %d ms，影响 %d 行）", durMS, rowsAffected)
	out, _ := json.Marshal(map[string]any{
		"sqlVersion":   in.SQLVersion,
		"sha256":       digest,
		"isRollback":   in.IsRollback,
		"durationMs":   durMS,
		"rowsAffected": rowsAffected,
		"summary":      summary,
	})
	return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Output: out, Message: summary}, nil
}

// Verify the entire applied migration history under the same B23 advisory
// lock as forward SQL. A failed script or marker change rolls back every hop.
func executeRollbackChain(ctx context.Context, tx *sql.Tx, chain []workflow.SQLRollbackStep) (execution.DispatchResult, error) {
	last := chain[len(chain)-1]
	check := func(ver, digest string) error {
		var actual string
		err := tx.QueryRowContext(ctx, `SELECT shasum FROM hiops_sql_versions WHERE sql_version=$1 FOR UPDATE`, ver).Scan(&actual)
		if err != nil {
			return fmt.Errorf("无法核实已执行 SQL 版本 %s：%w", ver, err)
		}
		if actual != digest {
			return fmt.Errorf("已执行 SQL 版本 %s 的摘要与回退链不符", ver)
		}
		return nil
	}
	for _, step := range chain {
		if err := check(step.RollbackFromSQLVersion, step.ForwardDigest); err != nil {
			return execution.DispatchResult{}, err
		}
	}
	if err := check(last.SQLVersion, last.TargetSQLDigest); err != nil {
		return execution.DispatchResult{}, err
	}

	start := time.Now()
	var affected int64
	for _, step := range chain {
		stepCtx, cancel := context.WithTimeout(ctx, time.Duration(step.TimeoutSeconds)*time.Second)
		res, err := tx.ExecContext(stepCtx, step.Content)
		cancel()
		if err != nil {
			return execution.DispatchResult{}, fmt.Errorf("版本 %s 的回退脚本 %s 执行失败：%w", step.Version, step.SQLFile, err)
		}
		n, _ := res.RowsAffected()
		affected += n
		result, err := tx.ExecContext(ctx, `DELETE FROM hiops_sql_versions WHERE sql_version=$1 AND shasum=$2`, step.RollbackFromSQLVersion, step.ForwardDigest)
		if err != nil {
			return execution.DispatchResult{}, err
		}
		if rows, err := result.RowsAffected(); err != nil || rows != 1 {
			return execution.DispatchResult{}, fmt.Errorf("SQL 版本 %s 已变更", step.RollbackFromSQLVersion)
		}
	}
	if err := tx.Commit(); err != nil {
		return execution.DispatchResult{}, err
	}
	elapsed := time.Since(start).Milliseconds()
	summary := fmt.Sprintf("已在单事务内执行 %d 个 SQL 回退脚本（耗时 %d ms，影响 %d 行）", len(chain), elapsed, affected)
	out, _ := json.Marshal(map[string]any{"sqlVersion": last.SQLVersion, "sha256": chain[0].RollbackDigest, "isRollback": true, "durationMs": elapsed, "rowsAffected": affected, "summary": summary})
	return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Output: out, Message: summary}, nil
}

type kernelPQDialer struct{ ctx context.Context }

func (d *kernelPQDialer) Dial(network, address string) (net.Conn, error) {
	ctx := d.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return outbound.DialContext(nil, outbound.Purpose{Name: "kernel-sql"}, 10*time.Second)(ctx, network, address)
}

func (d *kernelPQDialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	ctx := d.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return outbound.DialContext(nil, outbound.Purpose{Name: "kernel-sql"}, timeout)(ctx, network, address)
}

// resolveKernelAgentTargetTx enforces unified host-channel resolution (hiops-agent only,
// fail-closed on hosts without hiops-agent, retired CMDB/inventory/node assets, or duplicate nodes).
func resolveKernelAgentTargetTx(ctx context.Context, tx *sql.Tx, envID, host string) (execpkg.Target, error) {
	resolved, err := execpkg.ResolveTargetsTx(ctx, tx, envID, []execpkg.Target{{HostName: host}})
	if err != nil {
		if errors.Is(err, execpkg.ErrHostRetired) {
			return execpkg.Target{}, fmt.Errorf("目标主机 %s 已停用或退役，拒绝执行", host)
		}
		if errors.Is(err, execpkg.ErrHostUnregistered) {
			return execpkg.Target{}, fmt.Errorf("目标主机 %s 没有接入 hiops-agent，或者匹配到多个节点，拒绝执行", host)
		}
		return execpkg.Target{}, errors.New("核对目标主机的接入状态失败")
	}
	return resolved[0], nil
}

func (s *Server) dispatchKernelHostScript(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	var in struct {
		ServiceName string `json:"serviceName"`
		VersionID   string `json:"versionId"`
		Version     string `json:"version"`
		workflow.ScriptSourceVersions
		Action          string            `json:"action"`
		ArtifactDir     string            `json:"artifactDir"`
		ParamSnapshotID string            `json:"paramSnapshotId"`
		ScriptID        string            `json:"scriptId"`
		ScriptName      string            `json:"scriptName"`
		ScriptType      string            `json:"scriptType"`
		ScriptDigest    string            `json:"scriptDigest"`
		ExecuteUser     string            `json:"executeUser"`
		Timeout         int               `json:"timeout"`
		Params          map[string]string `json:"params"`
		TemplateParams  map[string]string `json:"templateParams"`
		ExpectedUser    string            `json:"expectedUser"`
	}
	if err := json.Unmarshal(req.StepInput, &in); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("script 输入解析失败: %w", err)
	}
	host := strings.TrimSpace(req.TargetKey)
	if host == "" {
		return execution.DispatchResult{}, errors.New("script 步骤缺少目标主机")
	}
	digest := strings.ToLower(strings.TrimSpace(in.ScriptDigest))
	if digest == "" {
		return execution.DispatchResult{}, errors.New("script 步骤缺少已登记脚本摘要（scriptDigest）")
	}

	fromVersion, bound := in.VersionForHost(host)
	if !bound && (in.ByHost != nil || in.VersionID != "" && in.ParamSnapshotID != "") {
		return execution.DispatchResult{}, errors.New("交付脚本缺少当前主机的来源版本，请重新核对计划")
	}
	if in.Action == "uninstall" {
		if err := s.Workflows.CheckRemovalDispatch(ctx, req); err != nil {
			return execution.DispatchResult{}, err
		}
	}

	flatParams := map[string]string{}
	if strings.TrimSpace(in.ParamSnapshotID) != "" {
		var serr error
		flatParams, serr = s.snapshotParams(ctx, in.ParamSnapshotID, in.VersionID, in.ServiceName, "host")
		if serr != nil {
			return execution.DispatchResult{}, serr
		}
	}
	if len(in.TemplateParams) > 0 {
		// 映射只读冻结快照。所有引用一次展开，不受 map 遍历顺序影响。
		values := maps.Clone(flatParams)
		for _, k := range slices.Sorted(maps.Keys(in.TemplateParams)) {
			raw := in.TemplateParams[k]
			if raw == "${"+k+"}" {
				continue
			}
			v, _, msg := contract.ResolveScriptValue(raw, true, func(key string) (string, string) { return flatParams[key], "" })
			if msg != "" {
				return execution.DispatchResult{}, fmt.Errorf("模板参数 %s 无效，%s", k, msg)
			}
			values[k] = v
		}
		flatParams = values
	}
	for k, v := range in.Params {
		if _, exists := flatParams[k]; !exists {
			flatParams[k] = v
		}
	}

	envDB, err := s.Envs.Open(ctx, req.EnvID)
	if err != nil {
		return execution.DispatchResult{}, err
	}

	tx, err := envDB.BeginTx(ctx, nil)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	defer tx.Rollback()

	agentTarget, err := resolveKernelAgentTargetTx(ctx, tx, req.EnvID, host)
	if err != nil {
		return execution.DispatchResult{}, err
	}

	// Verify script is registered in ops_scripts (latest revision wins), matches digest,
	// satisfies environment script risk rules, and read its registered param_rules (B01/Z5/W05).
	var execUser, scriptType, scriptContent string
	var rawParamRules []byte
	if req.StepKey == execution.StepOpsCommand {
		script, lookupErr := jobsapi.ResolveCommandRegistration(ctx, tx, digest, in.ScriptID, in.ScriptName, in.ScriptType, in.ExecuteUser)
		if lookupErr != nil {
			return execution.DispatchResult{}, errors.New("脚本登记、执行账号或摘要已变化，请重新选择")
		}
		execUser, scriptType, scriptContent, rawParamRules = script.User, script.Kind, script.Content, script.Rules
	} else if err := tx.QueryRowContext(ctx, `SELECT coalesce(execute_user,''), coalesce(type,'shell'), coalesce(content,''), coalesce(param_rules,'{}'::jsonb)
FROM ops_scripts WHERE lower(sha256)=$1 AND script_status='approved'
ORDER BY registry_revision DESC, created_date DESC, id DESC LIMIT 1`,
		digest).Scan(&execUser, &scriptType, &scriptContent, &rawParamRules); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("脚本 %s（摘要 %s）在当前环境尚未登记，拒绝下发", in.ScriptName, digest[:min(12, len(digest))])
	}
	if in.ExpectedUser != "" && in.ExpectedUser != execUser {
		return execution.DispatchResult{}, errors.New("模板执行账号和当前脚本登记不一致，请核对")
	}
	if strings.TrimSpace(scriptContent) == "" || agentproto.ScriptContentDigest(scriptContent) != digest {
		return execution.DispatchResult{}, fmt.Errorf("脚本 %s（摘要 %s）内容与已登记摘要不一致，拒绝下发", in.ScriptName, digest[:min(12, len(digest))])
	}
	riskRules, err := execpkg.ReadScriptRules(ctx, tx)
	if err != nil {
		return execution.DispatchResult{}, errors.New("核验当前环境脚本风险规则失败，拒绝下发")
	}
	if _, err := riskRules.Check(&scriptContent); err != nil {
		return execution.DispatchResult{}, err
	}
	if strings.TrimSpace(execUser) == "" {
		execUser = strings.TrimSpace(in.ExecuteUser)
	}
	scriptType = agentproto.CanonicalScriptType(scriptType)
	if scriptType == "" {
		scriptType = "shell"
	}
	timeout := in.Timeout
	if timeout <= 0 {
		timeout = 300
	}

	action := in.Action
	if action == "" {
		action = "install"
	}
	workParams, err := (scriptEnvironment{
		action: action, service: strings.TrimSpace(in.ServiceName), version: strings.TrimSpace(in.Version),
		fromVersion: strings.TrimSpace(fromVersion), host: agentTarget.HostName, artifactDir: strings.TrimSpace(in.ArtifactDir),
	}).parameters(rawParamRules, flatParams)
	if err != nil {
		return execution.DispatchResult{}, err
	}

	work := agentproto.OperationWork{
		User:         execUser,
		Timeout:      timeout,
		ScriptType:   scriptType,
		ScriptDigest: digest,
		Parameters:   workParams,
	}
	fpSum := sha256.Sum256([]byte("kernel:" + req.RunID + ":" + req.StepID + ":" + host + ":" + req.IdempotencyKey))
	fp := hex.EncodeToString(fpSum[:])

	return commitKernelJob(ctx, tx, req, agentTarget, kernelJob{
		kind: "runscript", name: "kernel:" + in.ScriptName, work: work, fingerprint: fp,
		message: fmt.Sprintf("已下发脚本 %s 到节点 %s", in.ScriptName, agentTarget.HostName),
	})
}

type scriptEnvironment struct {
	action, service, version, fromVersion, host, artifactDir string
}

// Only declared values go to the node. An incompatible registration must
// fail before queueing. Never substitute a different operation to match it.
func (env scriptEnvironment) parameters(raw []byte, values map[string]string) (map[string]string, error) {
	var rules map[string]string
	if json.Unmarshal(raw, &rules) != nil || rules == nil || len(rules) > agentproto.MaxScriptParams {
		return nil, errors.New("脚本登记的参数规则无效")
	}
	fixed := map[string]string{
		"HIOPS_ACTION": env.action, "HIOPS_SERVICE": env.service, "HIOPS_VERSION": env.version,
		"HIOPS_FROM_VERSION": env.fromVersion, "HIOPS_HOST": env.host, "HIOPS_ARTIFACT_DIR": env.artifactDir,
	}
	params := make(map[string]string, len(rules))
	for _, key := range slices.Sorted(maps.Keys(rules)) {
		rule, err := agentproto.CompileScriptParamRule(key, rules[key])
		if err != nil {
			return nil, err
		}
		v, ok := fixed[key]
		if !ok {
			v = values[key]
		}
		if len(v) > agentproto.MaxScriptValueBytes {
			return nil, fmt.Errorf("参数 %s 长度（%d 字节）超过环境变量 %d 字节上限，请改用文件交付", key, len(v), agentproto.MaxScriptValueBytes)
		}
		if !agentproto.ValidScriptParamValue(v) || !rule.MatchString(v) {
			return nil, fmt.Errorf("参数 %s 不符合脚本登记的格式", key)
		}
		params[key] = v
	}
	return params, nil
}

type kernelJob struct {
	kind, name, fingerprint, message string
	work                             agentproto.OperationWork
	payload                          []byte
	size                             int64
	digest                           string
}

// Write the job, its private input and the exact resolved target in one statement.
// Only a committed target can be handed to an agent or referenced by a run.
func commitKernelJob(ctx context.Context, tx *sql.Tx, req execution.DispatchRequest, node execpkg.Target, job kernelJob) (execution.DispatchResult, error) {
	params, err := json.Marshal(job.work)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	lease := job.work.Timeout
	if job.kind == "runscript" {
		// Allow the node to deliver its timeout receipt before server expiry.
		lease += 30
	}
	var targetID string
	err = tx.QueryRowContext(ctx, `WITH queued AS (
INSERT INTO ops_jobs(id,name,kind,run_id,parameters,payload,size_bytes,digest,requester,fingerprint,deadline)
VALUES($1,$2,$3,$4,$5,$6,CASE WHEN $3='sendfile' THEN $7::bigint END,NULLIF($8,''),
 'execution-kernel',$9,clock_timestamp()+make_interval(secs=>$10)) RETURNING id
)
INSERT INTO ops_job_targets(id,job,node_id,node_name,address,credential_hash,status)
SELECT $11,id,$12,$13,$14,$15,'queued' FROM queued RETURNING id`,
		store.UID(), job.name, job.kind, req.RunID,
		string(params), job.payload, job.size, job.digest, job.fingerprint, lease,
		store.UID(), node.NodeID, node.HostName, node.Address, node.CredentialHash).Scan(&targetID)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	if err = tx.Commit(); err != nil {
		return execution.DispatchResult{}, err
	}
	return execution.DispatchResult{Status: execution.StatusRunning, ExternalRef: "basic:" + req.EnvID + ":" + targetID, Message: job.message}, nil
}

func (s *Server) dispatchKernelSendFile(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	var in struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		User    string `json:"user"`
		Group   string `json:"group"`
		Mode    int    `json:"mode"`
		Backup  bool   `json:"backup"`
		Timeout int    `json:"timeout"`
	}
	if err := json.Unmarshal(req.StepInput, &in); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("sendFile 输入解析失败: %w", err)
	}
	host := strings.TrimSpace(req.TargetKey)
	if host == "" || strings.TrimSpace(in.Path) == "" {
		return execution.DispatchResult{}, errors.New("sendFile 步骤缺少目标主机或目标路径")
	}
	envDB, err := s.Envs.Open(ctx, req.EnvID)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	payload := []byte(in.Content)
	sum := sha256.Sum256(payload)
	digest := hex.EncodeToString(sum[:])
	timeout := in.Timeout
	if timeout <= 0 {
		timeout = 300
	}
	mode := in.Mode
	if mode <= 0 {
		mode = 0o600
	}
	work := agentproto.OperationWork{
		User:    in.User,
		Group:   in.Group,
		Path:    in.Path,
		Mode:    uint32(mode),
		Backup:  in.Backup,
		Timeout: timeout,
	}
	fpSum := sha256.Sum256([]byte("sendfile:" + req.RunID + ":" + req.StepID + ":" + host + ":" + in.Path))

	tx, err := envDB.BeginTx(ctx, nil)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	defer tx.Rollback()
	agentTarget, err := resolveKernelAgentTargetTx(ctx, tx, req.EnvID, host)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	fp := hex.EncodeToString(fpSum[:])
	message := fmt.Sprintf("已下发文件到 %s:%s", agentTarget.HostName, in.Path)
	if req.StepKey == execution.StepOpsFile {
		fp = ops.FileDispatchFingerprint + fp
		message = "已提交文件分发"
	}
	return commitKernelJob(ctx, tx, req, agentTarget, kernelJob{
		kind: "sendfile", name: "kernel:sendfile", message: message, work: work,
		payload: payload, size: int64(len(payload)), digest: digest, fingerprint: fp,
	})
}

// dispatchKernelSendArtifact queues a streaming stage-artifact download work order on hiops-agent (B02 Step 2).
func (s *Server) dispatchKernelSendArtifact(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	var in workflow.ArtifactInput
	if err := json.Unmarshal(req.StepInput, &in); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("sendArtifact 输入解析失败: %w", err)
	}
	host := strings.TrimSpace(req.TargetKey)
	if host == "" || in.VersionID == "" || in.ArtifactID == "" || in.Filename == "" || !agentproto.ValidStageRoot(in.StageRoot) || in.Timeout <= 0 || in.Timeout > agentproto.MaxOperationTimeoutSeconds {
		return execution.DispatchResult{}, errors.New("制品下发缺少有效的目标、版本、文件、暂存目录或超时设置")
	}
	if in.Action == "uninstall" {
		if err := s.Workflows.CheckRemovalDispatch(ctx, req); err != nil {
			return execution.DispatchResult{}, err
		}
	}
	var storageLoc, artSHA, artPath string
	var artSize int64
	if err := s.DB.QueryRowContext(ctx, `SELECT a.storage_location,a.sha256,a.size_bytes,a.rel_path
 FROM delivery_version_artifacts a JOIN delivery_product_versions v ON v.id=a.version_id
 JOIN delivery_version_services s ON s.version_id=v.id AND s.service_name=$5
 WHERE a.version_id=$1 AND a.artifact_id=$2 AND v.product=$3 AND v.version=$4 AND a.artifact_id=ANY(s.artifact_refs)`,
		in.VersionID, in.ArtifactID, in.Product, in.Version, in.ServiceName).Scan(&storageLoc, &artSHA, &artSize, &artPath); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("找不到当前服务的版本制品 %s: %w", in.ArtifactID, err)
	}
	if in.Filename != path.Base(artPath) {
		return execution.DispatchResult{}, errors.New("下发文件名与版本制品不一致")
	}
	if strings.TrimSpace(storageLoc) == "" || len(artSHA) != 64 {
		return execution.DispatchResult{}, fmt.Errorf("制品 %s 缺少有效存储位置或 SHA-256 摘要", in.ArtifactID)
	}
	if _, err := os.Stat(storageLoc); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("制品 %s 存储文件不可访问: %w", in.ArtifactID, err)
	}

	envDB, err := s.Envs.Open(ctx, req.EnvID)
	if err != nil {
		return execution.DispatchResult{}, err
	}

	relPath := path.Join(in.Product, in.Version, in.ServiceName, in.Filename)
	work := agentproto.OperationWork{
		Timeout: in.Timeout,
		StageArtifact: &agentproto.StageArtifactWork{
			StageRoot:  in.StageRoot,
			RelPath:    relPath,
			VersionID:  in.VersionID,
			ArtifactID: in.ArtifactID,
		},
	}
	fpSum := sha256.Sum256([]byte("stage-artifact:" + req.RunID + ":" + req.StepID + ":" + host + ":" + in.ArtifactID + ":" + req.IdempotencyKey))
	fp := hex.EncodeToString(fpSum[:])

	tx, err := envDB.BeginTx(ctx, nil)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	defer tx.Rollback()
	agentTarget, err := resolveKernelAgentTargetTx(ctx, tx, req.EnvID, host)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	return commitKernelJob(ctx, tx, req, agentTarget, kernelJob{
		kind: "sendfile", name: "kernel:sendArtifact:" + in.Filename, work: work,
		size: artSize, digest: artSHA, fingerprint: fp,
		message: fmt.Sprintf("已下发制品 %s 到 %s:%s/%s", in.Filename, agentTarget.HostName, in.StageRoot, relPath),
	})
}

// sendKernelStageArtifact streams a product-version artifact directly from local storage to hiops-agent
// in O(1) memory when handling GET /operations/{id}/file for sendArtifact work orders (B02 Step 2).
func (s *Server) sendKernelStageArtifact(w http.ResponseWriter, r *http.Request, _ *sql.Tx, _ ops.BasicNodeIdentity, c ops.BasicClaim) bool {
	if len(c.Parameters()) == 0 {
		return false
	}
	var work agentproto.OperationWork
	if err := json.Unmarshal(c.Parameters(), &work); err != nil || work.StageArtifact == nil {
		return false
	}
	var storageLoc string
	if err := s.DB.QueryRowContext(r.Context(), `SELECT storage_location FROM delivery_version_artifacts WHERE version_id=$1 AND artifact_id=$2`,
		work.StageArtifact.VersionID, work.StageArtifact.ArtifactID).Scan(&storageLoc); err != nil || strings.TrimSpace(storageLoc) == "" {
		http.Error(w, "版本制品存储路径不存在", http.StatusNotFound)
		return true
	}
	f, err := os.Open(storageLoc)
	if err != nil {
		http.Error(w, "读取版本制品失败", http.StatusNotFound)
		return true
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.Error(w, "版本制品不是有效常规文件", http.StatusNotFound)
		return true
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.Header().Set("Cache-Control", "no-store")
	buf := make([]byte, 256<<10)
	_, _ = io.CopyBuffer(w, f, buf)
	return true
}

func (s *Server) queryKernelBasicTarget(ctx context.Context, extRef string) (execution.QueryResult, error) {
	parts := strings.SplitN(extRef, ":", 3)
	if len(parts) != 3 {
		return execution.QueryResult{Done: true, Status: execution.StatusFailed, Message: "无效作业引用"}, nil
	}
	envID, targetID := parts[1], parts[2]
	envDB, err := s.Envs.Open(ctx, envID)
	if err != nil {
		return execution.QueryResult{}, err
	}
	var status, receipt string
	if err := envDB.QueryRowContext(ctx, `SELECT status, coalesce(receipt::text,'') FROM ops_job_targets WHERE id=$1`, targetID).Scan(&status, &receipt); err != nil {
		return execution.QueryResult{}, err
	}
	var parsed agentproto.OperationResult
	if receipt != "" {
		_ = json.Unmarshal([]byte(receipt), &parsed)
	}
	msg := strings.TrimSpace(parsed.Message)
	outputRaw := json.RawMessage(nonEmptyJSON(receipt))
	if parsed.ServiceCheck != nil {
		if scMsg := strings.TrimSpace(parsed.ServiceCheck.Message); scMsg != "" {
			msg = scMsg
		}
		outObj := workflow.CheckOutcome{
			Kind:      parsed.ServiceCheck.CheckType,
			Execution: "node",
			Passed:    status == "success",
			LatencyMS: parsed.ServiceCheck.DurationMS,
			Message:   msg,
		}
		if b, merr := json.Marshal(outObj); merr == nil {
			outputRaw = b
		}
	}
	switch status {
	case "success":
		if msg == "" {
			msg = "节点作业执行成功"
		}
		return execution.QueryResult{Done: true, Status: execution.StatusSucceeded, Output: outputRaw, Message: msg}, nil
	case "fail":
		if msg == "" {
			msg = "节点作业执行失败"
		}
		return execution.QueryResult{Done: true, Status: execution.StatusFailed, Output: outputRaw, Message: msg}, nil
	case "canceled":
		if msg == "" {
			msg = "节点作业已取消"
		}
		return execution.QueryResult{Done: true, Status: execution.StatusCancelled, Output: outputRaw, Message: msg}, nil
	default:
		return execution.QueryResult{Done: false, Status: execution.StatusRunning, Message: "节点正在执行"}, nil
	}
}

func (s *Server) cancelKernelBasicTarget(ctx context.Context, extRef string) error {
	parts := strings.SplitN(extRef, ":", 3)
	if len(parts) != 3 {
		return nil
	}
	envDB, err := s.Envs.Open(ctx, parts[1])
	if err != nil {
		return err
	}
	// Queued targets not yet claimed by Agent can be canceled immediately.
	res, err := envDB.ExecContext(ctx, `UPDATE ops_job_targets SET status='canceled', finished_at=clock_timestamp() WHERE id=$1 AND status='queued'`, parts[2])
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	// Running targets already claimed by Agent receive cancel_requested_at so the Agent's
	// 5s heartbeat picks up "canceled", kills the process group, and reports the true final receipt (B20).
	_, err = envDB.ExecContext(ctx, `UPDATE ops_job_targets SET cancel_requested_at=COALESCE(cancel_requested_at, clock_timestamp()) WHERE id=$1 AND status='running'`, parts[2])
	return err
}

func (s *Server) dispatchKernelServiceCheck(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	var in struct {
		EnvID            string                 `json:"envId"`
		ServiceName      string                 `json:"serviceName"`
		VersionID        string                 `json:"versionId"`
		Version          string                 `json:"version"`
		ParamSnapshotID  string                 `json:"paramSnapshotId"`
		ExpectedReplicas int                    `json:"expectedReplicas"`
		Namespace        string                 `json:"namespace"`
		Connection       version.ConnectionSpec `json:"connection"`
		Check            version.CheckSpec      `json:"check"`
	}
	if err := json.Unmarshal(req.StepInput, &in); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("serviceCheck 输入解析失败: %w", err)
	}
	envID := strings.TrimSpace(in.EnvID)
	if envID == "" {
		envID = req.EnvID
	}

	targetKind := "host"
	if strings.HasPrefix(req.TargetKey, "container:") || req.TargetKind == execution.TargetContainer {
		targetKind = "container"
	} else if strings.HasPrefix(req.TargetKey, "database:") {
		targetKind = "database"
	}
	params, err := s.snapshotParams(ctx, in.ParamSnapshotID, in.VersionID, in.ServiceName, targetKind)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	target, missing := version.ExpandParams(in.Check.Target, params)
	kind := strings.ToLower(strings.TrimSpace(in.Check.Kind))
	execSide := strings.ToLower(strings.TrimSpace(in.Check.Execution))
	isContainer := targetKind == "container"
	isDatabase := targetKind == "database"

	complete := func(out workflow.CheckOutcome) (execution.DispatchResult, error) {
		raw, _ := json.Marshal(out)
		status := execution.StatusFailed
		if out.Passed {
			status = execution.StatusSucceeded
		}
		return execution.DispatchResult{Done: true, Status: status, Output: raw, Message: out.Message}, nil
	}
	platform := func(spec version.CheckSpec) (execution.DispatchResult, error) {
		return complete(s.executePlatformHTTPOrTCPCheck(ctx, spec, target, params[in.Connection.UserParam], params[in.Connection.PasswordParam]))
	}
	failOutcome := func(msg string) (execution.DispatchResult, error) {
		out := workflow.CheckOutcome{
			Name:      in.Check.Name,
			Kind:      in.Check.Kind,
			Execution: in.Check.Execution,
			Target:    target,
			Passed:    false,
			Message:   msg,
		}
		return complete(out)
	}

	if len(missing) > 0 {
		return failOutcome("检查目标引用了未定义或为空的参数：" + strings.Join(missing, "、"))
	}

	// B17 #4: Container targets support ONLY workload, http, tcp; reject all others!
	if isContainer {
		switch kind {
		case "workload":
			return complete(s.executeContainerWorkloadCheck(ctx, envID, in.ServiceName, in.Namespace, target, in.ExpectedReplicas, in.Check))
		case "http", "tcp":
			return platform(in.Check)
		default:
			return failOutcome(fmt.Sprintf("容器服务不支持该检查种类：%s", in.Check.Kind))
		}
	}

	// B17 #5: Database targets support ONLY tcp and manifest-declared connection checks!
	if isDatabase {
		switch kind {
		case "tcp", "connection":
			if name := in.Connection.RegisteredName(); name != "" && (kind == "connection" || strings.TrimSpace(target) == "") {
				target = name
				if envID != req.EnvID {
					return failOutcome("数据库连接环境不匹配")
				}
				c, err := s.registeredDatabase(ctx, req.EnvID, name)
				if err != nil || c.Ping(ctx) != nil {
					return failOutcome("本环境登记的数据库连接检查失败")
				}
				out := workflow.CheckOutcome{Name: in.Check.Name, Kind: kind, Execution: "platform", Target: target, Passed: true, Message: "已登记的数据库连接检查通过"}
				return complete(out)
			}
			if strings.TrimSpace(target) == "" || kind == "connection" {
				target = strings.TrimSpace(params[in.Connection.URLParam])
				if in.Connection.URLParam == "" || target == "" {
					return failOutcome("缺少清单中声明的数据库连接或地址参数")
				}
			}
			specCopy := in.Check
			specCopy.Kind = "tcp"
			return platform(specCopy)
		default:
			return failOutcome(fmt.Sprintf("数据库服务不支持该检查种类：%s", in.Check.Kind))
		}
	}

	// B17 #3: Host targets — node execution OR process/script ALWAYS dispatches real check job to Agent!
	if execSide == "node" || kind == "process" || kind == "script" {
		if kind != "http" && kind != "tcp" && kind != "process" && kind != "script" {
			return failOutcome(fmt.Sprintf("不支持的节点检查种类：%s", in.Check.Kind))
		}
		return s.dispatchKernelNodeServiceCheck(ctx, req, envID, in.ServiceName, in.VersionID, in.Version, in.Check, kind, target, params)
	}

	// Platform-side http / tcp checks.
	if kind == "http" || kind == "tcp" {
		return platform(in.Check)
	}

	// B17 #6: Any unrecognized check kind fails closed (never defaults to pass!).
	return failOutcome(fmt.Sprintf("不支持的检查种类：%s", in.Check.Kind))
}

func (s *Server) executeContainerWorkloadCheck(ctx context.Context, envID, serviceName, namespace, target string, expectedReplicas int, spec version.CheckSpec) workflow.CheckOutcome {
	start := time.Now()
	out := workflow.CheckOutcome{
		Name:      spec.Name,
		Kind:      spec.Kind,
		Execution: "platform",
		Target:    target,
	}
	cluster, ok, err := environment.ResolveK8sCluster(ctx, s.DB, s.options.Delivery.CredentialKey, envID)
	if err != nil {
		out.Message = "读取 Kubernetes 集群配置失败: " + err.Error()
		out.LatencyMS = time.Since(start).Milliseconds()
		return out
	}
	if !ok {
		out.Message = "当前环境未配置已启用的 Kubernetes 集群集成"
		out.LatencyMS = time.Since(start).Milliseconds()
		return out
	}
	ns := strings.TrimSpace(namespace)
	if ns == "" {
		ns = strings.TrimSpace(cluster.Namespace)
	}
	if ns == "" {
		ns = "default"
	}
	wlName := strings.TrimSpace(target)
	if wlName == "" || strings.HasPrefix(wlName, "container:") {
		wlName = strings.TrimSpace(serviceName)
	}
	out.Target = ns + "/" + wlName
	live, err := k8s.ReadLiveWorkload(ctx, cluster, "Deployment", ns, wlName)
	if err != nil {
		out.Message = "查询容器工作负载状态失败: " + err.Error()
		out.LatencyMS = time.Since(start).Milliseconds()
		return out
	}
	want := expectedReplicas
	if want <= 0 {
		want = live.DesiredReplicas
	}
	if want <= 0 {
		want = 1
	}
	if live.ReadyReplicas != want {
		out.Message = fmt.Sprintf("容器工作负载 %s 就绪副本数 %d 不等于期望值 %d", wlName, live.ReadyReplicas, want)
	} else {
		out.Passed = true
		out.Message = fmt.Sprintf("容器工作负载 %s 就绪副本数 %d/%d 检查通过", wlName, live.ReadyReplicas, want)
	}
	out.LatencyMS = time.Since(start).Milliseconds()
	return out
}

func (s *Server) dispatchKernelNodeServiceCheck(
	ctx context.Context,
	req execution.DispatchRequest,
	envID, serviceName, versionID, versionStr string,
	spec version.CheckSpec,
	kind, target string,
	params map[string]string,
) (execution.DispatchResult, error) {
	host := strings.TrimSpace(req.TargetKey)
	if host == "" {
		return execution.DispatchResult{}, errors.New("节点侧检查缺少目标主机")
	}
	envDB, err := s.Envs.Open(ctx, envID)
	if err != nil {
		return execution.DispatchResult{}, err
	}

	timeoutSec := spec.TimeoutSeconds
	if timeoutSec <= 0 {
		timeoutSec = 15
	}
	if timeoutSec > 120 {
		timeoutSec = 120
	}
	workSpec := &agentproto.ServiceCheckWork{
		CheckID:        req.TargetID,
		CheckName:      spec.Name,
		CheckType:      kind,
		TimeoutSeconds: timeoutSec,
	}
	switch kind {
	case "http":
		workSpec.URL = target
		workSpec.Method = http.MethodGet
		if spec.ExpectedCode > 0 {
			workSpec.ExpectStatusMin = spec.ExpectedCode
			workSpec.ExpectStatusMax = spec.ExpectedCode
		}
		workSpec.ExpectBodyContains = spec.ExpectedContent
	case "tcp":
		h, pStr, splitErr := net.SplitHostPort(strings.TrimSpace(target))
		if splitErr != nil {
			h = "127.0.0.1"
			pStr = strings.TrimPrefix(strings.TrimSpace(target), ":")
		}
		if h == "" {
			h = "127.0.0.1"
		}
		port, pErr := strconv.Atoi(pStr)
		if pErr != nil || port < 1 || port > 65535 {
			return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: fmt.Sprintf("节点 TCP 检查端口无效：%s", target)}, nil
		}
		workSpec.Host = h
		workSpec.Port = port
	case "process":
		if strings.HasPrefix(target, "regex:") {
			workSpec.ProcessPattern = strings.TrimSpace(strings.TrimPrefix(target, "regex:"))
		} else {
			workSpec.ProcessName = strings.TrimSpace(target)
		}
		workSpec.MinInstances = 1
	case "script":
		// Resolve registered ops_scripts entry (prefer matching product version script digest when versionId is known).
		var wantDigest string
		if strings.TrimSpace(versionID) != "" {
			_ = s.DB.QueryRowContext(ctx, `SELECT lower(coalesce(sha256,'')) FROM delivery_version_scripts WHERE version_id=$1 AND script_name=$2 LIMIT 1`, versionID, target).Scan(&wantDigest)
		}
		var scriptType, scriptSHA, execUser string
		var rulesRaw []byte
		var qerr error
		if wantDigest != "" {
			qerr = envDB.QueryRowContext(ctx, `SELECT coalesce(type,'shell'), lower(coalesce(sha256,'')), coalesce(execute_user,''), coalesce(param_rules,'{}'::jsonb)
FROM ops_scripts WHERE lower(coalesce(script_status,''))='approved' AND lower(coalesce(sha256,''))=$1
ORDER BY registry_revision DESC, created_date DESC, id DESC LIMIT 1`, wantDigest).Scan(&scriptType, &scriptSHA, &execUser, &rulesRaw)
		} else {
			qerr = envDB.QueryRowContext(ctx, `SELECT coalesce(type,'shell'), lower(coalesce(sha256,'')), coalesce(execute_user,''), coalesce(param_rules,'{}'::jsonb)
FROM ops_scripts WHERE lower(coalesce(script_status,''))='approved' AND (script_name=$1 OR lower(coalesce(sha256,''))=lower($1))
ORDER BY registry_revision DESC, created_date DESC, id DESC LIMIT 1`, target).Scan(&scriptType, &scriptSHA, &execUser, &rulesRaw)
		}
		if qerr != nil {
			if errors.Is(qerr, sql.ErrNoRows) {
				return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: fmt.Sprintf("节点检查脚本 %q 未在当前环境登记", target)}, nil
			}
			return execution.DispatchResult{}, fmt.Errorf("查询节点检查脚本 %q 失败: %w", target, qerr)
		}
		scriptType = agentproto.CanonicalScriptType(scriptType)
		if scriptType == "" {
			scriptType = "shell"
		}
		workSpec.ScriptType = scriptType
		workSpec.ScriptDigest = scriptSHA
		workSpec.ScriptUser = execUser
		workSpec.ScriptArgs, err = (scriptEnvironment{
			action: "check", service: serviceName, version: versionStr, host: host,
		}).parameters(rulesRaw, params)
		if err != nil {
			return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: err.Error()}, nil
		}
	}
	if !workSpec.Valid() {
		return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: fmt.Sprintf("节点检查参数无效（种类 %s，目标 %s）", kind, target)}, nil
	}

	opTimeout := timeoutSec + 15
	if opTimeout < 20 {
		opTimeout = 20
	}
	opWork := agentproto.OperationWork{
		Timeout:      opTimeout,
		User:         workSpec.ScriptUser,
		ServiceCheck: workSpec,
	}
	tx, err := envDB.BeginTx(ctx, nil)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	defer tx.Rollback()
	agentTarget, err := resolveKernelAgentTargetTx(ctx, tx, envID, host)
	if err != nil {
		return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: err.Error()}, nil
	}
	targetID, err := ops.QueueNodeCheckTx(ctx, tx, ops.NodeCheck{
		Name: "kernel:serviceCheck:" + spec.Name, Actor: "execution-kernel", Parent: req.RunID,
		Origin: req.RunID + "/" + req.StepID + "/" + req.TargetID + "/" + strconv.Itoa(req.AttemptNo),
		NodeID: agentTarget.NodeID, HostName: agentTarget.HostName, Address: agentTarget.Address, KeyHash: agentTarget.CredentialHash,
		Work: opWork, Deadline: time.Duration(opTimeout+30) * time.Second,
	})
	if err != nil {
		return execution.DispatchResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return execution.DispatchResult{}, err
	}
	return execution.DispatchResult{
		Done:        false,
		Status:      execution.StatusRunning,
		ExternalRef: "basic:" + envID + ":" + targetID,
		Message:     fmt.Sprintf("已下发节点服务检查至 %s", host),
	}, nil
}

// executePlatformHTTPOrTCPCheck runs one platform-side HTTP or TCP/DB service check.
func (s *Server) executePlatformHTTPOrTCPCheck(ctx context.Context, spec version.CheckSpec, target, username, password string) workflow.CheckOutcome {
	start := time.Now()
	out := workflow.CheckOutcome{
		Name:      spec.Name,
		Kind:      spec.Kind,
		Execution: "platform",
		Target:    target,
	}
	timeout := time.Duration(spec.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 10 * time.Second
	}

	switch strings.ToLower(strings.TrimSpace(spec.Kind)) {
	case "tcp":
		scheme, _, _ := strings.Cut(target, ":")
		switch strings.ToLower(scheme) {
		case "jdbc", "postgres", "postgresql":
			out.Target = "PostgreSQL"
			dsn, err := sqlstep.TargetDSN(target, strings.TrimSpace(username), password)
			if err != nil {
				out.Message = err.Error()
				out.LatencyMS = time.Since(start).Milliseconds()
				return out
			}
			connector, err := pq.NewConnector(dsn)
			if err != nil {
				out.Message = "数据库连接串无效"
				out.LatencyMS = time.Since(start).Milliseconds()
				return out
			}
			connector.Dialer(&kernelPQDialer{ctx: ctx})
			db := sql.OpenDB(connector)
			defer db.Close()
			pCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			if err := db.PingContext(pCtx); err != nil {
				out.Message = "数据库连接检查失败，请核对连接参数和网络"
			} else {
				out.Passed = true
				out.Message = "目标 PostgreSQL 连通性检查通过"
			}
			out.LatencyMS = time.Since(start).Milliseconds()
			return out
		}
		conn, err := outbound.DialContext(nil, outbound.Purpose{Name: "service-check-tcp"}, timeout)(ctx, "tcp", target)
		if err != nil {
			out.Message = "TCP 探活失败: " + err.Error()
		} else {
			_ = conn.Close()
			out.Passed = true
			out.Message = "TCP 端口探活通过"
		}
		out.LatencyMS = time.Since(start).Milliseconds()
		return out

	case "http":
		client := outbound.NewClient(nil, outbound.Purpose{Name: "service-check-http"}, timeout)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			out.Message = "构造 HTTP 检查请求失败: " + err.Error()
			out.LatencyMS = time.Since(start).Milliseconds()
			return out
		}
		resp, err := client.Do(req)
		if err != nil {
			out.Message = "HTTP 检查请求失败: " + err.Error()
			out.LatencyMS = time.Since(start).Milliseconds()
			return out
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		wantCode := spec.ExpectedCode
		if wantCode <= 0 {
			wantCode = http.StatusOK
		}
		if resp.StatusCode != wantCode {
			out.Message = fmt.Sprintf("HTTP 状态码 %d 不等于预期 %d", resp.StatusCode, wantCode)
		} else if spec.ExpectedContent != "" && !strings.Contains(string(body), spec.ExpectedContent) {
			out.Message = "HTTP 响应体未包含预期内容"
		} else {
			out.Passed = true
			out.Message = fmt.Sprintf("HTTP %d 校验通过", resp.StatusCode)
		}
		out.LatencyMS = time.Since(start).Milliseconds()
		return out

	default:
		out.Message = fmt.Sprintf("不支持的检查种类：%s", spec.Kind)
		out.LatencyMS = time.Since(start).Milliseconds()
		return out
	}
}

func nonEmptyJSON(s string) string {
	if strings.TrimSpace(s) == "" {
		return "{}"
	}
	return s
}

func (s *Server) snapshotParams(ctx context.Context, snapshot, version, service, kind string) (map[string]string, error) {
	snap, err := workflow.LoadParamSnapshotByID(ctx, s.DB, s.options.Delivery.CredentialKey, snapshot)
	if err != nil {
		return nil, fmt.Errorf("加载参数快照失败: %w", err)
	}
	return site.ParamsForService(snap.Plain, version, service, kind), nil
}
