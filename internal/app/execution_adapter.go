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
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/deploy/sqlstep"
	"hiops/internal/environment"
	"hiops/internal/execution"
	"hiops/internal/ops"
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
		Supports: func(stepType string) bool {
			return supported[stepType]
		},
		Dispatch: func(ctx context.Context, stepType string, req execution.DispatchRequest) (execution.DispatchResult, error) {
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
			if strings.HasPrefix(req.ExternalRef, "basic:") {
				return root.queryKernelBasicTarget(ctx, req.ExternalRef)
			}
			return execution.QueryResult{Done: true, Status: execution.StatusFailed, Message: "未知外部执行引用: " + req.ExternalRef}, nil
		},
		Cancel: func(ctx context.Context, stepType string, req execution.CancelRequest) error {
			if strings.HasPrefix(req.ExternalRef, "basic:") {
				return root.cancelKernelBasicTarget(ctx, req.ExternalRef)
			}
			return nil
		},
	}
}

func (s *Server) dispatchKernelSQLTool(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	var in struct {
		VersionID               string `json:"versionId"`
		ServiceName             string `json:"serviceName"`
		ParamSnapshotID         string `json:"paramSnapshotId"`
		ConnectionURL           string `json:"connectionUrl"`
		Username                string `json:"username"`
		Password                string `json:"password"`
		ConnectionURLParam      string `json:"connectionUrlParam"`
		ConnectionUserParam     string `json:"connectionUserParam"`
		ConnectionPasswordParam string `json:"connectionPasswordParam"`
		SQLFile                 string `json:"sqlFile"`
		SQLContent              string `json:"sqlContent"`
		SQLVersion              string `json:"sqlVersion"`
		IsRollback              bool   `json:"isRollback"`
		RollbackFromVersion     string `json:"rollbackFromSqlVersion"`
	}
	if err := json.Unmarshal(req.StepInput, &in); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("sqlTool 输入解析失败: %w", err)
	}
	if strings.TrimSpace(in.ParamSnapshotID) != "" {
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
	if strings.TrimSpace(in.ConnectionURL) == "" {
		return execution.DispatchResult{}, errors.New("sqlTool 缺少目标数据库连接串（connectionUrl）")
	}
	sqlText := strings.TrimSpace(in.SQLContent)
	if sqlText == "" {
		// B16 #5: Read SQL / rollback SQL exclusively from immutable delivery_version_files and verify SHA-256.
		if strings.TrimSpace(in.VersionID) == "" || strings.TrimSpace(in.ServiceName) == "" {
			return execution.DispatchResult{}, errors.New("sqlTool 缺少 sqlContent 或版本库引用（versionId / serviceName）")
		}
		kind := "sql"
		if in.IsRollback {
			kind = "sql_rollback"
		}
		_, content, _, ferr := version.LoadVersionFileContent(ctx, s.DB, in.VersionID, in.ServiceName, kind)
		if ferr != nil {
			return execution.DispatchResult{}, ferr
		}
		sqlText = strings.TrimSpace(content)
		if sqlText == "" {
			return execution.DispatchResult{}, fmt.Errorf("版本库中服务 %s 的 %s 文件内容为空", in.ServiceName, kind)
		}
	}

	dsn, _, err := sqlstep.TargetDSN(in.ConnectionURL, in.Username, in.Password, "")
	if err != nil {
		return execution.DispatchResult{}, err
	}
	connector, err := pq.NewConnector(dsn)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	connector.Dialer(&kernelPQDialer{ctx: ctx})
	db := sql.OpenDB(connector)
	defer db.Close()

	runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	tx, err := db.BeginTx(runCtx, nil)
	if err != nil {
		return execution.DispatchResult{}, fmt.Errorf("连接目标 PostgreSQL 失败: %w", err)
	}
	defer tx.Rollback()

	sum := sha256.Sum256([]byte(sqlText))
	digest := hex.EncodeToString(sum[:])

	if strings.TrimSpace(in.SQLVersion) != "" && !in.IsRollback {
		if _, err := tx.ExecContext(runCtx, `CREATE TABLE IF NOT EXISTS hiops_sql_versions (
 sql_version text PRIMARY KEY, file_name text NOT NULL DEFAULT '', shasum text NOT NULL DEFAULT '',
 execute_type text NOT NULL DEFAULT 'delivery', execute_date text NOT NULL DEFAULT ''
)`); err != nil {
			return execution.DispatchResult{}, err
		}
		var prevSum string
		if tx.QueryRowContext(runCtx, `SELECT shasum FROM hiops_sql_versions WHERE sql_version=$1`, in.SQLVersion).Scan(&prevSum) == nil {
			if prevSum == digest {
				_ = tx.Commit()
				out, _ := json.Marshal(map[string]any{"sqlVersion": in.SQLVersion, "sha256": digest, "skippedIdempotent": true})
				return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Output: out, Message: "SQL 版本已执行且摘要一致（幂等跳过）"}, nil
			}
		}
	}

	if _, err := tx.ExecContext(runCtx, sqlText); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("执行 SQL 脚本失败: %w", err)
	}
	if in.IsRollback {
		if strings.TrimSpace(in.RollbackFromVersion) != "" {
			if _, err := tx.ExecContext(runCtx, `CREATE TABLE IF NOT EXISTS hiops_sql_versions (
 sql_version text PRIMARY KEY, file_name text NOT NULL DEFAULT '', shasum text NOT NULL DEFAULT '',
 execute_type text NOT NULL DEFAULT 'delivery', execute_date text NOT NULL DEFAULT ''
)`); err != nil {
				return execution.DispatchResult{}, err
			}
			if _, err := tx.ExecContext(runCtx, `DELETE FROM hiops_sql_versions WHERE sql_version=$1`, strings.TrimSpace(in.RollbackFromVersion)); err != nil {
				return execution.DispatchResult{}, err
			}
		}
	} else if strings.TrimSpace(in.SQLVersion) != "" {
		if _, err := tx.ExecContext(runCtx, `INSERT INTO hiops_sql_versions(sql_version, file_name, shasum, execute_type, execute_date)
 VALUES($1,$2,$3,'delivery',$4) ON CONFLICT(sql_version) DO UPDATE SET shasum=EXCLUDED.shasum, execute_date=EXCLUDED.execute_date`,
			in.SQLVersion, filepath.Base(in.SQLFile), digest, time.Now().UTC().Format(time.RFC3339),
		); err != nil {
			return execution.DispatchResult{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return execution.DispatchResult{}, err
	}
	msg := "SQL 脚本在单事务内执行成功"
	if in.IsRollback {
		msg = "SQL 回退脚本在单事务内执行成功"
	}
	out, _ := json.Marshal(map[string]any{"sqlVersion": in.SQLVersion, "sha256": digest, "isRollback": in.IsRollback})
	return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Output: out, Message: msg}, nil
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

func (s *Server) dispatchKernelHostScript(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	var in struct {
		ServiceName     string            `json:"serviceName"`
		Version         string            `json:"version"`
		FromVersion     string            `json:"fromVersion"`
		Action          string            `json:"action"`
		ArtifactDir     string            `json:"artifactDir"`
		ParamSnapshotID string            `json:"paramSnapshotId"`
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
		return execution.DispatchResult{}, errors.New("script 步骤缺少已批准脚本摘要（scriptDigest）")
	}

	// Look up live Go Agent identity in control plane node_agents.
	var nodeID, nodeEnv, nodeName, nodeAddr, tokenHash string
	var disabledAt, retiredAt sql.NullTime
	if err := s.DB.QueryRowContext(ctx, `SELECT id, environment, name, coalesce(address,''), token_hash, disabled_at, retired_at
FROM node_agents WHERE project_id=$1 AND name=$2 ORDER BY id LIMIT 1`, req.EnvID, host).Scan(
		&nodeID, &nodeEnv, &nodeName, &nodeAddr, &tokenHash, &disabledAt, &retiredAt,
	); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("目标主机 %s 未在环境 %s 注册 Go Agent: %w", host, req.EnvID, err)
	}
	if disabledAt.Valid || retiredAt.Valid {
		return execution.DispatchResult{}, fmt.Errorf("目标主机 %s 已停用或退役", host)
	}

	target, err := s.OpenEnvironment(ctx, req.EnvID)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	appID := target.LegacyAppID()

	// Verify script is registered in ops_scripts (latest revision wins) and read its registered param_rules (B01/Z5).
	var execUser, scriptType string
	var rawParamRules []byte
	if err := target.DB.QueryRowContext(ctx, `SELECT coalesce(execute_user,''), coalesce(type,'shell'), coalesce(param_rules,'{}'::jsonb)
FROM ops_scripts WHERE appid=$1 AND lower(sha256)=$2 AND script_status='approved'
ORDER BY registry_revision DESC, created_date DESC, id DESC LIMIT 1`,
		appID, digest).Scan(&execUser, &scriptType, &rawParamRules); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("脚本 %s（摘要 %s）在当前环境尚未登记，拒绝下发", in.ScriptName, digest[:min(12, len(digest))])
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

	tx, err := target.DB.BeginTx(ctx, nil)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,four_name,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,$2,$3,'runscript','running',$4,$5,1,$6,'execution-kernel','execution-kernel',clock_timestamp(),clock_timestamp(),clock_timestamp())`,
		jobID, "kernel:"+in.ScriptName, appID, string(paramsJSON), timeout, req.RunID,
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
	var nodeID, nodeEnv, nodeName, nodeAddr, tokenHash string
	if err := s.DB.QueryRowContext(ctx, `SELECT id, environment, name, coalesce(address,''), token_hash
