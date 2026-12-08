package deploy

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"hiops/internal/httpx"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	sqlToolStepType     = "sqlTool"
	modelResourcePlugin = "local-model-resource"
	modelResourcePrefix = "model-resource:"
)

type modelResourceStep struct {
	Kind     string   `json:"kind"`
	ModelID  string   `json:"modelId"`
	Disabled bool     `json:"disabled,omitempty"`
	Spec     document `json:"spec,omitempty"`
	Timeout  int      `json:"timeout,omitempty"`
	Stage    string   `json:"stage,omitempty"`
	Result   string   `json:"result,omitempty"`
	Message  string   `json:"message,omitempty"`
}

type pendingModelResource struct {
	Kind    string          `json:"kind"`
	Action  string          `json:"action"`
	SQLTool *sqlToolRequest `json:"sqlTool,omitempty"`
}

func isModelResourceStep(kind string) bool {
	return kind == sqlToolStepType
}

func isModelResourceStepLower(kind string) bool {
	return kind == "sqltool"
}

func modelResourceBinding(env, app string) string {
	return modelResourcePrefix + resourceNetworkID(env, app)
}

func modelResourceGraphBinding(job document, steps []document) string {
	return deploymentGraphBinding("model-resource-graph-v1", job, steps)
}

func validateModelResourceStep(kind string, point document) (modelResourceStep, error) {
	step := modelResourceStep{
		Kind:     kind,
		Disabled: point["disable"] == true,
		Spec:     maps.Clone(point),
	}
	if step.Disabled {
		return step, nil
	}
	if kind != sqlToolStepType {
		return step, modelError(retiredStepTypeLabel + ": " + kind)
	}
	if err := validateSQLToolStep(point); err != nil {
		return step, err
	}
	return step, nil
}

func (s service) admitModelResourcePlans(ctx context.Context, tx *sql.Tx, app, actor, action string, plans []*deploymentJob) (string, error) {
	if s.parameterApp != app || s.parameterEnvironment == "" {
		return "", modelError("本环境尚未启用数据库脚本步骤")
	}
	allowed, err := s.canDeployStack(ctx, tx, actor, action, false)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", modelError("当前账号缺少本环境数据库脚本步骤权限")
	}
	binding := modelResourceBinding(s.parameterEnvironment, app)
	for _, p := range plans {
		p.resourceBinding = binding
	}
	return binding, nil
}

func (s service) modelResourceBindingsAvailable(app string, work runtimeWork) bool {
	if work.resourceBinding == "" {
		return true
	}
	return work.resourceBinding == modelResourceBinding(s.parameterEnvironment, app)
}

func (s service) resolveStepFieldMap(ctx context.Context, tx *sql.Tx, work runtimeWork, job, run document, stepType string, fields map[string]string) (map[string]string, error) {
	exprs := make([]string, 0, len(fields))
	for _, v := range fields {
		exprs = append(exprs, modelFileContextField(v, work.actor, work.appID))
	}
	values, err := s.loadDeploymentFields(ctx, tx, work.appID, job, run, work.inputs, exprs)
	if err != nil {
		return nil, err
	}
	fnDoc := document{}
	for k, v := range fields {
		resolved, err := values.text(modelFileContextField(v, work.actor, work.appID), 64<<10)
		if err != nil {
			return nil, err
		}
		fnDoc[k] = resolved
	}
	scope := DeploymentFunctionScope{Environment: s.parameterEnvironment, App: work.appID, Actor: work.actor, StepType: stepType}
	fnOut, err := resolveDeploymentFunctions(ctx, fnDoc, scope, s.deploymentFunctionResolver(tx))
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(fields))
	for k := range fields {
		out[k] = fnOut.string(k)
	}
	return out, nil
}

