package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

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

func (s *Server) stackStepSourceVersionID(ctx context.Context, envDB *sql.DB, runID, stepKey string) string {
	if envDB == nil || strings.TrimSpace(runID) == "" {
		return ""
	}
	var raw []byte
	if err := envDB.QueryRowContext(ctx, `SELECT payload FROM deploy_stacks WHERE family='dp_stack_v1' AND payload->>'executionRunId'=$1 LIMIT 1`, runID).Scan(&raw); err != nil {
		return ""
	}
	var st struct {
		SourceVersionID string `json:"sourceVersionId"`
		Members         []struct {
			Key             string `json:"key"`
			SourceVersionID string `json:"sourceVersionId"`
		} `json:"members"`
	}
	if json.Unmarshal(raw, &st) != nil {
		return ""
	}
	if id := strings.TrimSpace(st.SourceVersionID); id != "" {
		return id
	}
	for _, m := range st.Members {
		if m.Key != "" && strings.HasPrefix(stepKey, m.Key+":") {
			if id := strings.TrimSpace(m.SourceVersionID); id != "" {
				return id
			}
		}
	}
	return ""
}

func (s *Server) loadVerifiedVersionSQL(ctx context.Context, envID, versionID, sqlFile string) (string, error) {
	var storedSHA, content string
	err := s.DB.QueryRowContext(ctx, `SELECT lower(f.sha256), f.content
FROM delivery_version_files f
JOIN delivery_product_versions v ON v.id = f.version_id
WHERE f.version_id=$1 AND v.status='ready' AND (v.scope='platform' OR v.env_id=$2)
  AND f.kind='sql' AND ltrim(f.rel_path, '/')=ltrim($3, '/')
LIMIT 1`, versionID, envID, sqlFile).Scan(&storedSHA, &content)
	if err != nil {
		return "", errors.New("无法读取来源产品版本中已登记的 SQL 文件，请核对来源版本和文件路径")
	}
	sum := sha256.Sum256([]byte(content))
	if hex.EncodeToString(sum[:]) != storedSHA {
		return "", errors.New("产品版本 SQL 文件摘要校验失败，拒绝执行")
	}
	return content, nil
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
	var sourceVersionID string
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
		if cfg.SQLFile != "" {
			sourceVersionID = s.stackStepSourceVersionID(ctx, env.DB, req.RunID, req.StepKey)
		}
	}
	var (
		result  string
		skipped bool
	)
	if sourceVersionID != "" && cfg.SQLFile != "" {
		content, verr := s.loadVerifiedVersionSQL(ctx, req.EnvID, sourceVersionID, cfg.SQLFile)
		if verr != nil {
			return execution.DispatchResult{}, verr
		}
		result, skipped, err = step.New(source).ExecuteDatabaseScriptText(ctx, db, cfg.SQLFile, content, cfg)
	} else {
		result, skipped, err = step.New(source).ExecuteDatabaseScript(ctx, db, appID, cfg)
	}
	if err != nil {
		return execution.DispatchResult{}, err
	}
	out, _ := json.Marshal(map[string]any{"summary": result, "skippedIdempotent": skipped})
	return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Output: out, Message: result}, nil
}