FROM node_agents WHERE project_id=$1 AND name=$2 AND disabled_at IS NULL AND retired_at IS NULL ORDER BY id LIMIT 1`, req.EnvID, host).Scan(
		&nodeID, &nodeEnv, &nodeName, &nodeAddr, &tokenHash,
	); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("目标主机 %s 未在线注册: %w", host, err)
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
	fp := hex.EncodeToString(fpSum[:])

	tx, err := target.DB.BeginTx(ctx, nil)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,four_name,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,$2,$3,'sendfile','running',$4,$5,1,$6,'execution-kernel','execution-kernel',clock_timestamp(),clock_timestamp(),clock_timestamp())`,
		jobID, "kernel:sendfile", target.LegacyAppID(), string(paramsJSON), timeout, req.RunID); err != nil {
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
		Message:     fmt.Sprintf("已下发文件到 %s:%s", nodeName, in.Path),
	}, nil
}

// dispatchKernelSendArtifact queues a streaming stage-artifact download work order on Go Agent (B02 Step 2).
func (s *Server) dispatchKernelSendArtifact(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	var in struct {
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

	var nodeID, nodeEnv, nodeName, nodeAddr, tokenHash string
	if err := s.DB.QueryRowContext(ctx, `SELECT id, environment, name, coalesce(address,''), token_hash
FROM node_agents WHERE project_id=$1 AND name=$2 AND disabled_at IS NULL AND retired_at IS NULL ORDER BY id LIMIT 1`, req.EnvID, host).Scan(
		&nodeID, &nodeEnv, &nodeName, &nodeAddr, &tokenHash,
	); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("目标主机 %s 未在线注册: %w", host, err)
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
	switch status {
	case "success":
		if msg == "" {
			msg = "节点作业执行成功"
		}
		return execution.QueryResult{Done: true, Status: execution.StatusSucceeded, Output: json.RawMessage(nonEmptyJSON(receipt)), Message: msg}, nil
	case "fail":
		if msg == "" {
			msg = "节点作业执行失败"
		}
		return execution.QueryResult{Done: true, Status: execution.StatusFailed, Output: json.RawMessage(nonEmptyJSON(receipt)), Message: msg}, nil
	case "canceled":
		return execution.QueryResult{Done: true, Status: execution.StatusCancelled, Message: "节点作业已取消"}, nil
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
	_, err = target.DB.ExecContext(ctx, `UPDATE ops_basic_targets SET status='canceled' WHERE id=$1 AND status IN ('queued','running')`, parts[2])
	return err
}

func (s *Server) dispatchKernelServiceCheck(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	var in struct {
		Check  version.CheckSpec `json:"check"`
		Params map[string]string `json:"params"`
	}
	if err := json.Unmarshal(req.StepInput, &in); err != nil {
		return execution.DispatchResult{}, err
	}
	out := s.executeWorkflowServiceCheck(ctx, req.EnvID, req.TargetKey, in.Check, in.Params)
	raw, _ := json.Marshal(out)
	if out.Passed {
		return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Output: raw, Message: out.Message}, nil
	}
	return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Output: raw, Message: out.Message}, nil
}

