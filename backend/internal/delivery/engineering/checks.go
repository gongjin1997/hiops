package engineering

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/hostref"
	depstack "hiops/internal/deploy/stack"
	execpkg "hiops/internal/exec"
	"hiops/internal/observe"
	"hiops/internal/ops"
	"hiops/internal/store"
)

const (
	serviceCheckPendingMessage = "检查项还没有配置完整，请补全后再运行"
	hostWithoutAgentMessage    = "主机没有接入 hiops-agent，不能执行检查"
)

var errCheckTargetsPendingConfig = errors.New("节点上的检查还没有选择主机")

type dispatchedNodeCheckJob struct {
	JobID       string   `json:"jobId"`
	CheckID     string   `json:"checkId"`
	CheckName   string   `json:"checkName"`
	CheckType   string   `json:"checkType"`
	Attempt     int      `json:"attempt"`
	TargetHosts []string `json:"targetHosts"`
}

func hasCheckHost(hosts []string) bool {
	for _, host := range hosts {
		if strings.TrimSpace(host) != "" {
			return true
		}
	}
	return false
}

// ResolveNodeCheckTargets pins known agent identities across attempts. The
// result ledger is keyed by host name, so it cannot represent two different
// machines with the same name. Do not silently discard one of them.
func (s *Service) ResolveNodeCheckTargets(ctx context.Context, tx *sql.Tx, project string, targetHosts []string) ([]execpkg.Target, error) {
	matches, err := hostref.Lookup(ctx, tx, project, targetHosts, tx)
	if err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		return nil, errCheckTargetsPendingConfig
	}

	resolved := make([]execpkg.Target, 0, len(matches))
	byName := make(map[string]int, len(matches))
	for _, m := range matches {
		switch {
		case m.ID == "":
			return nil, fmt.Errorf("未找到已登记的目标主机资产：%s", m.Ref)
		case m.Retired:
			return nil, fmt.Errorf("目标主机 %s 已退役，不能执行服务检查", m.Ref)
		case m.Disabled:
			return nil, fmt.Errorf("目标主机 %s 已停用，不能执行服务检查", m.Ref)
		case m.Ambiguous:
			return nil, fmt.Errorf("目标主机标识 %s 匹配到多个在用主机，请使用唯一主机名或编号", m.Ref)
		case strings.TrimSpace(m.Name) == "":
			return nil, fmt.Errorf("目标主机 %s 缺少主机名，请先补全资产信息", m.Ref)
		}
		if i, ok := byName[m.Name]; ok {
			previous := &resolved[i]
			sameNode := previous.NodeID != "" && previous.NodeID == m.NodeID
			sameAsset := previous.HostID == m.ID && previous.NodeID == m.NodeID
			if !(sameNode || sameAsset) || previous.Address != "" && m.Address != "" && previous.Address != m.Address {
				return nil, fmt.Errorf("服务检查无法区分同名主机 %s，请核对目标列表", m.Name)
			}
			if previous.Address == "" {
				previous.Address = m.Address
			}
			continue
		}
		byName[m.Name] = len(resolved)
		resolved = append(resolved, execpkg.Target{HostID: m.ID, HostName: m.Name, Address: m.Address, Environment: project, NodeID: m.NodeID})
	}
	return resolved, nil
}

