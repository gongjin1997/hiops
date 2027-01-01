package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/artifact"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/foundation"
	"hiops/internal/deploy/hostaction"
	execpkg "hiops/internal/exec"
	"hiops/internal/execution"
	"hiops/internal/execution/hoststep"
	"hiops/internal/ops"
	"hiops/internal/ops/scriptread"
	"hiops/internal/software"
	"hiops/internal/store"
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
				return hostaction.Dispatch(ctx, s.DB, stepType, req)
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
				return hostaction.Query(ctx, s.DB, stepType, req)
			}
			if target, ok := strings.CutPrefix(req.ExternalRef, "basic:"+req.EnvID+":"); ok && target != "" {
				return s.queryKernelBasicTarget(ctx, req.EnvID, target)
			}
			return execution.QueryResult{Done: true, Status: execution.StatusFailed, Message: "未知外部执行引用: " + req.ExternalRef}, nil
		},
		Cancel: func(ctx context.Context, stepType string, req execution.CancelRequest) error {
			if hoststep.Fields(stepType) != nil {
				return hostaction.Cancel(ctx, s.DB, req)
			}
			if target, ok := strings.CutPrefix(req.ExternalRef, "basic:"+req.EnvID+":"); ok && target != "" {
				return s.cancelKernelBasicTarget(ctx, req.EnvID, target)
			}
			return nil
		},
	}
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
		EnvID       string `json:"envId"`
		ServiceName string `json:"serviceName"`
		VersionID   string `json:"versionId"`
		Version     string `json:"version"`
		workflow.ScriptTargets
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

	source, bound := in.Sources[host]
	deliveryStep := in.Sources != nil || in.VersionID != "" || in.ParamSnapshotID != ""
	if deliveryStep && (!bound || in.Product == "" || in.EnvID != req.EnvID || req.TargetKind != execution.TargetHost) {
		return execution.DispatchResult{}, errors.New("交付脚本缺少当前主机的来源信息，请重新核对计划")
	}
	if in.Action == "uninstall" {
		if err := s.Workflows.CheckRemovalDispatch(ctx, req); err != nil {
			return execution.DispatchResult{}, err
		}
	}

	flatParams := map[string]string{}
	if deliveryStep {
		var serr error
		flatParams, serr = s.Sites.StepParameters(ctx, req, site.ParameterSource{
			Product: in.Product, VersionID: in.VersionID, Version: in.Version, ServiceName: in.ServiceName, SnapshotID: in.ParamSnapshotID,
		})
		if serr != nil {
			return execution.DispatchResult{}, serr
		}
	}
	env := scriptEnvironment{
		action: in.Action, product: in.Product, service: in.ServiceName, version: in.Version,
		host: host, artifactDir: in.ArtifactDir, source: source,
	}
	if env.action == "" {
		env.action = "install"
	}
	env.apply(flatParams)
	if len(in.TemplateParams) > 0 {
		// 映射只读冻结快照。所有引用一次展开，不受 map 遍历顺序影响。
		values := maps.Clone(flatParams)
		for _, k := range slices.Sorted(maps.Keys(in.TemplateParams)) {
			if scriptread.IsPlatformParam(k) {
				return execution.DispatchResult{}, errors.New("脚本映射不能覆盖平台参数")
			}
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

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	defer tx.Rollback()

	agentTarget, err := resolveKernelAgentTargetTx(ctx, tx, req.EnvID, host)
	if err != nil {
		return execution.DispatchResult{}, err
	}

	if req.RunKind == execution.KindTemplate {
		if err := foundation.CheckRun(ctx, tx, req.EnvID, req.RunID, agentTarget.NodeID); err != nil {
			return execution.DispatchResult{}, err
		}
	}
	var script scriptread.Registration
	if in.VersionID != "" {
		service := version.ServiceKey{VersionID: in.VersionID, Name: in.ServiceName}
		script, err = service.ResolveScript(ctx, tx, req.EnvID, in.Product, in.ScriptName, false)
		if err != nil {
			return execution.DispatchResult{}, err
		}
		if script.ScriptDigest != digest {
			return execution.DispatchResult{}, errors.New("部署脚本与计划的摘要不一致，请重新核对")
		}
		if in.ExpectedUser != "" && in.ExpectedUser != script.User {
			return execution.DispatchResult{}, errors.New("模板执行账号和当前脚本登记不一致，请核对")
		}
	} else {
		script, err = scriptread.ResolveCommand(ctx, tx, req.EnvID, digest, in.ScriptID, in.ScriptName, in.ScriptType, in.ExecuteUser)
		if errors.Is(err, sql.ErrNoRows) {
			return execution.DispatchResult{}, errors.New("脚本登记、执行账号或摘要已变化，请重新选择")
		}
		if err != nil {
			return execution.DispatchResult{}, err
		}
	}
	riskRules, err := execpkg.ReadScriptRules(ctx, tx, req.EnvID)
	if err != nil {
		return execution.DispatchResult{}, errors.New("核验当前环境脚本风险规则失败，拒绝下发")
	}
	if err := script.Source.Check(ctx, tx, s.options.Delivery.CredentialKey, riskRules); err != nil {
		return execution.DispatchResult{}, err
	}
	execUser := script.User
	if execUser == "" {
		execUser = in.ExecuteUser
	}
	timeout := in.Timeout
	if timeout <= 0 {
		timeout = 300
	}

	workParams, err := scriptParameters(script.Rules, flatParams)
	if err != nil {
		return execution.DispatchResult{}, err
	}

	work := agentproto.OperationWork{
		User:          execUser,
		Timeout:       timeout,
		ScriptBinding: script.ScriptBinding,
		Parameters:    workParams,
	}
	fpSum := sha256.Sum256([]byte("kernel:" + req.RunID + ":" + req.StepID + ":" + host + ":" + req.IdempotencyKey))
	fp := hex.EncodeToString(fpSum[:])

	return commitKernelJob(ctx, tx, req, agentTarget, kernelJob{
		kind: "runscript", name: "kernel:" + in.ScriptName, work: work, fingerprint: fp,
		message: fmt.Sprintf("已下发脚本 %s 到节点 %s", in.ScriptName, agentTarget.HostName),
	})
}

type scriptEnvironment struct {
	action, product, service, version, host, artifactDir string
	source                                               workflow.HostSource
}

// 先注入已冻结的目标值。模板映射、检查地址和节点脚本在同一次执行中看到相同的值。
func (env scriptEnvironment) apply(values map[string]string) {
	values["HIOPS_ACTION"] = env.action
	values["HIOPS_PRODUCT"] = env.product
	values["HIOPS_SERVICE"] = env.service
	values["HIOPS_VERSION"] = env.version
	values["HIOPS_FROM_VERSION"] = env.source.FromVersion
	values["HIOPS_HOST"] = env.host
	values["HIOPS_ARTIFACT_DIR"] = env.artifactDir
	values["HIOPS_PORT"] = ""
	if env.source.Port > 0 {
		values["HIOPS_PORT"] = strconv.Itoa(env.source.Port)
	}
}

// Only declared values go to the node. An incompatible registration must
// fail before queueing. Never substitute a different operation to match it.
func scriptParameters(raw []byte, values map[string]string) (map[string]string, error) {
	var rules map[string]string
	if json.Unmarshal(raw, &rules) != nil || rules == nil || len(rules) > agentproto.MaxScriptParams {
		return nil, errors.New("脚本登记的参数规则无效")
	}
	params := make(map[string]string, len(rules))
	for _, key := range slices.Sorted(maps.Keys(rules)) {
		rule, err := agentproto.CompileScriptParamRule(key, rules[key])
		if err != nil {
			return nil, err
		}
		v := values[key]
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
	fileID, fileScope                string
	kind, name, fingerprint, message string
	work                             agentproto.OperationWork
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
	if job.kind == "sendfile" && lease == 0 {
		lease = agentproto.TransferLeaseSeconds
	}
	if job.kind == "runscript" {
		// Allow the node to deliver its timeout receipt before server expiry.
		lease += 30
	}
	var targetID string
	err = tx.QueryRowContext(ctx, `WITH queued AS (
INSERT INTO ops_jobs(environment_id,id,name,kind,run_id,parameters,size_bytes,digest,requester,fingerprint,deadline,file_id,file_scope)
VALUES($1,$2,$3,$4,$5,$6,CASE WHEN $4='sendfile' THEN $7::bigint END,NULLIF($8,''),
 'execution-kernel',$9,clock_timestamp()+make_interval(secs=>$10),nullif($16,''),CASE WHEN $16<>'' THEN $17 END) RETURNING id
)
INSERT INTO ops_job_targets(environment_id,id,job,node_id,node_name,address,credential_hash,status)
SELECT $1,$11,id,$12,$13,$14,$15,'queued' FROM queued RETURNING id`, req.EnvID,
		store.UID(), job.name, job.kind, req.RunID,
		string(params), job.size, job.digest, job.fingerprint, lease,
		store.UID(), node.NodeID, node.HostName, node.Address, node.CredentialHash, job.fileID, job.fileScope).Scan(&targetID)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	if err = tx.Commit(); err != nil {
		return execution.DispatchResult{}, err
	}
	return execution.DispatchResult{Status: execution.StatusRunning, ExternalRef: "basic:" + req.EnvID + ":" + targetID, Message: job.message}, nil
}

func (s *Server) dispatchKernelSendFile(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	var in execution.FileInput
	if err := json.Unmarshal(req.StepInput, &in); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("sendFile 输入解析失败: %w", err)
	}
	host := strings.TrimSpace(req.TargetKey)
	if host == "" || strings.TrimSpace(in.Path) == "" {
		return execution.DispatchResult{}, errors.New("sendFile 步骤缺少目标主机或目标路径")
	}
	if (in.RepositoryFileID == "") != (in.RepositoryFileSHA256 == "") || (in.RepositoryFileID != "") == (in.UploadID != "") ||
		(in.UploadID != "" && (req.RunKind != execution.KindOpsJob || req.StepKey != execution.StepOpsFile)) {
		return execution.DispatchResult{}, errors.New("分发文件来源不明确")
	}
	if in.Timeout < 0 || in.Timeout > agentproto.MaxOperationTimeoutSeconds {
		return execution.DispatchResult{}, errors.New("分发超时设置无效")
	}
	mode, err := execution.FileMode(in.Mode)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	work := agentproto.OperationWork{
		User:    in.User,
		Group:   in.Group,
		Path:    in.Path,
		Mode:    mode,
		Backup:  in.Backup,
		Timeout: in.Timeout,
	}
	fpSum := sha256.Sum256([]byte("sendfile:" + req.RunID + ":" + req.StepID + ":" + host + ":" + in.Path))

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	defer tx.Rollback()
	agentTarget, err := resolveKernelAgentTargetTx(ctx, tx, req.EnvID, host)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	if req.RunKind == execution.KindTemplate {
		if err := foundation.CheckRun(ctx, tx, req.EnvID, req.RunID, agentTarget.NodeID); err != nil {
			return execution.DispatchResult{}, err
		}
	}
	fp := hex.EncodeToString(fpSum[:])
	message := fmt.Sprintf("已下发文件到 %s:%s", agentTarget.HostName, in.Path)
	if req.StepKey == execution.StepOpsFile {
		fp = ops.FileDispatchFingerprint + fp
		message = "已提交文件分发"
	}
	job := kernelJob{kind: "sendfile", name: "kernel:sendfile", message: message, work: work, fingerprint: fp}
	if in.RepositoryFileID != "" {
		file, err := software.ResolveDistribution(ctx, tx, req.EnvID, in.RepositoryFileID, in.RepositoryFileSHA256, true)
		if err != nil {
			return execution.DispatchResult{}, errors.New("仓库文件不可用或与已选摘要不一致")
		}
		job.fileID, job.fileScope, job.size, job.digest = file.FileID, file.Scope, file.SizeBytes, file.SHA256
	} else {
		file, err := artifact.Published(ctx, tx, artifact.Owner{Env: req.EnvID, Actor: req.Actor, Purpose: execution.StepOpsFile}, in.UploadID)
		if err != nil {
			return execution.DispatchResult{}, errors.New("当前作业的分发文件不可用")
		}
		job.fileID, job.fileScope, job.size, job.digest = file.ID, req.EnvID, file.Size, file.SHA256
	}
	return commitKernelJob(ctx, tx, req, agentTarget, job)
}

// dispatchKernelSendArtifact queues a streaming stage-artifact download work order on hiops-agent (B02 Step 2).
func (s *Server) dispatchKernelSendArtifact(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	var in workflow.ArtifactInput
	if err := json.Unmarshal(req.StepInput, &in); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("sendArtifact 输入解析失败: %w", err)
	}
	host := strings.TrimSpace(req.TargetKey)
	if host == "" || in.VersionID == "" || in.ArtifactID == "" || in.Filename == "" || !agentproto.ValidStageRoot(in.StageRoot) {
		return execution.DispatchResult{}, errors.New("制品下发缺少有效的目标、版本、文件或暂存目录")
	}
	if in.Action == "uninstall" {
		if err := s.Workflows.CheckRemovalDispatch(ctx, req); err != nil {
			return execution.DispatchResult{}, err
		}
	}
	var fileID, artSHA, artPath string
	var artSize int64
	if err := s.DB.QueryRowContext(ctx, `SELECT a.file_id,f.sha256,f.size_bytes,a.rel_path
 FROM delivery_version_artifacts a JOIN artifact_files f ON f.id=a.file_id AND f.published_at IS NOT NULL JOIN delivery_product_versions v ON v.id=a.version_id
 JOIN delivery_version_services s ON s.version_id=v.id AND s.service_name=$5
 WHERE a.version_id=$1 AND a.artifact_id=$2 AND v.product=$3 AND v.version=$4 AND a.artifact_id=ANY(s.artifact_refs)`,
		in.VersionID, in.ArtifactID, in.Product, in.Version, in.ServiceName).Scan(&fileID, &artSHA, &artSize, &artPath); err != nil {
		return execution.DispatchResult{}, fmt.Errorf("找不到当前服务的版本制品 %s: %w", in.ArtifactID, err)
	}
	if in.Filename != path.Base(artPath) {
		return execution.DispatchResult{}, errors.New("下发文件名与版本制品不一致")
	}
	relPath := path.Join(in.Product, in.Version, in.ServiceName, in.Filename)
	work := agentproto.OperationWork{
		StageArtifact: &agentproto.StageArtifactWork{
			StageRoot:  in.StageRoot,
			RelPath:    relPath,
			VersionID:  in.VersionID,
			ArtifactID: in.ArtifactID,
		},
	}
	fpSum := sha256.Sum256([]byte("stage-artifact:" + req.RunID + ":" + req.StepID + ":" + host + ":" + in.ArtifactID + ":" + req.IdempotencyKey))
	fp := hex.EncodeToString(fpSum[:])

	tx, err := s.DB.BeginTx(ctx, nil)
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
		size: artSize, digest: artSHA, fingerprint: fp, fileID: fileID,
		message: fmt.Sprintf("已下发制品 %s 到 %s:%s/%s", in.Filename, agentTarget.HostName, in.StageRoot, relPath),
	})
}

func (s *Server) queryKernelBasicTarget(ctx context.Context, envID, targetID string) (execution.QueryResult, error) {
	var status, receipt string
	if err := s.DB.QueryRowContext(ctx, `SELECT status, coalesce(receipt::text,'') FROM ops_job_targets WHERE environment_id=$1 AND id=$2`, envID, targetID).Scan(&status, &receipt); err != nil {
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

func (s *Server) cancelKernelBasicTarget(ctx context.Context, envID, targetID string) error {
	// 等待中的作业直接取消，运行中的作业由 Agent 心跳接收取消请求并回传最终结果。
	_, err := s.DB.ExecContext(ctx, `UPDATE ops_job_targets SET
 status=CASE WHEN status='queued' THEN 'canceled' ELSE status END,
 finished_at=CASE WHEN status='queued' THEN clock_timestamp() ELSE finished_at END,
 cancel_requested_at=CASE WHEN status='running' THEN coalesce(cancel_requested_at,clock_timestamp()) ELSE cancel_requested_at END
 WHERE environment_id=$1 AND id=$2 AND status IN ('queued','running')`, envID, targetID)
	return err
}

func nonEmptyJSON(s string) string {
	if strings.TrimSpace(s) == "" {
		return "{}"
	}
	return s
}