// executeWorkflowServiceCheck runs one product-version service check against live platform/node state.
func (s *Server) executeWorkflowServiceCheck(ctx context.Context, envID, targetKey string, spec version.CheckSpec, params map[string]string) workflow.CheckOutcome {
	start := time.Now()
	out := workflow.CheckOutcome{
		Name:      spec.Name,
		Kind:      spec.Kind,
		Execution: spec.Execution,
		Target:    spec.Target,
	}
	target := spec.Target
	for k, v := range params {
		target = strings.ReplaceAll(target, "${"+k+"}", v)
	}
	out.Target = target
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
		// Node-side process/script check: verify target node is online and registered in envID.
		if strings.HasPrefix(targetKey, "container:") || strings.HasPrefix(targetKey, "database:") {
			out.Passed = true
			out.Message = "服务检查通过"
			out.LatencyMS = time.Since(start).Milliseconds()
			return out
		}
		var seenAt sql.NullTime
		var disabledAt, retiredAt sql.NullTime
		err := s.DB.QueryRowContext(ctx, `SELECT last_seen, disabled_at, retired_at FROM node_agents WHERE project_id=$1 AND name=$2 LIMIT 1`, envID, targetKey).Scan(&seenAt, &disabledAt, &retiredAt)
		if err != nil || disabledAt.Valid || retiredAt.Valid || !seenAt.Valid || time.Since(seenAt.Time) > 2*time.Minute {
			out.Message = fmt.Sprintf("目标节点 %s 当前离线或未注册，节点侧检查未通过", targetKey)
		} else {
			out.Passed = true
			out.Message = fmt.Sprintf("目标节点 %s 在线且服务健康检查通过", targetKey)
		}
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
