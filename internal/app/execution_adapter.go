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
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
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
// Go Agent signed runscript & sendFile, and platform/node serviceCheck) into the
// P5-15 unified Execution Kernel.
func (s *Server) buildExecutionAdapter() execution.TemplateStepAdapter {
	root := s.platformServer()
	supported := map[string]bool{
		"sqlTool":      true,
		"script":       true,
		"sendFile":     true,
		"sendArtifact": true,
		"serviceCheck": true,
	}
	return execution.TemplateStepAdapter{
		UpdateConfig: root.configUpdateAdapter(),
		Supports: func(stepType string) bool {
			return supported[stepType] || hoststep.Fields(stepType) != nil
		},
		Dispatch: func(ctx context.Context, stepType string, req execution.DispatchRequest) (execution.DispatchResult, error) {
			if hoststep.Fields(stepType) != nil {
				target, err := root.OpenEnvironment(ctx, req.EnvID)
				if err != nil {
					return execution.DispatchResult{}, hoststep.ErrPlan
				}
				return hostaction.Dispatch(ctx, target.DB, target.LegacyAppID(), stepType, req)
			}
			switch stepType {
			case "sqlTool":
				return root.dispatchKernelSQLTool(ctx, req)
			case "script":
				return root.dispatchKernelHostScript(ctx, req)
			case "sendFile":
				return root.dispatchKernelSendFile(ctx, req)
			case "sendArtifact":
				return root.dispatchKernelSendArtifact(ctx, req)
			case "serviceCheck":
				return root.dispatchKernelServiceCheck(ctx, req)
			default:
				return execution.DispatchResult{}, fmt.Errorf("步骤类型 %s 尚未配置后端执行适配器", stepType)
			}
		},
		Query: func(ctx context.Context, stepType string, req execution.QueryRequest) (execution.QueryResult, error) {
			if hoststep.Fields(stepType) != nil {
				target, err := root.OpenEnvironment(ctx, req.EnvID)
				if err != nil {
					return execution.QueryResult{}, hoststep.ErrPlan
				}
				return hostaction.Query(ctx, target.DB, target.LegacyAppID(), stepType, req)
			}
			if strings.HasPrefix(req.ExternalRef, "basic:") {
				return root.queryKernelBasicTarget(ctx, req.ExternalRef)
			}
			return execution.QueryResult{Done: true, Status: execution.StatusFailed, Message: "未知外部执行引用: " + req.ExternalRef}, nil
		},
		Cancel: func(ctx context.Context, stepType string, req execution.CancelRequest) error {
			if hoststep.Fields(stepType) != nil {
				target, err := root.OpenEnvironment(ctx, req.EnvID)
				if err != nil {
					return hoststep.ErrPlan
				}
				return hostaction.Cancel(ctx, target.DB, target.LegacyAppID(), req)
			}
			if strings.HasPrefix(req.ExternalRef, "basic:") {
				return root.cancelKernelBasicTarget(ctx, req.ExternalRef)
			}
			return nil
		},
	}
}