func (s *Service) BuildServiceCheckWork(ctx context.Context, tx *sql.Tx, app string, def observe.CheckDefinition) (*agentproto.ServiceCheckWork, error) {
	work := &agentproto.ServiceCheckWork{
		CheckID:            def.ID,
		CheckName:          def.Name,
		CheckType:          def.CheckType,
		Method:             def.Config.Method,
		URL:                def.Config.URL,
		Headers:            def.Config.Headers,
		ExpectStatusMin:    def.Config.ExpectStatusMin,
		ExpectStatusMax:    def.Config.ExpectStatusMax,
		ExpectBodyContains: def.Config.ExpectBodyContains,
		Host:               def.Config.Host,
		Port:               def.Config.Port,
		ProcessName:        def.Config.ProcessName,
		ProcessPattern:     def.Config.ProcessPattern,
		MinInstances:       def.Config.MinInstances,
		ScriptType:         def.Config.ScriptType,
		ScriptDigest:       def.Config.ScriptDigest,
		ScriptUser:         def.Config.ExecuteUser,
		ScriptArgs:         def.Config.ScriptArgs,
		ExpectExitCode:     def.Config.ExpectExitCode,
		TimeoutSeconds:     def.TimeoutSeconds,
	}
	if def.CheckType == observe.CheckTypeScript {
		var scriptType, content, rawStatus, storedDigest string
		var err error
		if def.Config.ScriptID != "" {
			err = tx.QueryRowContext(ctx, `SELECT lower(type), content, coalesce(script_status,''), coalesce(sha256,'') FROM ops_scripts WHERE appid=$1 AND id=$2`, app, def.Config.ScriptID).Scan(&scriptType, &content, &rawStatus, &storedDigest)
		} else if def.Config.ScriptName != "" {
			err = tx.QueryRowContext(ctx, `SELECT lower(type), content, coalesce(script_status,''), coalesce(sha256,'') FROM ops_scripts WHERE appid=$1 AND script_name=$2 ORDER BY created_date DESC LIMIT 1`, app, def.Config.ScriptName).Scan(&scriptType, &content, &rawStatus, &storedDigest)
		} else if work.ScriptDigest != "" {
			err = tx.QueryRowContext(ctx, `SELECT lower(type), content, coalesce(script_status,''), coalesce(sha256,'') FROM ops_scripts WHERE appid=$1 AND lower(coalesce(sha256,''))=$2 ORDER BY created_date DESC LIMIT 1`, app, strings.ToLower(strings.TrimSpace(work.ScriptDigest))).Scan(&scriptType, &content, &rawStatus, &storedDigest)
		} else {
			err = sql.ErrNoRows
		}
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errors.New("脚本库中未找到指定的检查脚本")
		}
		if err != nil {
			return nil, err
		}
		if ops.NormalizeScriptStatus(rawStatus) != ops.ScriptStatusApproved {
			return nil, fmt.Errorf("检查脚本当前状态为「%s」，尚未登记为可执行", ops.ScriptStatusLabel(rawStatus))
		}
		sum := sha256.Sum256([]byte(content))
		computedDigest := hex.EncodeToString(sum[:])
		if !strings.EqualFold(strings.TrimSpace(storedDigest), computedDigest) {
			return nil, errors.New("检查脚本内容与登记时不一致")
		}
		work.ScriptType = scriptType
		work.ScriptDigest = computedDigest
	}
	if !work.Valid() {
		return nil, errors.New("节点侧检查参数校验未通过")
	}
	return work, nil
}