func (s service) advanceModelResource(ctx context.Context, tx *sql.Tx, job, task, run document, now time.Time) (string, *deploymentStepCall, error) {
	app, id := job.string("appId"), task.string("taskId")
	work, found, err := s.readRuntimeWork(ctx, tx, job.string("jobId"), app)
	if err != nil {
		return "", nil, err
	}
	if !found || work.actor != job.string("createBy") || work.resourceBinding != modelResourceBinding(s.parameterEnvironment, app) ||
		work.resourceGraph != modelResourceGraphBinding(job, job.objects("taskList")) {
		return "", nil, nil
	}
	step, ok := work.resourceSteps[id]
	if !ok {
		return "", nil, nil
	}
	finish := func(state, message string) (string, *deploymentStepCall, error) {
		step.Result, step.Message = state, message
		work.resourceSteps[id] = step
		if err := s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
			return "", nil, err
		}
		st, err := finishControlStep(ctx, tx, app, id, task, state, message, step.Kind, now)
		return st, nil, err
	}
	if step.Disabled {
		return finish("success", "步骤已禁用，跳过")
	}
	if step.Result != "" {
		return step.Result, nil, nil
	}
	if work.pendingTask.Valid {
		if work.pendingTask.String != id {
			return "running", nil, nil
		}
		if task.string("configPhase") == "sending" {
			return finish("fail", "上次数据库脚本请求在发包中中断，结果待人工核对，不重复下发")
		}
		return "running", nil, nil
	}
	allowed, err := s.canDeployStack(ctx, tx, work.actor, work.action, true)
	if err != nil {
		return "", nil, err
	}
	if !allowed {
		return finish("fail", "原账号的部署权限已撤销")
	}
	dispatch := func(req *pendingModelResource) (string, *deploymentStepCall, error) {
		work.resourceSteps[id] = step
		if err := s.updateRuntimeWorkInputs(ctx, tx, work, work.inputs); err != nil {
			return "", nil, err
		}
		call := &deploymentStepCall{
			app: app, job: work.jobID, task: id, actor: work.actor, binding: work.binding,
			modelResource: req,
		}
		if err := s.prepareDeploymentAttempt(ctx, tx, work, call, req, task, now); err != nil {
			return "", nil, err
		}
		task["status"] = "running"
		if err := saveDocument(ctx, tx, taskFamily, id, task); err != nil {
			return "", nil, err
		}
		return "running", call, nil
	}
	if step.Kind == sqlToolStepType {
		return s.planSQLToolStep(ctx, tx, work, job, task, run, &step, finish, dispatch)
	}
	return finish("fail", retiredStepTypeLabel)
}

func (s service) sendModelResourceStep(ctx context.Context, call deploymentStepCall) error {
	req := call.modelResource
	if req == nil {
		return nil
	}
	permitted, err := s.permitModelSendAPIWrite(ctx, call)
	if err != nil || !permitted {
		return err
	}
	netCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	outcomeState, outcomeMsg := "fail", retiredStepTypeLabel
	if req.Kind == sqlToolStepType {
		msg, err := executeSQLTool(netCtx, req.SQLTool)
		if err != nil {
			outcomeState, outcomeMsg = "fail", err.Error()
		} else {
			outcomeState, outcomeMsg = "success", msg
		}
	}
	saveCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	return s.finishModelResourceCall(saveCtx, call, outcomeState, outcomeMsg)
}

type sqlToolRequest struct {
	ConnectionURL string `json:"connectionUrl"`
	Username      string `json:"username"`
	Password      string `json:"password"`
	SQLFile       string `json:"sqlFile,omitempty"`
	SQLContent    string `json:"sqlContent,omitempty"`
	SQLVersion    string `json:"sqlVersion,omitempty"`
	ForceExecute  bool   `json:"forceExecute,omitempty"`
}

var riskyJDBCProps = []string{"allowloadlocalinfile", "allowurlinlocalinfile", "socketfactory"}