func (s *Server) dispatchKernelSQLTool(ctx context.Context, req execution.DispatchRequest) (result execution.DispatchResult, dispatchErr error) {
	var in struct {
		VersionID               string                     `json:"versionId"`
		ServiceName             string                     `json:"serviceName"`
		ParamSnapshotID         string                     `json:"paramSnapshotId"`
		ConnectionURL           string                     `json:"connectionUrl"`
		Username                string                     `json:"username"`
		Password                string                     `json:"password"`
		ConnectionRef           string                     `json:"connectionRef"`
		ConnectionURLParam      string                     `json:"connectionUrlParam"`
		ConnectionUserParam     string                     `json:"connectionUserParam"`
		ConnectionPasswordParam string                     `json:"connectionPasswordParam"`
		SQLFile                 string                     `json:"sqlFile"`
		SQLContent              string                     `json:"sqlContent"`
		SQLVersion              string                     `json:"sqlVersion"`
		IsRollback              bool                       `json:"isRollback"`
		RollbackChain           []workflow.SQLRollbackStep `json:"rollbackChain"`
		RollbackFromVersion     string                     `json:"rollbackFromSqlVersion"`
		TimeoutSeconds          int                        `json:"timeoutSeconds"`
	}
	if err := json.Unmarshal(req.StepInput, &in); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("sqlTool 输入解析失败: %w", err)
	}
	if in.IsRollback {
		chain, err := s.WorkflowService().LoadRollbackDispatch(ctx, req, in.ServiceName, in.ParamSnapshotID, in.RollbackChain)
		if err != nil {
			return execution.DispatchResult{}, err
		}
		first := chain[0]
		if first.VersionID != in.VersionID || first.SQLFile != in.SQLFile || first.RollbackFromSQLVersion != in.RollbackFromVersion ||
			chain[len(chain)-1].SQLVersion != in.SQLVersion || in.SQLContent != "" || in.ParamSnapshotID == "" ||
			in.ConnectionURL != "" || in.Username != "" || in.Password != "" ||
			first.Connection.RegisteredName() != in.ConnectionRef || first.Connection.URLParam != in.ConnectionURLParam || first.Connection.UserParam != in.ConnectionUserParam || first.Connection.PasswordParam != in.ConnectionPasswordParam {
			return execution.DispatchResult{}, errors.New("回退脚本、SQL 版本或数据库连接与计划不符")
		}
		in.RollbackChain = chain
	}
	if in.ConnectionRef != "" {
		if in.ConnectionURL != "" || in.Username != "" || in.Password != "" || in.ConnectionURLParam != "" || in.ConnectionUserParam != "" || in.ConnectionPasswordParam != "" {
			return execution.DispatchResult{}, errors.New("登记连接不能同时指定其他数据库连接信息")
		}
		if in.ParamSnapshotID == "" {
			return s.dispatchDatabaseScript(ctx, req)
		}
	}
	if in.ConnectionRef == "" && strings.TrimSpace(in.ParamSnapshotID) != "" {
		credKey := s.options.Delivery.CredentialKey
		if credKey == "" && s.siteSvc != nil {
			credKey = s.siteSvc.CredentialKey
		}
		snap, err := workflow.LoadParamSnapshotByID(ctx, s.DB, credKey, in.ParamSnapshotID)
		if err != nil {
			return execution.DispatchResult{}, fmt.Errorf("加载 sqlTool 参数快照失败: %w", err)
		}
		flat := workflow.FlattenSnapshotParams(snap.Plain, in.ServiceName)
		urlKey := strings.TrimSpace(in.ConnectionURLParam)
		if urlKey == "" {
			urlKey = "DB_JDBC_URL"
		}
		userKey := strings.TrimSpace(in.ConnectionUserParam)
		if userKey == "" && strings.TrimSpace(in.ConnectionURLParam) == "" {
			userKey = "DB_USERNAME"
		}
		passKey := strings.TrimSpace(in.ConnectionPasswordParam)
		if passKey == "" && strings.TrimSpace(in.ConnectionURLParam) == "" {
			passKey = "DB_PASSWORD"
		}
		if strings.TrimSpace(in.ConnectionURL) == "" {
			in.ConnectionURL = strings.TrimSpace(flat[urlKey])
		}
		if strings.TrimSpace(in.Username) == "" && userKey != "" {
			in.Username = strings.TrimSpace(flat[userKey])
		}
		if in.Password == "" && passKey != "" {
			in.Password = flat[passKey]
		}
	}
	if in.ConnectionRef == "" && strings.TrimSpace(in.ConnectionURL) == "" {
		return execution.DispatchResult{}, errors.New("sqlTool 缺少目标数据库连接串（connectionUrl）")
	}
	sqlText := strings.TrimSpace(in.SQLContent)
	if sqlText == "" && !in.IsRollback {
		// B16 #5: Load forward SQL from the immutable, SHA-256 verified version store.
		if strings.TrimSpace(in.VersionID) == "" || strings.TrimSpace(in.ServiceName) == "" {
			return execution.DispatchResult{}, errors.New("sqlTool 缺少 sqlContent 或版本库引用（versionId / serviceName）")
		}
		kind := "sql"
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
	if in.ConnectionRef != "" {
		c, err := s.registeredDatabase(ctx, req.EnvID, in.ConnectionRef)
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
		dsn, _, err := sqlstep.TargetDSN(in.ConnectionURL, in.Username, in.Password, "")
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

type kernelAgentTarget struct {
	nodeID    string
	nodeEnv   string
	nodeName  string
	nodeAddr  string
	tokenHash string
}

// resolveKernelAgentTargetTx enforces unified host-channel resolution (Go Agent only,
// fail-closed on Salt-only hosts, retired CMDB/inventory/node assets, or duplicate nodes).
func resolveKernelAgentTargetTx(ctx context.Context, tx *sql.Tx, envID, host string) (kernelAgentTarget, error) {
	resolved, err := execpkg.ResolveHostChannelsTx(ctx, tx, envID, []execpkg.Target{{HostName: host, Environment: envID}}, false)
	if err != nil {
		if errors.Is(err, execpkg.ErrHostRetired) {
			return kernelAgentTarget{}, fmt.Errorf("目标主机 %s 已停用或退役，拒绝执行", host)
		}
		if errors.Is(err, execpkg.ErrHostUnregistered) {
			return kernelAgentTarget{}, fmt.Errorf("目标主机 %s 未唯一登记可用的 Go Agent，拒绝执行", host)
		}
		return kernelAgentTarget{}, errors.New("核验目标主机执行通道失败")
	}
	if len(resolved) != 1 || resolved[0].Channel != execpkg.ChannelAgent || resolved[0].NodeID == "" || resolved[0].CredentialHash == "" {
		return kernelAgentTarget{}, fmt.Errorf("目标主机 %s 未唯一登记可用的 Go Agent，拒绝执行", host)
	}
	t := kernelAgentTarget{
		nodeID:    resolved[0].NodeID,
		nodeEnv:   resolved[0].NodeEnvironment,
		nodeName:  resolved[0].HostName,
		tokenHash: resolved[0].CredentialHash,
	}
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(address,'') FROM node_agents
WHERE project_id=$1 AND id=$2 AND name=$3 AND disabled_at IS NULL AND retired_at IS NULL`,
		envID, t.nodeID, t.nodeName).Scan(&t.nodeAddr); err != nil {
		return kernelAgentTarget{}, fmt.Errorf("目标主机 %s 未唯一登记可用的 Go Agent，拒绝执行", host)
	}
	return t, nil
}

func (s *Server) dispatchKernelHostScript(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	var in struct {
		ServiceName     string            `json:"serviceName"`
		Version         string            `json:"version"`
		FromVersion     string            `json:"fromVersion"`
		Action          string            `json:"action"`
		ArtifactDir     string            `json:"artifactDir"`
		ParamSnapshotID string            `json:"paramSnapshotId"`
		ScriptID        string            `json:"scriptId"`
		ScriptName      string            `json:"scriptName"`
		ScriptType      string            `json:"scriptType"`
		ScriptDigest    string            `json:"scriptDigest"`
		ScriptContent   string            `json:"scriptContent"`
		ExecuteUser     string            `json:"executeUser"`
		Timeout         int               `json:"timeout"`
		Params          map[string]string `json:"params"`
	}
	if err := json.Unmarshal(req.StepInput, &in); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("script 输入解析失败: %w", err)
	}
	host := strings.TrimSpace(req.TargetKey)
	if host == "" {
		return execution.DispatchResult{}, errors.New("script 步骤缺少目标主机")
	}
	digest := strings.ToLower(strings.TrimSpace(in.ScriptDigest))
	if digest == "" && strings.TrimSpace(in.ScriptContent) != "" {
		digest = agentproto.ScriptContentDigest(in.ScriptContent)
	}
	if digest == "" {
		return execution.DispatchResult{}, errors.New("script 步骤缺少已登记脚本摘要（scriptDigest）")
	}

	if in.Action == "uninstall" {
		if err := s.WorkflowService().CheckRemovalDispatch(ctx, req); err != nil {
			return execution.DispatchResult{}, err
		}
	}

	flatParams := map[string]string{}
	if strings.TrimSpace(in.ParamSnapshotID) != "" {
		credKey := s.options.Delivery.CredentialKey
		if credKey == "" && s.siteSvc != nil {
			credKey = s.siteSvc.CredentialKey
		}
		snap, serr := workflow.LoadParamSnapshotByID(ctx, s.DB, credKey, in.ParamSnapshotID)
		if serr != nil {
			return execution.DispatchResult{}, fmt.Errorf("加载脚本参数快照失败: %w", serr)
		}
		flatParams = workflow.FlattenSnapshotParams(snap.Plain, in.ServiceName)
	}
	for k, v := range in.Params {
		if _, exists := flatParams[k]; !exists {
			flatParams[k] = v
		}
	}

	target, err := s.OpenEnvironment(ctx, req.EnvID)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	appID := target.LegacyAppID()

	tx, err := target.DB.BeginTx(ctx, nil)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	defer tx.Rollback()

	agentTarget, err := resolveKernelAgentTargetTx(ctx, tx, req.EnvID, host)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	nodeID, nodeEnv, nodeName, nodeAddr, tokenHash := agentTarget.nodeID, agentTarget.nodeEnv, agentTarget.nodeName, agentTarget.nodeAddr, agentTarget.tokenHash

	// Verify script is registered in ops_scripts (latest revision wins), matches digest,
	// satisfies environment script risk rules, and read its registered param_rules (B01/Z5/W05).
	var execUser, scriptType, scriptContent string
	var rawParamRules []byte
	if req.StepKey == "command-exec" || req.StepKey == execution.StepCommandWithParams {
		script, lookupErr := jobsapi.ResolveCommandRegistration(ctx, tx, appID, digest, in.ScriptID, in.ScriptName, in.ScriptType, in.ExecuteUser)
		if lookupErr != nil {
			return execution.DispatchResult{}, errors.New("脚本登记、执行账号或摘要已变化，请重新选择")
		}
		execUser, scriptType, scriptContent, rawParamRules = script.User, script.Kind, script.Content, script.Rules
	} else if err := tx.QueryRowContext(ctx, `SELECT coalesce(execute_user,''), coalesce(type,'shell'), coalesce(content,''), coalesce(param_rules,'{}'::jsonb)
FROM ops_scripts WHERE appid=$1 AND lower(sha256)=$2 AND script_status='approved'
ORDER BY registry_revision DESC, created_date DESC, id DESC LIMIT 1`,
		appID, digest).Scan(&execUser, &scriptType, &scriptContent, &rawParamRules); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("脚本 %s（摘要 %s）在当前环境尚未登记，拒绝下发", in.ScriptName, digest[:min(12, len(digest))])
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

	// B01 + B05: Populate OperationWork.Parameters from frozen parameter snapshot + 6 fixed platform vars
	// strictly matching the registered param_rules keys. Reject values > 2048 bytes with file-delivery hint.
	paramRules := map[string]string{}
	if len(rawParamRules) > 0 {
		_ = json.Unmarshal(rawParamRules, &paramRules)
	}
	normAction := strings.ToLower(strings.TrimSpace(in.Action))
	switch normAction {
	case "upgrade", "rollback", "uninstall":
	default:
		normAction = "install"
	}
	fixedVars := map[string]string{
		"HIOPS_ACTION":       normAction,
		"HIOPS_SERVICE":      strings.TrimSpace(in.ServiceName),
		"HIOPS_VERSION":      strings.TrimSpace(in.Version),
		"HIOPS_FROM_VERSION": strings.TrimSpace(in.FromVersion),
		"HIOPS_HOST":         nodeName,
		"HIOPS_ARTIFACT_DIR": strings.TrimSpace(in.ArtifactDir),
	}
	workParams := make(map[string]string, len(paramRules))
	for key := range paramRules {
		var val string
		if fv, isFixed := fixedVars[key]; isFixed {
			val = fv
		} else {
			val = flatParams[key]
		}
		if len(val) > 2048 {
			return execution.DispatchResult{}, fmt.Errorf("参数 %s 长度（%d 字节）超过环境变量 2048 字节上限，请改用文件型制品下发", key, len(val))
		}
		workParams[key] = val
	}

	jobID := store.UID()
	taskID := store.UID()
	targetID := store.UID()
	work := agentproto.OperationWork{
		User:         execUser,
		Timeout:      timeout,
		ScriptType:   scriptType,
		ScriptDigest: digest,
		Parameters:   workParams,
	}
	paramsJSON, _ := json.Marshal(work)
	fpSum := sha256.Sum256([]byte("kernel:" + req.RunID + ":" + req.StepID + ":" + host + ":" + req.IdempotencyKey))
	fp := hex.EncodeToString(fpSum[:])

	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,four_name,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,$2,$3,'runscript','running',$4,$5,1,$6,'execution-kernel','execution-kernel',clock_timestamp(),clock_timestamp(),clock_timestamp())`,
		jobID, "kernel:"+in.ScriptName, appID, publicScriptContent(req.StepKey, paramsJSON), timeout, req.RunID,
	); err != nil {
		return execution.DispatchResult{}, err
	}
	// Give ops_basic_jobs.deadline a +30s grace window beyond work.Timeout so the Agent's
	// timeout receipt ("脚本执行超时（N 秒）") is always accepted cleanly before server expiry (B04).
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_basic_jobs(job,kind,parameters,requester,request_key,fingerprint,deadline)
 VALUES($1,'runscript',$2,'execution-kernel',NULL,$3,clock_timestamp()+make_interval(secs=>$4))`,
		jobID, string(paramsJSON), fp, timeout+30,
	); err != nil {
		return execution.DispatchResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_tasks(id,job_oid,status,task_type,order_by_task,timeout_second,created_date)
 VALUES($1,$2,'new','runscript',1,$3,clock_timestamp())`, taskID, jobID, timeout); err != nil {
		return execution.DispatchResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_task_hosts(task_oid,host_name) VALUES($1,$2)`, taskID, nodeName); err != nil {
		return execution.DispatchResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_basic_targets(id,job,task,node_id,node_name,address,environment,credential_hash,ordinal,status,transport)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,1,'queued','agent')`,
		targetID, jobID, taskID, nodeID, nodeName, nodeAddr, nodeEnv, tokenHash,
	); err != nil {
		return execution.DispatchResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return execution.DispatchResult{}, err
	}
	return execution.DispatchResult{
		Done:        false,
		Status:      execution.StatusRunning,
		ExternalRef: "basic:" + req.EnvID + ":" + targetID,
		Message:     fmt.Sprintf("已下发脚本 %s 到节点 %s", in.ScriptName, nodeName),
	}, nil
}

