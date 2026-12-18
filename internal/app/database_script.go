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

func (s *Server) resolveDatabaseScriptSource(ctx context.Context, envDB *sql.DB, envID, appID, runID, stepKey, sqlFile string) (databaseScriptSource, error) {
	runID = strings.TrimSpace(runID)
	stepKey = strings.TrimSpace(stepKey)
	if envDB == nil || runID == "" || stepKey == "" {
		return databaseScriptSource{}, errors.New("无法确认数据库脚本的执行来源记录，拒绝执行")
	}
	root := s.platformServer()
	var runKind, sourceRef string
	if err := root.DB.QueryRowContext(ctx, `SELECT kind, source_ref FROM exec_runs WHERE id=$1 AND env_id=$2`, runID, envID).Scan(&runKind, &sourceRef); err != nil {
		return databaseScriptSource{}, errors.New("无法读取数据库脚本的执行记录，拒绝执行")
	}
	if runKind != execution.KindTemplate {
		return databaseScriptSource{}, errors.New("数据库脚本文件仅允许通过已受理的部署模板堆栈执行")
	}

	rows, err := envDB.QueryContext(ctx, `SELECT id, payload FROM deploy_stacks WHERE family='dp_stack_v1' AND payload->>'executionRunId'=$1 LIMIT 2`, runID)
	if err != nil {
		return databaseScriptSource{}, errors.New("无法读取数据库脚本所属堆栈来源记录，拒绝执行")
	}
	defer rows.Close()
	var rowID string
	var raw []byte
	count := 0
	for rows.Next() {
		count++
		if count > 1 {
			return databaseScriptSource{}, errors.New("数据库脚本所属堆栈来源记录不唯一，拒绝执行")
		}
		if err := rows.Scan(&rowID, &raw); err != nil {
			return databaseScriptSource{}, errors.New("无法读取数据库脚本所属堆栈来源记录，拒绝执行")
		}
	}
	if err := rows.Err(); err != nil || count != 1 {
		return databaseScriptSource{}, errors.New("无法确认数据库脚本所属堆栈来源记录，拒绝执行")
	}

	var st struct {
		ID              string `json:"id"`
		AppID           string `json:"appId"`
		ExecutionRunID  string `json:"executionRunId"`
		TemplateID      string `json:"templateId"`
		SourceVersionID string `json:"sourceVersionId"`
		RunGroupID      string `json:"runGroupId"`
		Members         []struct {
			Key             string `json:"key"`
			TemplateID      string `json:"templateId"`
			SourceVersionID string `json:"sourceVersionId"`
		} `json:"members"`
		VersionSQL map[string]struct {
			VersionID string `json:"versionId"`
			SQLFile   string `json:"sqlFile"`
			SHA256    string `json:"sha256"`
		} `json:"versionSqlBindings"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return databaseScriptSource{}, errors.New("堆栈来源记录损坏，无法确认数据库脚本来源")
	}
	if strings.TrimSpace(st.ExecutionRunID) != runID ||
		(strings.TrimSpace(st.ID) != "" && strings.TrimSpace(st.ID) != rowID) ||
		(strings.TrimSpace(st.AppID) != "" && strings.TrimSpace(st.AppID) != appID) {
		return databaseScriptSource{}, errors.New("堆栈来源记录与当前执行不匹配，拒绝执行")
	}

	var sourceVersionID string
	isRunGroup := strings.TrimSpace(st.RunGroupID) != "" || len(st.Members) > 0 || strings.HasPrefix(strings.TrimSpace(sourceRef), "run-group:")
	if isRunGroup {
		matchedCount := 0
		var matchedTplID, matchedVerID string
		for _, m := range st.Members {
			if m.Key != "" && strings.HasPrefix(stepKey, m.Key+":") {
				matchedCount++
				matchedTplID = strings.TrimSpace(m.TemplateID)
				matchedVerID = strings.TrimSpace(m.SourceVersionID)
			}
		}
		if matchedCount != 1 {
			return databaseScriptSource{}, errors.New("无法唯一匹配运行组成员来源，拒绝执行数据库脚本")
		}
		if matchedTplID == "" {
			return databaseScriptSource{}, errors.New("运行组成员缺少模板来源记录，拒绝执行数据库脚本")
		}
		if rootVer := strings.TrimSpace(st.SourceVersionID); rootVer != "" && rootVer != matchedVerID {
			return databaseScriptSource{}, errors.New("堆栈与运行组成员的产品版本来源不一致，拒绝执行数据库脚本")
		}
		sourceVersionID = matchedVerID
	} else {
		if strings.TrimSpace(st.TemplateID) == "" {
			return databaseScriptSource{}, errors.New("堆栈缺少模板来源记录，拒绝执行数据库脚本")
		}
		sourceVersionID = strings.TrimSpace(st.SourceVersionID)
	}

	bound, hasBound := st.VersionSQL[stepKey]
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

func (s *Server) loadVerifiedVersionSQL(ctx context.Context, envID, versionID, sqlFile, expectedSHA string) (string, error) {
	expectedSHA = strings.ToLower(strings.TrimSpace(expectedSHA))
	if !validSHA256Hex(expectedSHA) {
		return "", errors.New("缺少受理时冻结的产品版本 SQL 摘要绑定，拒绝执行")
	}
	root := s.platformServer()
	rows, err := root.DB.QueryContext(ctx, `SELECT lower(f.sha256), f.content
FROM delivery_version_files f
JOIN delivery_product_versions v ON v.id = f.version_id
WHERE f.version_id=$1 AND v.status='ready' AND (v.scope='platform' OR v.env_id=$2)
  AND f.kind='sql' AND ltrim(f.rel_path, '/')=ltrim($3, '/')
LIMIT 2`, versionID, envID, sqlFile)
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
	var appID string
	var versionSQLContent string
	var fromVersion bool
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
			resolved, rerr := s.resolveDatabaseScriptSource(ctx, env.DB, req.EnvID, appID, req.RunID, req.StepKey, cfg.SQLFile)
			if rerr != nil {
				return execution.DispatchResult{}, rerr
			}
			if resolved.versionID != "" {
				content, verr := s.loadVerifiedVersionSQL(ctx, req.EnvID, resolved.versionID, cfg.SQLFile, resolved.expectedSHA256)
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
		result, skipped, err = step.New(source).ExecuteDatabaseScript(ctx, db, appID, cfg)
	}
	if err != nil {
		return execution.DispatchResult{}, err
	}
	out, _ := json.Marshal(map[string]any{"summary": result, "skippedIdempotent": skipped})
	return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Output: out, Message: result}, nil
}