func validateSQLToolStep(point document) error {
	for _, k := range []string{"username", "password", "connectionUrl"} {
		if strings.TrimSpace(point.string(k)) == "" {
			return modelError("sqlTool 步骤缺少必填字段 " + k)
		}
	}
	sqlFile := strings.TrimSpace(point.string("sqlFile"))
	sqlContent := strings.TrimSpace(point.string("sqlContent"))
	sqlVersion := strings.TrimSpace(point.string("sqlVersion"))
	kittingFile := strings.TrimSpace(point.string("kittingFile"))

	if (sqlFile == "" && kittingFile == "" && sqlContent == "") || ((sqlFile != "" || kittingFile != "") && sqlContent != "") {
		return modelError("sql文件或sql文本为二选一关系")
	}
	if sqlContent != "" && sqlVersion != "" {
		return modelError("执行sql文本时不进行版本管理")
	}
	if (sqlFile != "" || kittingFile != "") && sqlVersion == "" {
		return modelError("执行sql文件必须填写版本号")
	}
	if utf8.RuneCountInString(sqlFile) > 512 {
		return modelError("文件长度不能超过512")
	}
	if utf8.RuneCountInString(kittingFile) > 512 {
		return modelError("齐套文件路径不能超过512")
	}
	if utf8.RuneCountInString(sqlContent) > 2000 {
		return modelError("sql文本长度不能超过2000")
	}
	if utf8.RuneCountInString(sqlVersion) > 64 {
		return modelError("sql版本号长度限制最长64")
	}
	return nil
}

func deepURLDecode(input string) string {
	decoded := input
	for range 5 {
		next, err := url.QueryUnescape(decoded)
		if err != nil || next == decoded {
			break
		}
		decoded = next
	}
	return decoded
}