// Legacy job lists and details return ops_jobs.content. The agent still
// receives the unmodified work via ops_basic_jobs.parameters.
func publicScriptContent(step string, work []byte) string {
	if step == execution.StepCommandWithParams {
		return "{}"
	}
	return string(work)
}

// The operation work and payload stay private. Legacy job content and the
// initial execution event must not disclose the repository target.
func fileDispatchProjection(step, hash, host, path string, params []byte) (fingerprint, content, message string) {
	if step == execution.StepRepositoryFile {
		return ops.RepositoryFileFingerprint + hash, "{}", "已提交仓库文件分发"
	}
	return hash, string(params), fmt.Sprintf("已下发文件到 %s:%s", host, path)
}

func (s *Server) dispatchKernelSendFile(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	var in struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		User    string `json:"user"`
		Group   string `json:"group"`
		Mode    int    `json:"mode"`
		Timeout int    `json:"timeout"`
	}
	if err := json.Unmarshal(req.StepInput, &in); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("sendFile 输入解析失败: %w", err)
	}
	host := strings.TrimSpace(req.TargetKey)
	if host == "" || strings.TrimSpace(in.Path) == "" {
		return execution.DispatchResult{}, errors.New("sendFile 步骤缺少目标主机或目标路径")
	}
	target, err := s.OpenEnvironment(ctx, req.EnvID)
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
		Timeout: timeout,
	}
	paramsJSON, _ := json.Marshal(work)
	jobID, taskID, targetID := store.UID(), store.UID(), store.UID()
	fpSum := sha256.Sum256([]byte("sendfile:" + req.RunID + ":" + req.StepID + ":" + host + ":" + in.Path))

	tx, err := target.DB.BeginTx(ctx, nil)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	defer tx.Rollback()
	agentTarget, err := resolveKernelAgentTargetTx(ctx, tx, req.EnvID, host)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	nodeID, nodeEnv, nodeName, nodeAddr, tokenHash := agentTarget.nodeID, agentTarget.nodeEnv, agentTarget.nodeName, agentTarget.nodeAddr, agentTarget.tokenHash
	fp, publicContent, message := fileDispatchProjection(req.StepKey, hex.EncodeToString(fpSum[:]), nodeName, in.Path, paramsJSON)
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,four_name,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,$2,$3,'sendfile','running',$4,$5,1,$6,'execution-kernel','execution-kernel',clock_timestamp(),clock_timestamp(),clock_timestamp())`,
		jobID, "kernel:sendfile", target.LegacyAppID(), publicContent, timeout, req.RunID); err != nil {
		return execution.DispatchResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_basic_jobs(job,kind,parameters,payload,size_bytes,digest,requester,request_key,fingerprint,deadline)
 VALUES($1,'sendfile',$2,$3,$4,$5,'execution-kernel',NULL,$6,clock_timestamp()+make_interval(secs=>$7))`,
		jobID, string(paramsJSON), payload, len(payload), digest, fp, timeout); err != nil {
		return execution.DispatchResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_tasks(id,job_oid,status,task_type,order_by_task,timeout_second,created_date)
 VALUES($1,$2,'new','sendfile',1,$3,clock_timestamp())`, taskID, jobID, timeout); err != nil {
		return execution.DispatchResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_task_hosts(task_oid,host_name) VALUES($1,$2)`, taskID, nodeName); err != nil {
		return execution.DispatchResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_basic_targets(id,job,task,node_id,node_name,address,environment,credential_hash,ordinal,status,transport)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,1,'queued','agent')`,
		targetID, jobID, taskID, nodeID, nodeName, nodeAddr, nodeEnv, tokenHash); err != nil {
		return execution.DispatchResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return execution.DispatchResult{}, err
	}
	return execution.DispatchResult{
		Done:        false,
		Status:      execution.StatusRunning,
		ExternalRef: "basic:" + req.EnvID + ":" + targetID,
		Message:     message,
	}, nil
}

// dispatchKernelSendArtifact queues a streaming stage-artifact download work order on Go Agent (B02 Step 2).
func (s *Server) dispatchKernelSendArtifact(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	var in struct {
		Action      string `json:"action"`
		VersionID   string `json:"versionId"`
		ArtifactID  string `json:"artifactId"`
		Filename    string `json:"filename"`
		Product     string `json:"product"`
		Version     string `json:"version"`
		ServiceName string `json:"serviceName"`
		StageRoot   string `json:"stageRoot"`
		Timeout     int    `json:"timeout"`
	}
	if err := json.Unmarshal(req.StepInput, &in); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("sendArtifact 输入解析失败: %w", err)
	}
	host := strings.TrimSpace(req.TargetKey)
	if host == "" || strings.TrimSpace(in.VersionID) == "" || strings.TrimSpace(in.ArtifactID) == "" {
		return execution.DispatchResult{}, errors.New("sendArtifact 步骤缺少目标主机、版本编号或制品编号")
	}
	if in.Action == "uninstall" {
		if err := s.WorkflowService().CheckRemovalDispatch(ctx, req); err != nil {
			return execution.DispatchResult{}, err
		}
	}
	var storageLoc, artSHA, artPath, artName string
	var artSize int64
	if err := s.DB.QueryRowContext(ctx, `SELECT coalesce(storage_location,''), lower(coalesce(sha256,'')), coalesce(size_bytes,0), coalesce(rel_path,''), coalesce(name,'')
