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

// resolveDatabaseScriptSource finds where the SQL file of a running step comes
// from. Only a stack that was admitted may run a file. A file of a product
// version must be the one pinned when the stack was created.
func (s *Server) resolveDatabaseScriptSource(ctx context.Context, envDB *sql.DB, envID, runID, stepKey, sqlFile string) (databaseScriptSource, error) {
	var runKind string
	if err := s.platformServer().DB.QueryRowContext(ctx, `SELECT kind FROM exec_runs WHERE id=$1 AND environment_id=$2`, runID, envID).Scan(&runKind); err != nil {
		return databaseScriptSource{}, errors.New("无法读取数据库脚本的执行记录，拒绝执行")
	}
	if runKind != execution.KindTemplate {
		return databaseScriptSource{}, errors.New("数据库脚本文件仅允许通过已受理的部署模板堆栈执行")
	}
	var source, group string
	var rawMembers, rawSQL []byte
	err := envDB.QueryRowContext(ctx, `SELECT source_version_id,run_group_id,members,version_sql FROM deploy_stacks WHERE execution_run_id=$1`, runID).Scan(&source, &group, &rawMembers, &rawSQL)
	if err != nil {
		return databaseScriptSource{}, errors.New("无法确认数据库脚本所属的堆栈，拒绝执行")
	}
	var members []struct {
		Key             string `json:"key"`
		SourceVersionID string `json:"sourceVersionId"`
	}
	var pinned map[string]struct {
		VersionID string `json:"versionId"`
		SQLFile   string `json:"sqlFile"`
		SHA256    string `json:"sha256"`
	}
	if errors.Join(json.Unmarshal(rawMembers, &members), json.Unmarshal(rawSQL, &pinned)) != nil {
		return databaseScriptSource{}, errors.New("堆栈来源记录损坏，无法确认数据库脚本来源")
	}
	if group != "" {
		found := false
		for _, m := range members {
			if strings.HasPrefix(stepKey, m.Key+":") {
				source, found = m.SourceVersionID, true
			}
		}
		if !found {
			return databaseScriptSource{}, errors.New("步骤不属于运行组的任何成员，拒绝执行数据库脚本")
		}
	}
	if source == "" {
		return databaseScriptSource{}, nil
	}
	pin, ok := pinned[stepKey]
	if !ok {
		return databaseScriptSource{}, errors.New("缺少受理时冻结的产品版本 SQL 文件绑定，拒绝执行")
	}
	if pin.VersionID != source || strings.TrimLeft(pin.SQLFile, "/") != strings.TrimLeft(strings.TrimSpace(sqlFile), "/") || !validSHA256Hex(pin.SHA256) {
		return databaseScriptSource{}, errors.New("产品版本 SQL 来源绑定不匹配，拒绝执行")
	}
	return databaseScriptSource{versionID: source, expectedSHA256: pin.SHA256}, nil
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
	var source contract.Service
	var versionSQLContent string
	var fromVersion bool
	if cfg.SQLFile != "" || cfg.KittingFile != "" {
		env, err := s.OpenEnvironment(ctx, req.EnvID)
		if err != nil {
			return execution.DispatchResult{}, errors.New("无法读取本环境的 SQL 文件来源")
		}
		source.DB = env.DB
		source.KittingKitRoot = env.options.Delivery.VersionSourceDir
		source.KittingBucket = env.options.Delivery.VersionSourceBucket
		source.Store = env.options.Delivery.Storage
		if objects, ok := environment.ResolveObjectStore(ctx, s.DB, s.options.Delivery.CredentialKey, req.EnvID); ok {
			source.Store = objects
		}
		if cfg.SQLFile != "" {
			resolved, rerr := s.resolveDatabaseScriptSource(ctx, env.DB, req.EnvID, req.RunID, req.StepKey, cfg.SQLFile)
			if rerr != nil {
				return execution.DispatchResult{}, rerr
			}
			if resolved.versionID != "" {
				content, verr := s.loadVerifiedVersionSQL(ctx, resolved.versionID, cfg.SQLFile, resolved.expectedSHA256)
				if verr != nil {
					return execution.DispatchResult{}, verr
				}
				versionSQLContent = content
				fromVersion = true
			}
		}
	}
	db, err := c.Open(ctx)
	if err != nil {
		return execution.DispatchResult{}, err
	}
	defer db.Close()
	var (
		result  string
		skipped bool
	)
	if fromVersion {
		result, skipped, err = step.New(source).ExecuteDatabaseScriptText(ctx, db, cfg.SQLFile, versionSQLContent, cfg)
	} else {
		result, skipped, err = step.New(source).ExecuteDatabaseScript(ctx, db, cfg)
	}
	if err != nil {
		return execution.DispatchResult{}, err
	}
	out, _ := json.Marshal(map[string]any{"summary": result, "skippedIdempotent": skipped})
	return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Output: out, Message: result}, nil
}
