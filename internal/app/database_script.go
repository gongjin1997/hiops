package app

import (
	"context"
	"encoding/json"
	"errors"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/step"
	"hiops/internal/environment"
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
	db, err := c.Open(ctx)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	defer db.Close()
	var source contract.Service
	var appID string
	if cfg.SQLFile != "" || cfg.KittingFile != "" {
		env, err := s.OpenEnvironment(ctx, req.EnvID)
		if err != nil {
			return execution.DispatchResult{}, errors.New("无法读取本环境的 SQL 文件来源")
		}
		appID = env.LegacyAppID()
		source.DB = env.DB
		source.KittingKitRoot = env.options.Delivery.VersionSourceDir
		source.KittingBucket = env.options.Delivery.VersionSourceBucket
		source.Store = env.options.Delivery.Storage
		if objects, ok := environment.ResolveObjectStore(ctx, s.DB, s.options.Delivery.CredentialKey, req.EnvID); ok {
			source.Store = objects
		}
	}
	result, skipped, err := step.New(source).ExecuteDatabaseScript(ctx, db, appID, cfg)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	out, _ := json.Marshal(map[string]any{"summary": result, "skippedIdempotent": skipped})
	return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Output: out, Message: result}, nil
}
