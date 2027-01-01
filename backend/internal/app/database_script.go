package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"time"

	"hiops/internal/artifact"
	"hiops/internal/delivery/workflow"
	"hiops/internal/deploy/api/sqlfiles"
	"hiops/internal/deploy/binding"
	"hiops/internal/deploy/sqlstep"
	"hiops/internal/deploy/step"
	"hiops/internal/environment/dbconn"
	"hiops/internal/execution"
	"hiops/internal/httpx"
)

// Database names are resolved from the trusted execution environment, never
// from a step-supplied environment, session default or platform connection.
func (s *Server) registeredDatabase(ctx context.Context, req execution.DispatchRequest, name string) (dbconn.Connection, error) {
	c, err := dbconn.LookupForRun(ctx, s.DB, s.options.Delivery.CredentialKey, req.EnvID, req.RunID, name)
	if err != nil {
		return dbconn.Connection{}, errors.New("数据库登记已变化或不可用，请重新预检或从模板再次部署")
	}
	return c, nil
}

func (s *Server) databaseScriptFile(ctx context.Context, req execution.DispatchRequest, ref string) (*artifact.Snapshot, error) {
	// 环境文件只供已经受理的部署步骤使用。
	var known bool
	if err := s.DB.QueryRowContext(ctx, `SELECT true FROM deploy_stacks d JOIN exec_runs r ON `+binding.RunJoin+`
 JOIN exec_steps step ON step.run_id=r.id AND step.step_key=$3
 WHERE d.execution_run_id=$1 AND r.environment_id=$2 AND step.executor_type='sqlTool'`, req.RunID, req.EnvID, req.StepKey).Scan(&known); err != nil {
		return nil, errors.New("无法核对数据库脚本的部署记录和步骤")
	}
	library := sqlfiles.Source{Env: req.EnvID, DB: s.DB, CredentialKey: s.options.Delivery.CredentialKey}
	return library.Load(ctx, ref)
}

func (s *Server) dispatchDatabaseScript(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	var f httpx.FieldErrors
	cfg := step.ParseDatabaseScript(req.StepInput, "config", "数据库脚本", &f)
	if f.Any() {
		return execution.DispatchResult{}, f.Err()
	}
	if req.TargetKey != dbconn.TargetKey("", cfg.ConnectionRef) {
		return execution.DispatchResult{}, errors.New("数据库目标与模板选择的连接不符")
	}
	c, err := s.registeredDatabase(ctx, req, cfg.ConnectionRef)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	script := sqlstep.Text(cfg.SQLContent)
	if cfg.SQLFile != "" {
		snapshot, err := s.databaseScriptFile(ctx, req, cfg.SQLFile)
		if err != nil {
			return execution.DispatchResult{}, err
		}
		defer snapshot.Close()
		script = snapshot.Reader
	}
	db, err := c.Open(ctx)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	defer db.Close()
	result, skipped, err := step.ExecuteDatabaseScript(ctx, db, req.EnvID, cfg, script)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	out, _ := json.Marshal(map[string]any{"summary": result, "skippedIdempotent": skipped})
	return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Output: out, Message: result}, nil
}

func (s *Server) dispatchKernelSQLTool(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	if req.TargetKind != execution.TargetDatabase {
		return execution.DispatchResult{}, errors.New("数据库脚本缺少数据库目标")
	}
	switch req.RunKind {
	case execution.KindTemplate:
		return s.dispatchDatabaseScript(ctx, req)
	case execution.KindDeliveryPlan:
	default:
		return execution.DispatchResult{}, errors.New("数据库脚本请从部署模板或交付工程提交")
	}
	var in workflow.DatabaseStep
	if err := httpx.StrictJSON(bytes.NewReader(req.StepInput), &in); err != nil {
		return execution.DispatchResult{}, errors.New("数据库脚本输入解析失败")
	}
	if err := s.Workflows.LoadDatabaseStep(ctx, req, &in); err != nil {
		return execution.DispatchResult{}, err
	}
	c, err := s.registeredDatabase(ctx, req, in.RegisteredName)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	// Materialize and verify every hop before opening the target connection.
	// No transfer happens under its transaction or SQL execution timeout.
	var files []*artifact.Snapshot
	defer func() {
		for _, f := range files {
			_ = f.Close()
		}
	}()
	stage := func(id, digest string) error {
		file, err := artifact.Open(ctx, s.DB, s.options.Delivery.CredentialKey, "", id)
		if err != nil || file.SHA256 != digest || file.Size <= 0 {
			return errors.New("产品 SQL 文件与计划不符")
		}
		snapshot, err := file.Snapshot()
		if err != nil {
			return fmt.Errorf("产品 SQL 文件读取或校验失败: %w", err)
		}
		files = append(files, snapshot)
		return nil
	}
	if in.IsRollback {
		for _, r := range in.RollbackChain {
			if err := stage(r.FileID, r.RollbackDigest); err != nil {
				return execution.DispatchResult{}, err
			}
		}
	} else if err := stage(in.FileID, in.SQLDigest); err != nil {
		return execution.DispatchResult{}, err
	}
	db, err := c.Open(ctx)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	defer db.Close()

	timeout := in.TimeoutSeconds
	if timeout <= 0 {
		timeout = 300
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(min(timeout, 86400))*time.Second)
	defer cancel()
	owner := sqlstep.Scope{Environment: req.EnvID, Product: in.Product, Service: in.ServiceName}
	var result sqlstep.Result
	if in.IsRollback {
		undo := make([]sqlstep.Undo, len(in.RollbackChain))
		for i, r := range in.RollbackChain {
			undo[i] = sqlstep.Undo{From: sqlstep.AppliedVersion{Version: r.RollbackFromSQLVersion, Digest: r.ForwardDigest}, Script: files[i].Reader, Timeout: time.Duration(r.TimeoutSeconds) * time.Second}
		}
		last := in.RollbackChain[len(in.RollbackChain)-1]
		result, err = sqlstep.Rollback(runCtx, db, owner, undo, sqlstep.AppliedVersion{Version: last.SQLVersion, Digest: last.TargetSQLDigest})
		result.Digest = in.RollbackChain[0].RollbackDigest
	} else {
		result, err = sqlstep.Apply(runCtx, db, owner, sqlstep.Step{Version: in.SQLVersion, File: path.Base(in.SQLFile), Script: files[0].Reader, StatementTimeout: time.Duration(timeout) * time.Second})
	}
	if err != nil {
		return execution.DispatchResult{}, err
	}
	action := "SQL 脚本执行成功"
	if result.Skipped {
		action = "SQL 版本已执行且摘要一致，跳过重复执行"
	} else if in.IsRollback {
		action = fmt.Sprintf("已在单事务内执行 %d 个 SQL 回退脚本", len(in.RollbackChain))
	}
	summary := fmt.Sprintf("%s（耗时 %d ms，影响 %d 行）", action, result.DurationMS, result.RowsAffected)
	out, _ := json.Marshal(map[string]any{"sqlVersion": in.SQLVersion, "sha256": result.Digest, "isRollback": in.IsRollback, "skippedIdempotent": result.Skipped, "durationMs": result.DurationMS, "rowsAffected": result.RowsAffected, "summary": summary})
	return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Output: out, Message: summary}, nil
}