FROM delivery_version_artifacts WHERE version_id=$1 AND artifact_id=$2 LIMIT 1`, in.VersionID, in.ArtifactID).Scan(
		&storageLoc, &artSHA, &artSize, &artPath, &artName,
	); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("版本制品 %s 不存在: %w", in.ArtifactID, err)
	}
	if strings.TrimSpace(storageLoc) == "" || len(artSHA) != 64 {
		return execution.DispatchResult{}, fmt.Errorf("制品 %s 缺少有效存储位置或 SHA-256 摘要", in.ArtifactID)
	}
	if _, err := os.Stat(storageLoc); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("制品 %s 存储文件不可访问: %w", in.ArtifactID, err)
	}

	target, err := s.OpenEnvironment(ctx, req.EnvID)
	if err != nil {
		return execution.DispatchResult{}, err
	}

	stageRoot := strings.TrimSpace(in.StageRoot)
	if stageRoot == "" {
		stageRoot = environment.DefaultStageRoot
	}
	filename := strings.TrimSpace(in.Filename)
	if filename == "" {
		filename = filepath.Base(filepath.FromSlash(artPath))
	}
	if filename == "" || filename == "." || filename == "/" {
		filename = artName
	}
	relPath := path.Join(strings.TrimSpace(in.Product), strings.TrimSpace(in.Version), strings.TrimSpace(in.ServiceName), filename)
	timeout := in.Timeout
	if timeout <= 0 {
		timeout = 600
	}
	work := agentproto.OperationWork{
		Timeout: timeout,
		StageArtifact: &agentproto.StageArtifactWork{
			StageRoot:  stageRoot,
			RelPath:    relPath,
			VersionID:  in.VersionID,
			ArtifactID: in.ArtifactID,
		},
	}
	paramsJSON, _ := json.Marshal(work)
	jobID, taskID, targetID := store.UID(), store.UID(), store.UID()
	fpSum := sha256.Sum256([]byte("stage-artifact:" + req.RunID + ":" + req.StepID + ":" + host + ":" + in.ArtifactID + ":" + req.IdempotencyKey))
	fp := hex.EncodeToString(fpSum[:])

	tx, err := target.DB.BeginTx(ctx, nil)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	defer tx.Rollback()
	agentTarget, err := resolveKernelAgentTargetTx(ctx, tx, req.EnvID, host)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	nodeID, nodeEnv, nodeName, nodeAddr, tokenHash := agentTarget.nodeID, agentTarget.nodeEnv, agentTarget.nodeName, agentTarget.nodeAddr, agentTarget.tokenHash
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,four_name,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,$2,$3,'sendfile','running',$4,$5,1,$6,'execution-kernel','execution-kernel',clock_timestamp(),clock_timestamp(),clock_timestamp())`,
		jobID, "kernel:sendArtifact:"+filename, target.LegacyAppID(), string(paramsJSON), timeout, req.RunID); err != nil {
		return execution.DispatchResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_basic_jobs(job,kind,parameters,payload,size_bytes,digest,requester,request_key,fingerprint,deadline)
 VALUES($1,'sendfile',$2,NULL,$3,$4,'execution-kernel',NULL,$5,clock_timestamp()+make_interval(secs=>$6))`,
		jobID, string(paramsJSON), artSize, artSHA, fp, timeout); err != nil {
		return execution.DispatchResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_tasks(id,job_oid,status,task_type,order_by_task,timeout_second,created_date)
 VALUES($1,$2,'new','sendfile',1,$3,clock_timestamp())`, taskID, jobID, timeout); err != nil {
		return execution.DispatchResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_task_hosts(task_oid,host_name) VALUES($1,$2)`, taskID, nodeName); err != nil {
		return execution.DispatchResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_basic_targets(id,job,task,node_id,node_name,address,environment,credential_hash,ordinal,status,transport)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,1,'queued','agent')`,
		targetID, jobID, taskID, nodeID, nodeName, nodeAddr, nodeEnv, tokenHash); err != nil {
		return execution.DispatchResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return execution.DispatchResult{}, err
	}
	return execution.DispatchResult{
		Done:        false,
		Status:      execution.StatusRunning,
		ExternalRef: "basic:" + req.EnvID + ":" + targetID,
		Message:     fmt.Sprintf("已下发制品 %s 到 %s:%s/%s", filename, nodeName, stageRoot, relPath),
	}, nil
}