func (s *Service) DispatchNodeServiceCheckTx(ctx context.Context, tx *sql.Tx, project, app, actor, runID string, def observe.CheckDefinition, spec *agentproto.ServiceCheckWork, targets []execpkg.Target, attempt int) ([]dispatchedNodeCheckJob, []observe.CheckResult, error) {
	// ResolveTargetsTx takes FOR SHARE on node_agents. Node and release paths
	// lock the project first, so take the same order here to avoid a deadlock.
	if err := store.LockReleaseProject(ctx, tx, project); err != nil {
		return nil, nil, err
	}
	timeout := min(max(def.TimeoutSeconds+15, 20), 300)
	jobID := "chkjob-" + store.UID()[:16]
	job := ops.NodeJob{ID: jobID, Environment: project, App: app, Actor: actor,
		Kind: "runscript", Name: "服务检查:" + def.Name, Message: "节点服务检查已登记",
		Fingerprint: ops.ServiceCheckFingerprintPrefix + runID + "/" + def.ID + "/" + store.UID()[:8],
		Work:        agentproto.OperationWork{Timeout: timeout, User: spec.ScriptUser, ServiceCheck: spec}}
	var hosts []string
	var immediate []observe.CheckResult
	matches, err := execpkg.ResolveHostBatchTx(ctx, tx, project, targets)
	if err != nil {
		return nil, nil, err
	}
	for i, match := range matches {
		switch {
		case errors.Is(match.Err, execpkg.ErrHostRetired):
			return nil, nil, errors.New("目标主机已退役，不能执行服务检查")
		case errors.Is(match.Err, execpkg.ErrHostUnregistered):
			immediate = append(immediate, observe.CheckResult{
				CheckID: def.ID, CheckName: def.Name, CheckType: def.CheckType, Executor: observe.ExecutorNode,
				TargetHost: targets[i].HostName, Attempt: attempt, Verdict: observe.VerdictFailed,
				Message: hostWithoutAgentMessage, CheckedAt: time.Now(),
			})
			continue
		case match.Err != nil:
			return nil, nil, match.Err
		}
		hosts = append(hosts, match.Target.HostName)
		job.Servers = append(job.Servers, ops.BasicServer{HostName: match.Target.HostName, Address: match.Target.Address})
	}
	if len(hosts) == 0 {
		return nil, immediate, nil
	}
	if err := ops.QueueNodeJob(ctx, tx, job); err != nil {
		return nil, nil, err
	}
	return []dispatchedNodeCheckJob{{JobID: jobID, CheckID: def.ID, CheckName: def.Name, CheckType: def.CheckType,
		Attempt: attempt, TargetHosts: hosts}}, immediate, nil
}

// Poll only the pending flag. Fetch receipt bodies once, when all targets
// finish or the synchronous wait ends, even if the queue deadline is later.
func (s *Service) readNodeServiceCheckJob(ctx context.Context, job dispatchedNodeCheckJob, atLimit bool) (bool, []observe.CheckResult, error) {
	if !atLimit {
		var waiting bool
		if err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM ops_basic_jobs j JOIN ops_basic_targets t ON t.job=j.job
 WHERE j.job=$1 AND j.deadline>statement_timestamp() AND t.status IN ('queued','running'))`, job.JobID).Scan(&waiting); err != nil {
			return false, nil, err
		}
		if waiting {
			return false, nil, nil
		}
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT node_name,status,coalesce(receipt,'{}'::jsonb)
 FROM ops_basic_targets WHERE job=$1`, job.JobID)
	if err != nil {
		return false, nil, err
	}
	defer rows.Close()

	// Use the original target list, including when a target record is
	// missing. Dropping an item would incorrectly improve the pass rate.
	results := make([]observe.CheckResult, len(job.TargetHosts))
	index := make(map[string]int, len(job.TargetHosts))
	now := time.Now()
	for i, host := range job.TargetHosts {
		index[host] = i
		results[i] = observe.CheckResult{
			CheckID: job.CheckID, CheckName: job.CheckName, CheckType: job.CheckType,
			Executor: observe.ExecutorNode, TargetHost: host, Attempt: max(1, job.Attempt),
			Verdict: observe.VerdictFailed, Message: "未找到节点检查目标记录", CheckedAt: now,
		}
	}
	for rows.Next() {
		var host, status string
		var receipt []byte
		if err := rows.Scan(&host, &status, &receipt); err != nil {
			return false, nil, err
		}
		i, ok := index[host]
		if !ok {
			return false, nil, errors.New("服务检查回执与下发目标不一致")
		}
		delete(index, host)
		res := &results[i]
		if status == "queued" || status == "running" {
			res.Verdict = observe.VerdictTimeout
			res.Message = "等待节点回执超时"
			continue
		}
		var opRes agentproto.OperationResult
		if json.Unmarshal(receipt, &opRes) != nil || opRes.ServiceCheck == nil {
			res.Message = strings.TrimSpace(opRes.Message)
			if res.Message == "" {
				res.Message = "节点未返回有效的服务检查回执"
			}
			continue
		}
		sc := opRes.ServiceCheck
		res.Detail = map[string]any{}
		if sc.MatchedInstances > 0 || job.CheckType == observe.CheckTypeProcess {
			res.Detail["matchedInstances"] = sc.MatchedInstances
		}
		if sc.ExitCode != nil {
			res.Detail["exitCode"] = *sc.ExitCode
		}
		switch sc.Verdict {
		case observe.VerdictPassed, observe.VerdictFailed, observe.VerdictTimeout:
			res.Verdict = sc.Verdict
		}
		res.DurationMS, res.StatusCode, res.Message = sc.DurationMS, sc.StatusCode, sc.Message
	}
	if err := rows.Err(); err != nil {
		return false, nil, err
	}
	return true, results, nil
}

