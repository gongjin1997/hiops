package app

import (
	"context"
	"encoding/json"
	"errors"

	"hiops/internal/deploy/api/sqlfiles"
	"hiops/internal/deploy/binding"
	"hiops/internal/deploy/step"
	"hiops/internal/environment/dbconn"
	"hiops/internal/execution"
	"hiops/internal/httpx"
)

// Database names are resolved from the trusted execution environment, never
// from a step-supplied environment, session default or platform connection.
func (s *Server) registeredDatabase(ctx context.Context, env, name string) (dbconn.Connection, error) {
	if !dbconn.ValidName(name) || env == "" {
		return dbconn.Connection{}, dbconn.ErrUnavailable
	}
	c, err := dbconn.Lookup(ctx, s.DB, s.options.Delivery.CredentialKey, env, "", name)
	if err != nil {
		return dbconn.Connection{}, errors.New("本环境数据库连接已失效，请核对登记名称和配置")
	}
	return c, nil
}

func (s *Server) databaseScriptText(ctx context.Context, req execution.DispatchRequest, cfg step.DatabaseScript) (string, error) {
	if cfg.SQLFile == "" && cfg.KittingFile == "" {
		return cfg.SQLContent, nil
	}
	db, err := s.Envs.Open(ctx, req.EnvID)
	if err != nil {
		return "", sqlfiles.ErrUnavailable
	}
	// 两类环境文件都属于受理的部署，不能靠请求参数指定其他产品的文件。
	var known bool
	if err := db.QueryRowContext(ctx, `SELECT true FROM deploy_stacks d JOIN exec_runs r ON `+binding.RunJoin+`
 JOIN exec_steps step ON step.run_id=r.id AND step.step_key=$3
 WHERE d.execution_run_id=$1 AND r.environment_id=$2 AND step.executor_type='sqlTool'`, req.RunID, req.EnvID, req.StepKey).Scan(&known); err != nil {
		return "", errors.New("无法核对数据库脚本的部署记录和步骤")
	}
	if cfg.KittingFile != "" {
		data, err := sqlfiles.LoadKitting(s.options.Delivery.VersionSourceDir, cfg.KittingFile)
		return string(data), err
	}
	library := sqlfiles.Source{Env: req.EnvID, DB: db}
	return library.Load(ctx, cfg.SQLFile)
}

func (s *Server) dispatchDatabaseScript(ctx context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	var f httpx.FieldErrors
	cfg := step.ParseDatabaseScript(req.StepInput, "config", "数据库脚本", &f)
	if f.Any() {
		return execution.DispatchResult{}, f.Err()
	}
	c, err := s.registeredDatabase(ctx, req.EnvID, cfg.ConnectionRef)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	script, err := s.databaseScriptText(ctx, req, cfg)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	db, err := c.Open(ctx)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	defer db.Close()
	result, skipped, err := step.ExecuteDatabaseScript(ctx, db, cfg, script)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	out, _ := json.Marshal(map[string]any{"summary": result, "skippedIdempotent": skipped})
	return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Output: out, Message: result}, nil
}
