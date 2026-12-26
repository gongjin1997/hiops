package engineering

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"hiops/internal/cmdb/hostref"

	"hiops/internal/agentproto"
	depstack "hiops/internal/deploy/stack"
	execpkg "hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/ops"
	"hiops/internal/store"
)

const (
	serviceCheckPendingMessage = "存在待配置的服务检查项，请在服务目录补全检查配置后继续"
	hostWithoutAgentMessage    = "主机没有接入 hiops-agent，不能执行检查"
)

var errCheckTargetsPendingConfig = errors.New("节点侧检查尚未配置目标主机")

type dispatchedNodeCheckJob struct {
	JobID       string   `json:"jobId"`
	CheckID     string   `json:"checkId"`
	CheckName   string   `json:"checkName"`
	CheckType   string   `json:"checkType"`
	Attempt     int      `json:"attempt"`
	TargetHosts []string `json:"targetHosts"`
}

// ExtractExplicitCheckTargetHosts returns only explicitly configured target
// hosts (check definition targetHosts or engineering goRelease.nodeIds).
// Parameter-name substring heuristics are intentionally not used.
func ExtractExplicitCheckTargetHosts(targetHosts []string, engineeringConfig httpx.PortalInput) []string {
	candidates := make([]string, 0, len(targetHosts))
	for _, h := range targetHosts {
		if trimmed := strings.TrimSpace(h); trimmed != "" {
			candidates = append(candidates, trimmed)
		}
	}
	if len(candidates) == 0 && engineeringConfig != nil {
		params := mapField(engineeringConfig, "params")
		if native := mapField(params, "goRelease"); native != nil {
			if ids, ok := native["nodeIds"].([]any); ok {
				for _, v := range ids {
					if id, ok := v.(string); ok && strings.TrimSpace(id) != "" {
						candidates = append(candidates, strings.TrimSpace(id))
					}
				}
			}
		}
	}
	return candidates
}