func (s *Service) waitNodeCheckJobs(ctx context.Context, jobs []dispatchedNodeCheckJob, timeoutSeconds int) ([]observe.CheckResult, error) {
	deadline := time.Now().Add(time.Duration(max(15, timeoutSeconds+10)) * time.Second)
	var results []observe.CheckResult
	for len(jobs) > 0 {
		pending := jobs[:0]
		for _, job := range jobs {
			done, got, err := s.readNodeServiceCheckJob(ctx, job, !time.Now().Before(deadline))
			if err != nil {
				return nil, err
			}
			if !done {
				pending = append(pending, job)
				continue
			}
			results = append(results, got...)
		}
		jobs = pending
		if len(jobs) == 0 {
			break
		}
		timer := time.NewTimer(min(50*time.Millisecond, time.Until(deadline)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	return results, nil
}

// RunNodeServiceCheck executes one node-side CheckDefinition on hiops-agent and
// waits for completion.
func (s *Service) RunNodeServiceCheck(ctx context.Context, project, actor string, def observe.CheckDefinition, targetHosts []string, triggerType, triggerRef string) (observe.CheckRun, error) {
	if triggerType == "" {
		triggerType = observe.TriggerManual
	}
	hosts := targetHosts
	if len(hosts) == 0 {
		hosts = def.Config.TargetHosts
	}
	if observe.IsPendingConfig(def) || !hasCheckHost(hosts) {
		now := time.Now()
		msg := serviceCheckPendingMessage
		if !observe.IsPendingConfig(def) {
			msg = errCheckTargetsPendingConfig.Error()
		}
		res := observe.CheckResult{
			CheckID:   def.ID,
			CheckName: def.Name,
			CheckType: def.CheckType,
			Executor:  def.Executor,
			Attempt:   1,
			Verdict:   observe.VerdictPendingConfig,
			Message:   msg,
			CheckedAt: now,
		}
		return s.ObserveService().RecordCheckRun(ctx, observe.CheckRun{
			ProjectID:   project,
			CheckID:     def.ID,
			TriggerType: triggerType,
			TriggerRef:  triggerRef,
			Status:      observe.VerdictPendingConfig,
			TotalItems:  1,
			PassedItems: 0,
			PassRate:    0,
			Summary:     msg,
			StartedBy:   actor,
			StartedAt:   now,
			FinishedAt:  &now,
			Results:     []observe.CheckResult{res},
		}, &def)
	}
	if def.StartupDelaySeconds > 0 {
		t := time.NewTimer(time.Duration(def.StartupDelaySeconds) * time.Second)
		select {
		case <-ctx.Done():
			t.Stop()
			return observe.CheckRun{}, ctx.Err()
		case <-t.C:
		}
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return observe.CheckRun{}, err
	}
	defer tx.Rollback()
	bound := depstack.ActiveCheck(ctx)
	if bound != nil {
		if triggerType != observe.TriggerStack {
			return observe.CheckRun{}, depstack.ErrCheckChanged
		}
		if err = store.LockReleaseProject(ctx, tx, project); err != nil {
			return observe.CheckRun{}, err
		}
	}
	targets, err := s.ResolveNodeCheckTargets(ctx, tx, project, hosts)
	if err != nil {
		return observe.CheckRun{}, &observe.CheckValidationError{Message: err.Error()}
	}
	if bound != nil {
		if err = bound.PrepareDispatch(ctx, tx, project, s.LegacyAppID(), actor, triggerRef, def, targets); err != nil {
			return observe.CheckRun{}, err
		}
	}
	spec, err := s.BuildServiceCheckWork(ctx, tx, s.LegacyAppID(), def)
	if err != nil {
		return observe.CheckRun{}, &observe.CheckValidationError{Message: err.Error()}
	}
	run, err := observe.CreateRunningCheckRunTx(ctx, tx, observe.CheckRun{
		ProjectID:   project,
		CheckID:     def.ID,
		TriggerType: triggerType,
		TriggerRef:  triggerRef,
		Status:      "running",
		StartedBy:   actor,
		StartedAt:   time.Now(),
	})
	if err != nil {
		return observe.CheckRun{}, err
	}
	// An interrupted observation is not a failed probe. Preserve any results
	// already committed and leave consecutive failures and alerts unchanged.
	// A commit error can also mean that the reply was lost, so only update
	// a row that actually exists and is still running.
	needsClose := bound == nil
	defer func() {
		if !needsClose {
			return
		}
		summary := "服务检查已中断，结果未确认"
		if bound != nil {
			summary = "堆栈检查结果未确认"
		}
		detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, closeErr := s.DB.ExecContext(detached, `UPDATE observe_check_runs SET status='failed',finished_at=clock_timestamp(),
 summary=$3 WHERE project_id=$1 AND id=$2 AND status='running'`, project, run.ID, summary); closeErr != nil {
			slog.ErrorContext(detached, "无法结束已中断的服务检查", "runId", run.ID, "errorType", fmt.Sprintf("%T", closeErr))
		}
	}()
	if bound == nil {
		if err = tx.Commit(); err != nil {
			return observe.CheckRun{}, err
		}
	}

	attempts := def.Attempts
	if attempts < 1 {
		attempts = 1
	}
	for attempt := 1; attempt <= attempts; attempt++ {
		if attempt > 1 && def.IntervalSeconds > 0 {
			timer := time.NewTimer(time.Duration(def.IntervalSeconds) * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return observe.CheckRun{}, ctx.Err()
			case <-timer.C:
			}
		}
		qTx := tx
		if bound == nil {
			qTx, err = s.DB.BeginTx(ctx, nil)
			if err != nil {
				return observe.CheckRun{}, err
			}
		}
		dispatchedJobs, immediateResults, qErr := s.DispatchNodeServiceCheckTx(ctx, qTx, project, s.LegacyAppID(), actor, run.ID, def, spec, targets, attempt)
		if qErr != nil {
			qTx.Rollback()
			return observe.CheckRun{}, qErr
		}
		needsClose = true
		if err = qTx.Commit(); err != nil {
			return observe.CheckRun{}, err
		}

		received, err := s.waitNodeCheckJobs(ctx, dispatchedJobs, def.TimeoutSeconds)
		if err != nil {
			return observe.CheckRun{}, err
		}
		attemptResults := append(immediateResults, received...)

		if bound != nil {
			for i := range attemptResults {
				attemptResults[i].Message = ""
				attemptResults[i].Detail = nil
			}
		}
		wTx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			return observe.CheckRun{}, err
		}
		if err = observe.AppendCheckResultsTx(ctx, wTx, run.ID, attemptResults); err != nil {
			wTx.Rollback()
			return observe.CheckRun{}, err
		}
		if err = wTx.Commit(); err != nil {
			return observe.CheckRun{}, err
		}
	}

	fTx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return observe.CheckRun{}, err
	}
	defer fTx.Rollback()
	finalRun, err := observe.FinalizeCheckRunTx(ctx, fTx, project, run.ID, []observe.CheckDefinition{def})
	if err != nil {
		return observe.CheckRun{}, err
	}
	err = fTx.Commit()
	if err == nil {
		needsClose = false
	}
	return finalRun, err
}