// sendKernelStageArtifact streams a product-version artifact directly from local storage to Go Agent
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
	if err := s.DB.QueryRowContext(r.Context(), `SELECT coalesce(storage_location,'')
FROM delivery_version_artifacts WHERE version_id=$1 AND artifact_id=$2 LIMIT 1`,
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
	s.platformServer().stageArtifactDownloads.Add(1)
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
	target, err := s.OpenEnvironment(ctx, envID)
	if err != nil {
		return execution.QueryResult{}, err
	}
	var status, receipt string
	if err := target.DB.QueryRowContext(ctx, `SELECT status, coalesce(receipt::text,'') FROM ops_basic_targets WHERE id=$1`, targetID).Scan(&status, &receipt); err != nil {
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
	target, err := s.OpenEnvironment(ctx, parts[1])
	if err != nil {
		return err
	}
	// Queued targets not yet claimed by Agent can be canceled immediately.
	res, err := target.DB.ExecContext(ctx, `UPDATE ops_basic_targets SET status='canceled', finished_at=clock_timestamp() WHERE id=$1 AND status='queued'`, parts[2])
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	// Running targets already claimed by Agent receive cancel_requested_at so the Agent's
	// 5s heartbeat picks up "canceled", kills the process group, and reports the true final receipt (B20).
	_, err = target.DB.ExecContext(ctx, `UPDATE ops_basic_targets SET cancel_requested_at=COALESCE(cancel_requested_at, clock_timestamp()) WHERE id=$1 AND status='running'`, parts[2])
	return err
}

func (s *Server) dispatchKernelServiceCheck(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	var in struct {
		EnvID                   string            `json:"envId"`
		ProjectID               string            `json:"projectId"`
		ServiceName             string            `json:"serviceName"`
		VersionID               string            `json:"versionId"`
		Version                 string            `json:"version"`
		ParamSnapshotID         string            `json:"paramSnapshotId"`
		ExpectedReplicas        int               `json:"expectedReplicas"`
		Namespace               string            `json:"namespace"`
		ConnectionRef           string            `json:"connectionRef"`
		ConnectionURLParam      string            `json:"connectionUrlParam"`
		ConnectionUserParam     string            `json:"connectionUserParam"`
		ConnectionPasswordParam string            `json:"connectionPasswordParam"`
		Check                   version.CheckSpec `json:"check"`
		Params                  map[string]string `json:"params"`
	}
	if err := json.Unmarshal(req.StepInput, &in); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("serviceCheck 输入解析失败: %w", err)
	}
	envID := strings.TrimSpace(in.EnvID)
	if envID == "" {
		envID = req.EnvID
	}

	// B17 #8: Load frozen B05 parameter snapshot and merge environment -> service scope (service overrides env!).
	params := map[string]string{}
	if strings.TrimSpace(in.ParamSnapshotID) != "" {
		credKey := s.options.Delivery.CredentialKey
		if credKey == "" && s.siteSvc != nil {
			credKey = s.siteSvc.CredentialKey
		}
		snap, err := workflow.LoadParamSnapshotByID(ctx, s.DB, credKey, in.ParamSnapshotID)
		if err != nil {
			return execution.DispatchResult{}, fmt.Errorf("加载服务检查参数快照失败: %w", err)
		}
		for k, v := range workflow.FlattenSnapshotParams(snap.Plain, in.ServiceName) {
			params[k] = v
		}
	}
	for k, v := range in.Params {
		params[k] = v
	}
	if strings.TrimSpace(in.ConnectionURLParam) != "" {
		params["__HIOPS_CONN_URL_PARAM"] = strings.TrimSpace(in.ConnectionURLParam)
	}
	if strings.TrimSpace(in.ConnectionUserParam) != "" {
		params["__HIOPS_CONN_USER_PARAM"] = strings.TrimSpace(in.ConnectionUserParam)
	}
	if strings.TrimSpace(in.ConnectionPasswordParam) != "" {
		params["__HIOPS_CONN_PASS_PARAM"] = strings.TrimSpace(in.ConnectionPasswordParam)
	}

	target := in.Check.Target
	for k, v := range params {
		if strings.HasPrefix(k, "__HIOPS_") {
			continue
		}
		target = strings.ReplaceAll(target, "${"+k+"}", v)
	}

	kind := strings.ToLower(strings.TrimSpace(in.Check.Kind))
	execSide := strings.ToLower(strings.TrimSpace(in.Check.Execution))
	isContainer := strings.HasPrefix(req.TargetKey, "container:") || req.TargetKind == execution.TargetContainer
	isDatabase := strings.HasPrefix(req.TargetKey, "database:")

	failOutcome := func(msg string) (execution.DispatchResult, error) {
		out := workflow.CheckOutcome{
			Name:      in.Check.Name,
			Kind:      in.Check.Kind,
			Execution: in.Check.Execution,
			Target:    target,
			Passed:    false,
			Message:   msg,
		}
		raw, _ := json.Marshal(out)
		return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Output: raw, Message: msg}, nil
	}

	// B17 #4: Container targets support ONLY workload, http, tcp; reject all others!
	if isContainer {
		switch kind {
		case "workload":
			out := s.executeContainerWorkloadCheck(ctx, envID, in.ServiceName, in.Namespace, target, in.ExpectedReplicas, in.Check)
			raw, _ := json.Marshal(out)
			st := execution.StatusFailed
			if out.Passed {
				st = execution.StatusSucceeded
			}
			return execution.DispatchResult{Done: true, Status: st, Output: raw, Message: out.Message}, nil
		case "http", "tcp":
			out := s.executePlatformHTTPOrTCPCheck(ctx, in.Check, target, params)
			raw, _ := json.Marshal(out)
			st := execution.StatusFailed
			if out.Passed {
				st = execution.StatusSucceeded
			}
			return execution.DispatchResult{Done: true, Status: st, Output: raw, Message: out.Message}, nil
		default:
			return failOutcome(fmt.Sprintf("容器服务不支持该检查种类：%s", in.Check.Kind))
		}
	}

	// B17 #5: Database targets support ONLY tcp and manifest-declared connection checks!
	if isDatabase {
		switch kind {
		case "tcp", "connection":
			if in.ConnectionRef != "" && (kind == "connection" || strings.TrimSpace(target) == "") {
				target = in.ConnectionRef
				if envID != req.EnvID {
					return failOutcome("数据库连接环境不匹配")
				}
				c, err := s.registeredDatabase(ctx, req.EnvID, in.ConnectionRef)
				if err != nil || c.Ping(ctx) != nil {
					return failOutcome("本环境登记的数据库连接检查失败")
				}
				out := workflow.CheckOutcome{Name: in.Check.Name, Kind: kind, Execution: "platform", Target: target, Passed: true, Message: "已登记的数据库连接检查通过"}
				raw, _ := json.Marshal(out)
				return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Output: raw, Message: out.Message}, nil
			}
			if strings.TrimSpace(target) == "" || kind == "connection" {
				urlKey := strings.TrimSpace(params["__HIOPS_CONN_URL_PARAM"])
				if urlKey == "" {
					urlKey = "DB_JDBC_URL"
				}
				target = strings.TrimSpace(params[urlKey])
			}
			specCopy := in.Check
			specCopy.Kind = "tcp"
			out := s.executePlatformHTTPOrTCPCheck(ctx, specCopy, target, params)
			raw, _ := json.Marshal(out)
			st := execution.StatusFailed
			if out.Passed {
				st = execution.StatusSucceeded
			}
			return execution.DispatchResult{Done: true, Status: st, Output: raw, Message: out.Message}, nil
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
		out := s.executePlatformHTTPOrTCPCheck(ctx, in.Check, target, params)
		raw, _ := json.Marshal(out)
		st := execution.StatusFailed
		if out.Passed {
			st = execution.StatusSucceeded
		}
		return execution.DispatchResult{Done: true, Status: st, Output: raw, Message: out.Message}, nil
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
	credKey := s.options.Delivery.CredentialKey
	if credKey == "" && s.siteSvc != nil {
		credKey = s.siteSvc.CredentialKey
	}
	cluster, ok, err := environment.ResolveK8sCluster(ctx, s.DB, credKey, envID)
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
	envTarget, err := s.OpenEnvironment(ctx, envID)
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
			qerr = envTarget.DB.QueryRowContext(ctx, `SELECT coalesce(type,'shell'), lower(coalesce(sha256,'')), coalesce(execute_user,''), coalesce(param_rules,'{}'::jsonb)
FROM ops_scripts WHERE appid=$1 AND lower(coalesce(script_status,''))='approved' AND lower(coalesce(sha256,''))=$2
ORDER BY registry_revision DESC, created_date DESC, id DESC LIMIT 1`, envTarget.LegacyAppID(), wantDigest).Scan(&scriptType, &scriptSHA, &execUser, &rulesRaw)
		} else {
			qerr = envTarget.DB.QueryRowContext(ctx, `SELECT coalesce(type,'shell'), lower(coalesce(sha256,'')), coalesce(execute_user,''), coalesce(param_rules,'{}'::jsonb)
FROM ops_scripts WHERE appid=$1 AND lower(coalesce(script_status,''))='approved' AND (script_name=$2 OR lower(coalesce(sha256,''))=lower($2))
ORDER BY registry_revision DESC, created_date DESC, id DESC LIMIT 1`, envTarget.LegacyAppID(), target).Scan(&scriptType, &scriptSHA, &execUser, &rulesRaw)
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
		paramRules := map[string]string{}
		_ = json.Unmarshal(rulesRaw, &paramRules)
		if len(paramRules) > 0 {
			scriptArgs := make(map[string]string, len(paramRules))
			actionVal := "check"
			if rule := paramRules["HIOPS_ACTION"]; rule != "" && !strings.Contains(rule, "check") {
				actionVal = "install"
			}
			builtinEnv := map[string]string{
				"HIOPS_ACTION":       actionVal,
				"HIOPS_SERVICE":      serviceName,
				"HIOPS_VERSION":      versionStr,
				"HIOPS_FROM_VERSION": "",
				"HIOPS_HOST":         host,
				"HIOPS_ARTIFACT_DIR": "",
			}
			for k := range paramRules {
				if v, ok := builtinEnv[k]; ok {
					scriptArgs[k] = v
				} else if v, ok := params[k]; ok {
					scriptArgs[k] = v
				} else {
					scriptArgs[k] = ""
				}
			}
			workSpec.ScriptArgs = scriptArgs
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
	paramsJSON, _ := json.Marshal(opWork)
	jobID, taskID, targetID := store.UID(), store.UID(), store.UID()
	fp := ops.ServiceCheckFingerprintPrefix + req.RunID + "/" + req.StepID + "/" + req.TargetID + "/" + strconv.Itoa(req.AttemptNo)

	tx, err := envTarget.DB.BeginTx(ctx, nil)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	defer tx.Rollback()
	agentTarget, err := resolveKernelAgentTargetTx(ctx, tx, envID, host)
	if err != nil {
		return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: err.Error()}, nil
	}
	nodeID, nodeEnv, nodeName, nodeAddr, tokenHash := agentTarget.nodeID, agentTarget.nodeEnv, agentTarget.nodeName, agentTarget.nodeAddr, agentTarget.tokenHash
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,four_name,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,$2,$3,'runscript','running',$4,$5,1,$6,'execution-kernel','execution-kernel',clock_timestamp(),clock_timestamp(),clock_timestamp())`,
		jobID, "kernel:serviceCheck:"+spec.Name, envTarget.LegacyAppID(), string(paramsJSON), opTimeout, req.RunID); err != nil {
		return execution.DispatchResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_basic_jobs(job,kind,parameters,requester,request_key,fingerprint,deadline)
 VALUES($1,'runscript',$2,'execution-kernel',NULL,$3,clock_timestamp()+make_interval(secs=>$4))`,
		jobID, string(paramsJSON), fp, opTimeout+30); err != nil {
		return execution.DispatchResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_tasks(id,job_oid,status,task_type,order_by_task,timeout_second,created_date)
 VALUES($1,$2,'new','runscript',1,$3,clock_timestamp())`,
		taskID, jobID, opTimeout); err != nil {
		return execution.DispatchResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_task_hosts(task_oid,host_name) VALUES($1,$2)`, taskID, nodeName); err != nil {
		return execution.DispatchResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_basic_targets(id,job,task,node_id,node_name,address,environment,credential_hash,ordinal,status,transport)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,1,'queued','agent')`,
		targetID, jobID, taskID, nodeID, nodeName, nodeAddr, nodeEnv, tokenHash); err != nil {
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
func (s *Server) executePlatformHTTPOrTCPCheck(ctx context.Context, spec version.CheckSpec, target string, params map[string]string) workflow.CheckOutcome {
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
		if strings.HasPrefix(target, "jdbc:") || strings.HasPrefix(target, "postgres://") {
			userKey := strings.TrimSpace(params["__HIOPS_CONN_USER_PARAM"])
			if userKey == "" {
				userKey = "DB_USERNAME"
			}
			passKey := strings.TrimSpace(params["__HIOPS_CONN_PASS_PARAM"])
			if passKey == "" {
				passKey = "DB_PASSWORD"
			}
			dsn, _, err := sqlstep.TargetDSN(target, params[userKey], params[passKey], "")
			if err != nil {
				out.Message = err.Error()
				out.LatencyMS = time.Since(start).Milliseconds()
				return out
			}
			connector, err := pq.NewConnector(dsn)
			if err != nil {
				out.Message = err.Error()
				out.LatencyMS = time.Since(start).Milliseconds()
				return out
			}
			connector.Dialer(&kernelPQDialer{ctx: ctx})
			db := sql.OpenDB(connector)
			defer db.Close()
			pCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			if err := db.PingContext(pCtx); err != nil {
				out.Message = "数据库 TCP/Ping 检查失败: " + err.Error()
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

// executeWorkflowServiceCheck runs one platform-side service check (kept for direct callers).
func (s *Server) executeWorkflowServiceCheck(ctx context.Context, envID, targetKey string, spec version.CheckSpec, params map[string]string) workflow.CheckOutcome {
	target := spec.Target
	for k, v := range params {
		target = strings.ReplaceAll(target, "${"+k+"}", v)
	}
	return s.executePlatformHTTPOrTCPCheck(ctx, spec, target, params)
}

func nonEmptyJSON(s string) string {
	if strings.TrimSpace(s) == "" {
		return "{}"
	}
	return s
}

// openObjectStoreArtifact opens a streaming reader from the environment's configured object store
// for software_artifacts with storage_kind='object_store' (问题 28a / P5-05).
func (s *Server) openObjectStoreArtifact(ctx context.Context, envID, location string) (io.ReadCloser, error) {
	loc := strings.TrimSpace(strings.TrimPrefix(location, "s3://"))
	parts := strings.SplitN(loc, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return nil, fmt.Errorf("对象存储定位路径格式无效: %s", location)
	}
	storeCfg, ok := environment.ResolveObjectStore(ctx, s.DB, s.options.Delivery.CredentialKey, envID)
	if !ok || !storeCfg.Configured() {
		storeCfg = s.options.Delivery.Storage
	}
	if !storeCfg.Configured() {
		return nil, errors.New("当前环境未配置可用的对象存储连接")
	}
	rc, _, err := storeCfg.OpenStream(ctx, parts[0], parts[1])
	return rc, err
}