func (s *Service) ResolveNodeCheckTargets(ctx context.Context, tx *sql.Tx, project string, targetHosts []string, engineeringConfig httpx.PortalInput) ([]execpkg.Target, error) {
	candidates := ExtractExplicitCheckTargetHosts(targetHosts, engineeringConfig)
	if len(candidates) == 0 {
		return nil, errCheckTargetsPendingConfig
	}

	var hasCMDB bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('cmdb_instances') IS NOT NULL`).Scan(&hasCMDB); err != nil {
		return nil, err
	}

	resolved := make([]execpkg.Target, 0, len(candidates))
	seen := make(map[string]bool, len(candidates))
	for _, cand := range candidates {
		tgt, err := resolveCheckHostAssetTx(ctx, tx, project, cand, hasCMDB)
		if err != nil {
			return nil, err
		}
		key := tgt.HostName
		if key == "" {
			key = tgt.HostID
		}
		if !seen[key] {
			seen[key] = true
			resolved = append(resolved, tgt)
		}
	}
	return resolved, nil
}

func resolveCheckHostAssetTx(ctx context.Context, tx *sql.Tx, project, cand string, hasCMDB bool) (execpkg.Target, error) {
	// 1. Hosts with hiops-agent
	rows, err := tx.QueryContext(ctx, `SELECT id,name,coalesce(address,'') FROM node_agents
 WHERE project_id=$1 AND disabled_at IS NULL AND retired_at IS NULL AND (id=$2 OR name=$2 OR address=$2)
 ORDER BY id ASC LIMIT 2`, project, cand)
	if err != nil {
		return execpkg.Target{}, err
	}
	var nodeMatches []execpkg.Target
	for rows.Next() {
		var t execpkg.Target
		if err = rows.Scan(&t.HostID, &t.HostName, &t.Address); err != nil {
			rows.Close()
			return execpkg.Target{}, err
		}
		t.Environment = project
		nodeMatches = append(nodeMatches, t)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return execpkg.Target{}, err
	}
	rows.Close()
	if len(nodeMatches) > 1 {
		return execpkg.Target{}, fmt.Errorf("目标主机标识 %s 匹配到多个节点，请使用唯一主机名或编号", cand)
	}
	if len(nodeMatches) == 1 {
		return nodeMatches[0], nil
	}

	// 2. Native host assets (inventory_assets, covering hosts without hiops-agent)
	assetRows, err := tx.QueryContext(ctx, `SELECT id,name,coalesce(attrs->>'ip', attrs->>'address', '') FROM cmdb_inventory_assets
 WHERE project_id=$1 AND retired_at IS NULL
   AND (id=$2 OR name=$2 OR external_key=$2 OR coalesce(attrs->>'ip','')=$2 OR coalesce(attrs->>'address','')=$2)
 ORDER BY id ASC LIMIT 2`, project, cand)
	if err != nil {
		return execpkg.Target{}, err
	}
	var assetMatches []execpkg.Target
	for assetRows.Next() {
		var t execpkg.Target
		if err = assetRows.Scan(&t.HostID, &t.HostName, &t.Address); err != nil {
			assetRows.Close()
			return execpkg.Target{}, err
		}
		t.Environment = project
		assetMatches = append(assetMatches, t)
	}
	if err = assetRows.Err(); err != nil {
		assetRows.Close()
		return execpkg.Target{}, err
	}
	assetRows.Close()
	if len(assetMatches) > 1 {
		return execpkg.Target{}, fmt.Errorf("目标主机标识 %s 匹配到多个主机资产，请使用唯一主机名或编号", cand)
	}
	if len(assetMatches) == 1 {
		return assetMatches[0], nil
	}

	// 3. CMDB host assets (cmdb_host_t)
	if hasCMDB {
		cmdbRows, err := tx.QueryContext(ctx, `SELECT id, coalesce(payload->>'host_name',''), coalesce(payload->>'host_innerip','')
 FROM cmdb_instances
 WHERE `+hostref.InUse("cmdb_instances")+`
   AND (id=$1 OR payload->>'host_name'=$1 OR payload->>'host_innerip'=$1)
 ORDER BY id ASC LIMIT 2`, cand)
		if err != nil {
			return execpkg.Target{}, err
		}
		var cmdbMatches []execpkg.Target
		for cmdbRows.Next() {
			var t execpkg.Target
			if err = cmdbRows.Scan(&t.HostID, &t.HostName, &t.Address); err != nil {
				cmdbRows.Close()
				return execpkg.Target{}, err
			}
			t.Environment = project
			cmdbMatches = append(cmdbMatches, t)
		}
		if err = cmdbRows.Err(); err != nil {
			cmdbRows.Close()
			return execpkg.Target{}, err
		}
		cmdbRows.Close()
		if len(cmdbMatches) > 1 {
			return execpkg.Target{}, fmt.Errorf("目标主机标识 %s 匹配到多个 CMDB 主机资产，请使用唯一主机名或编号", cand)
		}
		if len(cmdbMatches) == 1 {
			return cmdbMatches[0], nil
		}
	}

	return execpkg.Target{}, fmt.Errorf("未找到已登记的目标主机资产：%s", cand)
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
	for _, target := range targets {
		resolved, err := execpkg.ResolveTargetsTx(ctx, tx, project, []execpkg.Target{target})
		switch {
		case errors.Is(err, execpkg.ErrHostRetired):
			return nil, nil, errors.New("目标主机已退役，不能执行服务检查")
		case errors.Is(err, execpkg.ErrHostUnregistered):
			immediate = append(immediate, observe.CheckResult{
				CheckID: def.ID, CheckName: def.Name, CheckType: def.CheckType, Executor: observe.ExecutorNode,
				TargetHost: target.HostName, Attempt: attempt, Verdict: observe.VerdictFailed,
				Message: hostWithoutAgentMessage, CheckedAt: time.Now(),
			})
			continue
		case err != nil:
			return nil, nil, err
		}
		hosts = append(hosts, resolved[0].HostName)
		job.Servers = append(job.Servers, ops.BasicServer{HostName: resolved[0].HostName, Address: resolved[0].Address})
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

func (s *Service) readNodeServiceCheckJob(ctx context.Context, tx *sql.Tx, jobID, checkID, checkName, checkType string, attempt int) (bool, []observe.CheckResult, error) {
	if attempt < 1 {
		attempt = 1
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.node_name, t.status, coalesce(t.receipt,'{}'::jsonb), j.deadline <= clock_timestamp()
 FROM ops_basic_targets t JOIN ops_basic_jobs j ON j.job=t.job
 WHERE t.job=$1 ORDER BY t.ordinal ASC, t.id ASC`, jobID)
	if err != nil {
		return false, nil, err
	}
	defer rows.Close()

	type targetRow struct {
		host    string
		status  string
		receipt []byte
		expired bool
	}
	var targets []targetRow
	for rows.Next() {
		var r targetRow
		if err = rows.Scan(&r.host, &r.status, &r.receipt, &r.expired); err != nil {
			return false, nil, err
		}
		targets = append(targets, r)
	}
	if err = rows.Err(); err != nil {
		return false, nil, err
	}
	if len(targets) == 0 {
		return true, []observe.CheckResult{{
			CheckID:   checkID,
			CheckName: checkName,
			CheckType: checkType,
			Executor:  observe.ExecutorNode,
			Attempt:   attempt,
			Verdict:   observe.VerdictFailed,
			Message:   "未找到节点检查目标记录",
			CheckedAt: time.Now(),
		}}, nil
	}

	results := make([]observe.CheckResult, 0, len(targets))
	now := time.Now()
	for _, t := range targets {
		if t.status == "queued" || t.status == "running" {
			if !t.expired {
				return false, nil, nil
			}
			results = append(results, observe.CheckResult{
				CheckID:    checkID,
				CheckName:  checkName,
				CheckType:  checkType,
				Executor:   observe.ExecutorNode,
				TargetHost: t.host,
				Attempt:    attempt,
				Verdict:    observe.VerdictTimeout,
				Message:    "等待节点回执超时",
				CheckedAt:  now,
			})
			continue
		}
		var opRes agentproto.OperationResult
		if json.Unmarshal(t.receipt, &opRes) == nil && opRes.ServiceCheck != nil {
			sc := opRes.ServiceCheck
			detail := map[string]any{}
			if sc.MatchedInstances > 0 || checkType == observe.CheckTypeProcess {
				detail["matchedInstances"] = sc.MatchedInstances
			}
			if sc.ExitCode != nil {
				detail["exitCode"] = *sc.ExitCode
			}
			verdict := sc.Verdict
			if verdict != observe.VerdictPassed && verdict != observe.VerdictFailed && verdict != observe.VerdictTimeout {
				verdict = observe.VerdictFailed
			}
			results = append(results, observe.CheckResult{
				CheckID:    checkID,
				CheckName:  checkName,
				CheckType:  checkType,
				Executor:   observe.ExecutorNode,
				TargetHost: t.host,
				Attempt:    attempt,
				Verdict:    verdict,
				DurationMS: sc.DurationMS,
				StatusCode: sc.StatusCode,
				Message:    sc.Message,
				Detail:     detail,
				CheckedAt:  now,
			})
			continue
		}
		msg := strings.TrimSpace(opRes.Message)
		if msg == "" {
			msg = "节点未返回有效的服务检查回执"
		}
		results = append(results, observe.CheckResult{
			CheckID:    checkID,
			CheckName:  checkName,
			CheckType:  checkType,
			Executor:   observe.ExecutorNode,
			TargetHost: t.host,
			Attempt:    attempt,
			Verdict:    observe.VerdictFailed,
			Message:    msg,
			CheckedAt:  now,
		})
	}
	return true, results, nil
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
	if observe.IsPendingConfig(def) || len(ExtractExplicitCheckTargetHosts(hosts, nil)) == 0 {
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
	targets, err := s.ResolveNodeCheckTargets(ctx, tx, project, hosts, nil)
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
	needsClose := false
	if bound == nil {
		if err = tx.Commit(); err != nil {
			return observe.CheckRun{}, err
		}
	} else {
		// A failed first handoff rolls back the run. On interruption after
		// handoff, do not leave the accepted observation permanently running.
		defer func() {
			if !needsClose {
				return
			}
			detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_, _ = s.DB.ExecContext(detached, `UPDATE observe_check_runs SET status='failed',finished_at=clock_timestamp(),
            summary='堆栈检查结果未确认' WHERE project_id=$1 AND id=$2 AND status='running'`, project, run.ID)
		}()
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
		if err = qTx.Commit(); err != nil {
			return observe.CheckRun{}, err
		}

		needsClose = bound != nil
		attemptResults := append([]observe.CheckResult{}, immediateResults...)
		if len(dispatchedJobs) > 0 {
			waitLimit := time.Duration(def.TimeoutSeconds+10) * time.Second
			if waitLimit < 15*time.Second {
				waitLimit = 15 * time.Second
			}
			deadline := time.Now().Add(waitLimit)
			doneByJob := make(map[string]bool, len(dispatchedJobs))
			for len(doneByJob) < len(dispatchedJobs) {
				for _, dj := range dispatchedJobs {
					if doneByJob[dj.JobID] {
						continue
					}
					pTx, err := s.DB.BeginTx(ctx, nil)
					if err != nil {
						return observe.CheckRun{}, err
					}
					done, res, rErr := s.readNodeServiceCheckJob(ctx, pTx, dj.JobID, def.ID, def.Name, def.CheckType, attempt)
					pTx.Rollback()
					if rErr != nil {
						return observe.CheckRun{}, rErr
					}
					if done {
						doneByJob[dj.JobID] = true
						attemptResults = append(attemptResults, res...)
					}
				}
				if len(doneByJob) == len(dispatchedJobs) {
					break
				}
				if time.Now().After(deadline) {
					for _, dj := range dispatchedJobs {
						if doneByJob[dj.JobID] {
							continue
						}
						for _, hName := range dj.TargetHosts {
							attemptResults = append(attemptResults, observe.CheckResult{
								CheckID:    def.ID,
								CheckName:  def.Name,
								CheckType:  def.CheckType,
								Executor:   observe.ExecutorNode,
								TargetHost: hName,
								Attempt:    attempt,
								Verdict:    observe.VerdictTimeout,
								Message:    "等待节点服务检查回执超时",
								CheckedAt:  time.Now(),
							})
						}
					}
					break
				}
				t := time.NewTimer(50 * time.Millisecond)
				select {
				case <-ctx.Done():
					t.Stop()
					return observe.CheckRun{}, ctx.Err()
				case <-t.C:
				}
			}
		}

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
