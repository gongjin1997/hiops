package app

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"hiops/internal/deploy/api/sqlfiles"
	"hiops/internal/deploy/stack"
	"hiops/internal/deploy/step"
	"hiops/internal/environment/dbconn"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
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

type databaseScriptSource struct {
	versionID      string
	expectedSHA256 string
}

func validSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func (s *Server) resolveDatabaseScriptSource(ctx context.Context, envDB *sql.DB, envID, runID, stepKey, sqlFile string) (databaseScriptSource, error) {
	runID = strings.TrimSpace(runID)
	stepKey = strings.TrimSpace(stepKey)
	if envDB == nil || runID == "" || stepKey == "" {
		return databaseScriptSource{}, errors.New("无法确认数据库脚本的执行来源记录，拒绝执行")
	}
	var sourceVersionID string
	var members, raw []byte
	err := envDB.QueryRowContext(ctx, `SELECT d.source_version_id,CASE WHEN d.run_group_id<>'' THEN d.members END,d.version_sql->$3::text
 FROM deploy_stacks d JOIN exec_runs r ON `+stack.RunJoin+`
 WHERE d.execution_run_id=$1 AND r.environment_id=$2`, runID, envID, stepKey).Scan(&sourceVersionID, &members, &raw)
	if err != nil {
		return databaseScriptSource{}, errors.New("无法确认数据库脚本的堆栈和执行来源，拒绝执行")
	}
	if len(members) > 0 {
		var items []struct {
			Key             string `json:"key"`
			TemplateID      string `json:"templateId"`
			SourceVersionID string `json:"sourceVersionId"`
		}
		key, _, ok := strings.Cut(stepKey, ":")
		if !ok || key == "" || json.Unmarshal(members, &items) != nil {
			return databaseScriptSource{}, errors.New("无法读取运行组成员来源，拒绝执行数据库脚本")
		}
		matches := 0
		for _, m := range items {
			if m.Key == key {
				if m.TemplateID == "" {
					return databaseScriptSource{}, errors.New("运行组成员缺少模板来源记录，拒绝执行数据库脚本")
				}
				sourceVersionID = m.SourceVersionID
				matches++
			}
		}
		if matches != 1 {
			return databaseScriptSource{}, errors.New("无法唯一匹配运行组成员来源，拒绝执行数据库脚本")
		}
	}
	hasBound := len(raw) > 0
	var bound struct {
		VersionID string `json:"versionId"`
		SQLFile   string `json:"sqlFile"`
		SHA256    string `json:"sha256"`
	}
	if hasBound && json.Unmarshal(raw, &bound) != nil {
		return databaseScriptSource{}, errors.New("数据库脚本文件绑定无效，拒绝执行")
	}
	if sourceVersionID == "" {
		if hasBound {
			return databaseScriptSource{}, errors.New("普通堆栈存在冲突的产品版本 SQL 绑定，拒绝执行")
		}
		return databaseScriptSource{}, nil
	}
	if !hasBound {
		return databaseScriptSource{}, errors.New("缺少受理时冻结的产品版本 SQL 文件绑定，拒绝执行")
	}
	wantVer := strings.TrimSpace(bound.VersionID)
	wantFile := strings.TrimLeft(strings.TrimSpace(bound.SQLFile), "/")
	gotFile := strings.TrimLeft(strings.TrimSpace(sqlFile), "/")
	wantSHA := strings.ToLower(strings.TrimSpace(bound.SHA256))
	if wantVer != sourceVersionID || wantFile != gotFile || !validSHA256Hex(wantSHA) {
		return databaseScriptSource{}, errors.New("产品版本 SQL 来源绑定不匹配或已被篡改，拒绝执行")
	}
	return databaseScriptSource{versionID: sourceVersionID, expectedSHA256: wantSHA}, nil
}

func (s *Server) loadVerifiedVersionSQL(ctx context.Context, versionID, sqlFile, expectedSHA string) (string, error) {
	expectedSHA = strings.ToLower(strings.TrimSpace(expectedSHA))
	if !validSHA256Hex(expectedSHA) {
		return "", errors.New("缺少受理时冻结的产品版本 SQL 摘要绑定，拒绝执行")
	}
	root := s.platformServer()
	rows, err := root.DB.QueryContext(ctx, `SELECT lower(f.sha256), f.content
FROM delivery_version_files f
JOIN delivery_product_versions v ON v.id = f.version_id
WHERE f.version_id=$1 AND v.status='ready'
  AND f.kind='sql' AND ltrim(f.rel_path, '/')=ltrim($2, '/')
LIMIT 2`, versionID, sqlFile)
	if err != nil {
		return "", errors.New("无法读取来源产品版本中已登记的 SQL 文件，请核对来源版本和文件路径")
	}
	defer rows.Close()
	var storedSHA, content string
	count := 0
	for rows.Next() {
		count++
		if count > 1 {
			return "", errors.New("来源产品版本中存在多个同名 SQL 文件，拒绝执行")
		}
		if err := rows.Scan(&storedSHA, &content); err != nil {
			return "", errors.New("无法读取来源产品版本中已登记的 SQL 文件，请核对来源版本和文件路径")
		}
	}
	if err := rows.Err(); err != nil || count != 1 {
		return "", errors.New("无法读取来源产品版本中已登记的 SQL 文件，请核对来源版本和文件路径")
	}
	sum := sha256.Sum256([]byte(content))
	actual := hex.EncodeToString(sum[:])
	if actual != storedSHA {
		return "", errors.New("产品版本 SQL 文件摘要校验失败，拒绝执行")
	}
	if actual != expectedSHA {
		return "", errors.New("产品版本 SQL 文件已变化或被替换，拒绝执行")
	}
	return content, nil
}

func (s *Server) nativeSQLFiles(env string, db *sql.DB) bool {
	target := s.activeEnvironment(env, db)
	if target == nil {
		return false
	}
	o := &target.options.Delivery
	return target.autoBoundDelivery && o.Storage.IsNative() && o.Storage.Configured() &&
		o.Storage.DefaultBucket == objectstore.NativeBucket && o.VersionSourceBucket == objectstore.NativeBucket &&
		o.VersionSourceDir == ""
}

func (s *Server) databaseScriptText(ctx context.Context, req execution.DispatchRequest, cfg step.DatabaseScript) (string, error) {
	if cfg.SQLFile == "" && cfg.KittingFile == "" {
		return cfg.SQLContent, nil
	}
	env, err := s.OpenEnvironment(ctx, req.EnvID)
	if err != nil {
		return "", sqlfiles.ErrUnavailable
	}
	if cfg.KittingFile != "" {
		data, err := sqlfiles.LoadKitting(env.options.Delivery.VersionSourceDir, cfg.KittingFile)
		return string(data), err
	}
	source, err := s.resolveDatabaseScriptSource(ctx, env.DB, req.EnvID, req.RunID, req.StepKey, cfg.SQLFile)
	if err != nil {
		return "", err
	}
	if source.versionID != "" {
		return s.loadVerifiedVersionSQL(ctx, source.versionID, cfg.SQLFile, source.expectedSHA256)
	}
	library := sqlfiles.Source{Env: req.EnvID, DB: env.DB, Native: s.nativeSQLFiles}
	return library.LoadNative(ctx, cfg.SQLFile)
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