func buildSQLToolPostgresDSN(rawURL, username, password string) (string, error) {
	decoded := strings.TrimSpace(deepURLDecode(rawURL))
	if decoded == "" {
		return "", errors.New("连接串不能为空")
	}
	lower := strings.ToLower(decoded)
	for _, prop := range riskyJDBCProps {
		if strings.Contains(lower, prop) {
			return "", errors.New("connectionUrl contains risk properties")
		}
	}
	var pgURL string
	switch {
	case strings.HasPrefix(lower, "jdbc:postgresql://"):
		pgURL = "postgres://" + decoded[len("jdbc:postgresql://"):]
	case strings.HasPrefix(lower, "postgres://"), strings.HasPrefix(lower, "postgresql://"):
		pgURL = decoded
	default:
		return "", errors.New("数据库源不支持")
	}
	u, err := url.Parse(pgURL)
	if err != nil || u.Host == "" {
		return "", errors.New("数据库连接串格式无效")
	}
	if u.User == nil || username != "" {
		u.User = url.UserPassword(username, password)
	}
	q := u.Query()
	if cs := strings.TrimSpace(q.Get("currentSchema")); cs != "" {
		q.Del("currentSchema")
		if q.Get("search_path") == "" {
			q.Set("search_path", cs)
		}
	}
	if q.Get("sslmode") == "" {
		q.Set("sslmode", "disable")
	}
	if q.Get("connect_timeout") == "" {
		q.Set("connect_timeout", "10")
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (s service) planSQLToolStep(ctx context.Context, tx *sql.Tx, work runtimeWork, job, task, run document, step *modelResourceStep,
	finish func(string, string) (string, *deploymentStepCall, error),
	dispatch func(*pendingModelResource) (string, *deploymentStepCall, error)) (string, *deploymentStepCall, error) {

	fields, err := s.resolveStepFieldMap(ctx, tx, work, job, run, sqlToolStepType, map[string]string{
		"username":      step.Spec.string("username"),
		"password":      step.Spec.string("password"),
		"connectionUrl": step.Spec.string("connectionUrl"),
		"sqlFile":       step.Spec.string("sqlFile"),
		"kittingFile":   step.Spec.string("kittingFile"),
		"sqlVersion":    step.Spec.string("sqlVersion"),
	})
	if err != nil {
		return finish("fail", "解析 sqlTool 参数失败")
	}
	plainPassword, decErr := decryptDeploymentSecret(fields["password"], s.configWorkKey)
	if decErr != nil {
		return finish("fail", "解密 sqlTool 数据库口令失败: "+decErr.Error())
	}

	// Resolve replacement values without altering raw sqlContent beforehand.
	rawContent := step.Spec.string("sqlContent")
	sqlFile := strings.TrimSpace(fields["sqlFile"])
	if sqlFile == "" {
		sqlFile = strings.TrimSpace(fields["kittingFile"])
	}
	if rawContent == "" && sqlFile != "" {
		loaded, loadErr := s.loadSQLToolSource(ctx, tx, work.appID, sqlFile)
		if loadErr != nil {
			return finish("fail", "读取 SQL 文件失败: "+loadErr.Error())
		}
		rawContent = loaded
	}

	replaces := step.Spec.objects("replace")
	if len(replaces) > 0 {
		repExprs := map[string]string{}
		for i, r := range replaces {
			repExprs[fmt.Sprintf("v_%d", i)] = r.string("value")
		}
		resolvedReps, err := s.resolveStepFieldMap(ctx, tx, work, job, run, sqlToolStepType, repExprs)
		if err != nil {
			return finish("fail", "解析 sqlTool 替换变量失败")
		}
		for i, r := range replaces {
			k := r.string("key")
			if k != "" {
				rawContent = strings.ReplaceAll(rawContent, k, resolvedReps[fmt.Sprintf("v_%d", i)])
			}
		}
	}

	forceExec := false
	switch v := step.Spec["forceExecute"].(type) {
	case bool:
		forceExec = v
	case string:
		forceExec = strings.EqualFold(strings.TrimSpace(v), "true")
	}

	return dispatch(&pendingModelResource{
		Kind:   sqlToolStepType,
		Action: "execute",
		SQLTool: &sqlToolRequest{
			ConnectionURL: fields["connectionUrl"],
			Username:      fields["username"],
			Password:      plainPassword,
			SQLFile:       sqlFile,
			SQLContent:    rawContent,
			SQLVersion:    strings.TrimSpace(fields["sqlVersion"]),
			ForceExecute:  forceExec,
		},
	})
}

func (s service) loadSQLToolSource(ctx context.Context, tx *sql.Tx, app, sqlFile string) (string, error) {
	if strings.Contains(sqlFile, "..") || strings.ContainsRune(sqlFile, '\x00') {
		return "", errors.New("sqlFile 路径包含非法目录跳转")
	}
	// 1. S3/object-store reference (s3://bucket/key, legacy scheme, or size:md5:S3File:key)
	if strings.HasPrefix(sqlFile, "s3://") || strings.HasPrefix(sqlFile, httpx.LegacyStoreScheme) || strings.Contains(sqlFile, ":S3File:") {
		if !s.store.Configured() {
			return "", errors.New("对象存储未配置")
		}
		bucket, key := s.kittingBucket, ""
		if strings.Contains(sqlFile, ":S3File:") {
			_, after, _ := strings.Cut(sqlFile, ":S3File:")
			key = strings.TrimPrefix(after, "/")
		} else {
			trimmed := strings.TrimPrefix(strings.TrimPrefix(sqlFile, "s3://"), httpx.LegacyStoreScheme)
			b, k, ok := strings.Cut(trimmed, "/")
			if !ok || b == "" || k == "" {
				return "", errors.New("对象存储 SQL 路径格式无效")
			}
			bucket, key = b, k
		}
		data, err := s.store.GetLimited(ctx, bucket, key, 4<<20)
		if err != nil {
			return "", errors.New("从对象存储下载 SQL 文件失败")
		}
		return string(data), nil
	}
	// 2. Check registered attachment document in DB (appdeploy_attachment)
	if doc, err := findDocument(ctx, tx, attachmentFamily, sqlFile, "id", app, false); err == nil && doc != nil {
		if content := doc.string("content"); content != "" {
			return content, nil
		}
		if pathStr := doc.string("filePath"); pathStr != "" && s.kittingKitRoot != "" {
			clean := filepath.Clean(pathStr)
			root := filepath.Clean(s.kittingKitRoot)
			if strings.HasPrefix(clean, root+string(os.PathSeparator)) {
				if data, readErr := os.ReadFile(clean); readErr == nil && len(data) <= 4<<20 {
					return string(data), nil
				}
			}
		}
	}
	// 3. Local kit mount file (strictly confined under s.kittingKitRoot)
	if s.kittingKitRoot != "" {
		root := filepath.Clean(s.kittingKitRoot)
		candidate := filepath.Clean(filepath.Join(root, strings.TrimPrefix(sqlFile, "/")))
		if strings.HasPrefix(candidate, root+string(os.PathSeparator)) {
			data, err := os.ReadFile(candidate)
			if err != nil {
				return "", errors.New("本地 SQL 文件不可读")
			}
			if len(data) > 4<<20 {
				return "", errors.New("SQL 文件超过大小上限")
			}
			return string(data), nil
		}
	}
	return "", errors.New("未找到可读的 SQL 文件来源")
}

func executeSQLTool(ctx context.Context, req *sqlToolRequest) (string, error) {
	if req == nil {
		return "", errors.New("sqlTool 请求为空")
	}
	dsn, err := buildSQLToolPostgresDSN(req.ConnectionURL, req.Username, req.Password)
	if err != nil {
		return "", err
	}
	stmts := splitSQLStatements(req.SQLContent)
	if len(stmts) == 0 {
		return "", errors.New("SQL 脚本内容为空")
	}
	sum := sha256.Sum256([]byte(req.SQLContent))
	shasum := hex.EncodeToString(sum[:])

	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return "", errors.New("无法初始化目标数据库连接")
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(0)

	if err := db.PingContext(ctx); err != nil {
		return "", errors.New("无法连接目标数据库")
	}

	const ensureVersionTable = `CREATE TABLE IF NOT EXISTS hiops_sql_versions (
 sql_version text PRIMARY KEY,
 file_name text NOT NULL DEFAULT '',
 shasum text NOT NULL DEFAULT '',
 execute_type text NOT NULL DEFAULT '',
 execute_date text NOT NULL DEFAULT ''
)`
	if _, err := db.ExecContext(ctx, ensureVersionTable); err != nil {
		return "", errors.New("初始化 SQL 版本表失败: " + err.Error())
	}

	version := strings.TrimSpace(req.SQLVersion)
	existing := false
	if version != "" {
		var prevSHA string
		err := db.QueryRowContext(ctx, `SELECT shasum FROM hiops_sql_versions WHERE sql_version=$1`, version).Scan(&prevSHA)
		if err == nil {
			existing = true
			if !req.ForceExecute {
				if prevSHA == shasum {
					return fmt.Sprintf("SQL 版本 %s 已执行（摘要一致），跳过重复执行", version), nil
				}
				return "", fmt.Errorf("SQL 版本 %s 已存在但摘要不一致（需开启 forceExecute 才可强制重跑）", version)
			}
		} else if errors.Is(err, sql.ErrNoRows) && !req.ForceExecute {
			// Legacy 1.9.13.535 SqlCreator stores executed versions in table "sql_version".
			// If taking over an existing DB created by Java 535, honor its history to avoid re-running.
			var legacyTbl sql.NullString
			if regErr := db.QueryRowContext(ctx, `SELECT to_regclass('sql_version')::text`).Scan(&legacyTbl); regErr == nil && legacyTbl.Valid && legacyTbl.String != "" {
				var legacyFound int
				if qErr := db.QueryRowContext(ctx, `SELECT 1 FROM sql_version WHERE version=$1 LIMIT 1`, version).Scan(&legacyFound); qErr == nil && legacyFound == 1 {
					return fmt.Sprintf("SQL 版本 %s 已存在于历史 sql_version 表，跳过重复执行", version), nil
				}
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return "", errors.New("查询 SQL 版本历史失败")
		}
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", errors.New("开启目标库事务失败")
	}
	defer tx.Rollback()

	for i, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return "", fmt.Errorf("执行第 %d 条 SQL 失败: %v", i+1, err)
		}
	}

	if version != "" {
		now := time.Now().Format(timeFormat)
		execType := "normal"
		if req.ForceExecute && existing {
			execType = "force"
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO hiops_sql_versions(sql_version,file_name,shasum,execute_type,execute_date)
VALUES($1,$2,$3,$4,$5)
ON CONFLICT (sql_version) DO UPDATE SET file_name=excluded.file_name,shasum=excluded.shasum,execute_type=excluded.execute_type,execute_date=excluded.execute_date`,
			version, req.SQLFile, shasum, execType, now)
		if err != nil {
			return "", errors.New("写入 SQL 版本记录失败: " + err.Error())
		}
	}

	if err := tx.Commit(); err != nil {
		return "", errors.New("提交目标库事务失败: " + err.Error())
	}
	if version != "" {
		return fmt.Sprintf("sqlExecute 成功执行 %d 条语句（版本 %s，SHA256=%s）", len(stmts), version, shasum[:16]), nil
	}
	return fmt.Sprintf("sqlExecute 成功执行 %d 条语句", len(stmts)), nil
}

// splitSQLStatements splits a SQL script on top-level semicolons while respecting
// single-quoted strings, PostgreSQL dollar-quoted blocks, and -- / /* */ comments.
func splitSQLStatements(script string) []string {
	var out []string
	var cur strings.Builder
	inSingle := false
	inLineComment := false
	inBlockComment := false
	dollarTag := ""

	for i := 0; i < len(script); i++ {
		c := script[i]
		var next byte
		if i+1 < len(script) {
			next = script[i+1]
		}
		if inLineComment {
			if c == '\n' {
				inLineComment = false
				cur.WriteByte(c)
			}
			continue
		}
		if inBlockComment {
			if c == '*' && next == '/' {
				inBlockComment = false
				i++
			}
			continue
		}
		if dollarTag != "" {
			if strings.HasPrefix(script[i:], dollarTag) {
				cur.WriteString(dollarTag)
				i += len(dollarTag) - 1
				dollarTag = ""
				continue
			}
			cur.WriteByte(c)
			continue
		}
		if inSingle {
			cur.WriteByte(c)
			if c == '\'' {
				if next == '\'' {
					cur.WriteByte(next)
					i++
				} else {
					inSingle = false
				}
			}
			continue
		}
		if c == '-' && next == '-' {
			inLineComment = true
			i++
			continue
		}
		if c == '/' && next == '*' {
			inBlockComment = true
			i++
			continue
		}
		if c == '\'' {
			inSingle = true
			cur.WriteByte(c)
			continue
		}
		if c == '$' {
			if tag, ok := matchDollarTag(script[i:]); ok {
				dollarTag = tag
				cur.WriteString(tag)
				i += len(tag) - 1
				continue
			}
		}
		if c == ';' {
			if s := strings.TrimSpace(cur.String()); s != "" {
				out = append(out, s)
			}
			cur.Reset()
			continue
		}
		cur.WriteByte(c)
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		out = append(out, s)
	}
	return out
}

func matchDollarTag(s string) (string, bool) {
	if len(s) < 2 || s[0] != '$' {
		return "", false
	}
	for i := 1; i < len(s); i++ {
		c := s[i]
		if c == '$' {
			return s[:i+1], true
		}
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return "", false
		}
	}
	return "", false
}
