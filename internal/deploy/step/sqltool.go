package step

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hiops/internal/deploy/sqlstep"
	"hiops/internal/environment/dbconn"
	"hiops/internal/httpx"
	"hiops/internal/outbound"
	"hiops/internal/recordformat"
	"maps"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/lib/pq"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/modelfile"
	"hiops/internal/deploy/runconfig"
)

func ModelResourceBinding(env, app string) string {
	return contract.ModelResourcePrefix + contract.ResourceNetworkID(env, app)
}

func ModelResourceGraphBinding(job contract.Document, steps []contract.Document) string {
	return runconfig.DeploymentGraphBinding("model-resource-graph-v1", job, steps)
}

func ValidateModelResourceStep(kind string, point contract.Document) (contract.ModelResourceStep, error) {
	step := contract.ModelResourceStep{
		Kind:     kind,
		Disabled: point["disable"] == true,
		Spec:     maps.Clone(point),
	}
	if step.Disabled {
		return step, nil
	}
	if kind != contract.SQLToolStepType {
		return step, contract.ModelError(contract.RetiredStepTypeLabel + ": " + kind)
	}
	if err := validateSQLToolStep(point); err != nil {
		return step, err
	}
	return step, nil
}

func (s Service) AdmitModelResourcePlans(ctx context.Context, tx *sql.Tx, app, actor, action string, plans []*contract.DeploymentJob) (string, error) {
	if s.ParameterApp != app || s.ParameterEnvironment == "" {
		return "", contract.ModelError("本环境尚未启用数据库脚本步骤")
	}
	allowed, err := runconfig.New(s.Service).CanDeployStack(ctx, tx, actor, action, false)
	if err != nil {
		return "", err
	}
	if !allowed {
		return "", contract.ModelError("当前账号缺少本环境数据库脚本步骤权限")
	}
	binding := ModelResourceBinding(s.ParameterEnvironment, app)
	for _, p := range plans {
		for _, st := range p.Steps {
			if st.Point.String("stepType") != contract.SQLToolStepType || st.Point["disable"] == true {
				continue
			}
			if ref := st.Point.String("connectionRef"); ref != "" {
				var found bool
				if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM env_database_connections WHERE env_id=$1 AND name=$2)", s.ParameterEnvironment, ref).Scan(&found); err != nil {
					return "", err
				}
				if !found {
					return "", contract.ModelError("本环境未登记所选数据库连接")
				}
			}
		}
		p.ResourceBinding = binding
	}
	return binding, nil
}

func (s Service) ModelResourceBindingsAvailable(app string, work runconfig.RuntimeWork) bool {
	if work.ResourceBinding == "" {
		return true
	}
	return work.ResourceBinding == ModelResourceBinding(s.ParameterEnvironment, app)
}

func (s Service) resolveStepFieldMap(ctx context.Context, tx *sql.Tx, work runconfig.RuntimeWork, job, run contract.Document, stepType string, fields map[string]string) (map[string]string, error) {
	exprs := make([]string, 0, len(fields))
	for _, v := range fields {
		exprs = append(exprs, modelfile.ModelFileContextField(v, work.Actor, work.AppID))
	}
	values, err := runconfig.New(s.Service).LoadDeploymentFields(ctx, tx, work.AppID, job, run, work.Inputs, exprs)
	if err != nil {
		return nil, err
	}
	fnDoc := contract.Document{}
	for k, v := range fields {
		resolved, err := values.Text(modelfile.ModelFileContextField(v, work.Actor, work.AppID), 64<<10)
		if err != nil {
			return nil, err
		}
		fnDoc[k] = resolved
	}
	scope := runconfig.DeploymentFunctionScope{Environment: s.ParameterEnvironment, App: work.AppID, Actor: work.Actor, StepType: stepType}
	fnOut, err := runconfig.ResolveDeploymentFunctions(ctx, fnDoc, scope, runconfig.New(s.Service).DeploymentFunctionResolver(tx))
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(fields))
	for k := range fields {
		out[k] = fnOut.String(k)
	}
	return out, nil
}

func (s Service) AdvanceModelResource(ctx context.Context, tx *sql.Tx, job, task, run contract.Document, now time.Time) (string, *contract.DeploymentStepCall, error) {
	app, id := job.String("appId"), task.String("taskId")
	work, found, err := runconfig.New(s.Service).ReadRuntimeWork(ctx, tx, job.String("jobId"), app)
	if err != nil {
		return "", nil, err
	}
	if !found || work.Actor != job.String("createBy") || work.ResourceBinding != ModelResourceBinding(s.ParameterEnvironment, app) ||
		work.ResourceGraph != ModelResourceGraphBinding(job, job.Objects("taskList")) {
		return "", nil, nil
	}
	step, ok := work.ResourceSteps[id]
	if !ok {
		return "", nil, nil
	}
	finish := func(state, message string) (string, *contract.DeploymentStepCall, error) {
		step.Result, step.Message = state, message
		work.ResourceSteps[id] = step
		if err := runconfig.New(s.Service).UpdateRuntimeWorkInputs(ctx, tx, work, work.Inputs); err != nil {
			return "", nil, err
		}
		st, err := runconfig.FinishControlStep(ctx, tx, app, id, task, state, message, step.Kind, now)
		return st, nil, err
	}
	if step.Disabled {
		return finish("success", "步骤已禁用，跳过")
	}
	if step.Result != "" {
		return step.Result, nil, nil
	}
	if work.PendingTask.Valid {
		if work.PendingTask.String != id {
			return "running", nil, nil
		}
		if task.String("configPhase") == "sending" {
			return finish("fail", "上次数据库脚本请求在发包中中断，结果待人工核对，不重复下发")
		}
		return "running", nil, nil
	}
	allowed, err := runconfig.New(s.Service).CanDeployStack(ctx, tx, work.Actor, work.Action, true)
	if err != nil {
		return "", nil, err
	}
	if !allowed {
		return finish("fail", "原账号的部署权限已撤销")
	}
	dispatch := func(req *contract.PendingModelResource) (string, *contract.DeploymentStepCall, error) {
		work.ResourceSteps[id] = step
		if err := runconfig.New(s.Service).UpdateRuntimeWorkInputs(ctx, tx, work, work.Inputs); err != nil {
			return "", nil, err
		}
		call := &contract.DeploymentStepCall{
			App: app, Job: work.JobID, Task: id, Actor: work.Actor, Binding: work.Binding,
			ModelResource: req,
		}
		if err := runconfig.New(s.Service).PrepareDeploymentAttempt(ctx, tx, work, call, req, task, now); err != nil {
			return "", nil, err
		}
		task["status"] = "running"
		if err := contract.SaveDocument(ctx, tx, contract.TaskFamily, id, task); err != nil {
			return "", nil, err
		}
		return "running", call, nil
	}
	if step.Kind == contract.SQLToolStepType {
		return s.planSQLToolStep(ctx, tx, work, job, task, run, &step, finish, dispatch)
	}
	return finish("fail", contract.RetiredStepTypeLabel)
}

func (s Service) SendModelResourceStep(ctx context.Context, call contract.DeploymentStepCall) error {
	req := call.ModelResource
	if req == nil {
		return nil
	}
	permitted, err := s.permitModelSendAPIWrite(ctx, call)
	if err != nil || !permitted {
		return err
	}
	netCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	outcomeState, outcomeMsg := "fail", contract.RetiredStepTypeLabel
	if req.Kind == contract.SQLToolStepType {
		var msg string
		var err error
		if input := req.SQLTool; input != nil && input.ConnectionRef != "" {
			msg, err = s.executeSavedSQL(netCtx, input)
		} else {
			msg, err = executeSQLTool(netCtx, req.SQLTool)
		}
		if err != nil {
			outcomeState, outcomeMsg = "fail", err.Error()
		} else {
			outcomeState, outcomeMsg = "success", msg
		}
	}
	saveCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()
	return runconfig.New(s.Service).FinishModelResourceCall(saveCtx, call, outcomeState, outcomeMsg)
}

func (s Service) executeSavedSQL(ctx context.Context, in *contract.SQLToolRequest) (string, error) {
	c, err := dbconn.Lookup(ctx, s.DB, s.CredentialKey, s.ParameterEnvironment, "", in.ConnectionRef)
	if err != nil {
		return "", dbconn.ErrUnavailable
	}
	db, err := c.Open(ctx)
	if err != nil {
		return "", err
	}
	defer db.Close()
	msg, _, err := applyDatabaseScript(ctx, db, in.SQLFile, in.SQLContent, DatabaseScript{
		SQLVersion: in.SQLVersion, ForceExecute: in.ForceExecute,
		LockTimeoutSeconds: in.LockTimeoutSeconds, StatementTimeoutSeconds: in.StatementTimeoutSeconds,
	})
	return msg, err
}

func validateSQLToolStep(point contract.Document) error {
	if named, err := contract.ValidateSQLReference(point); err != nil {
		return err
	} else if !named {
		for _, k := range []string{"username", "password", "connectionUrl"} {
			if strings.TrimSpace(point.String(k)) == "" {
				return contract.ModelError("sqlTool 步骤缺少必填字段 " + k)
			}
		}
	}
	sqlFile := strings.TrimSpace(point.String("sqlFile"))
	sqlContent := strings.TrimSpace(point.String("sqlContent"))
	sqlVersion := strings.TrimSpace(point.String("sqlVersion"))
	kittingFile := strings.TrimSpace(point.String("kittingFile"))

	if (sqlFile == "" && kittingFile == "" && sqlContent == "") || ((sqlFile != "" || kittingFile != "") && sqlContent != "") {
		return contract.ModelError("sql文件或sql文本为二选一关系")
	}
	if sqlContent != "" && sqlVersion != "" {
		return contract.ModelError("执行sql文本时不进行版本管理")
	}
	if (sqlFile != "" || kittingFile != "") && sqlVersion == "" {
		return contract.ModelError("执行sql文件必须填写版本号")
	}
	if utf8.RuneCountInString(sqlFile) > 512 {
		return contract.ModelError("文件长度不能超过512")
	}
	if utf8.RuneCountInString(kittingFile) > 512 {
		return contract.ModelError("齐套文件路径不能超过512")
	}
	if utf8.RuneCountInString(sqlContent) > 2000 {
		return contract.ModelError("sql文本长度不能超过2000")
	}
	if utf8.RuneCountInString(sqlVersion) > 64 {
		return contract.ModelError("sql版本号长度限制最长64")
	}
	return nil
}

func buildSQLToolPostgresDSN(rawURL, username, password, caFile string) (string, error) {
	dsn, _, err := sqlstep.TargetDSN(rawURL, username, password, caFile)
	return dsn, err
}

func parseStepDurationSeconds(v any) int {
	switch t := v.(type) {
	case int:
		return t
	case int64:
		return int(t)
	case float64:
		return int(t)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(t))
		return n
	default:
		return 0
	}
}

func (s Service) planSQLToolStep(ctx context.Context, tx *sql.Tx, work runconfig.RuntimeWork, job, task, run contract.Document, step *contract.ModelResourceStep,
	finish func(string, string) (string, *contract.DeploymentStepCall, error),
	dispatch func(*contract.PendingModelResource) (string, *contract.DeploymentStepCall, error)) (string, *contract.DeploymentStepCall, error) {

	fields, err := s.resolveStepFieldMap(ctx, tx, work, job, run, contract.SQLToolStepType, map[string]string{
		"username":      step.Spec.String("username"),
		"password":      step.Spec.String("password"),
		"connectionUrl": step.Spec.String("connectionUrl"),
		"sqlFile":       step.Spec.String("sqlFile"),
		"kittingFile":   step.Spec.String("kittingFile"),
		"sqlVersion":    step.Spec.String("sqlVersion"),
	})
	if err != nil {
		return finish("fail", "解析 sqlTool 参数失败")
	}
	plainPassword, decErr := contract.DecryptDeploymentSecret(fields["password"], s.ConfigWorkKey)
	if decErr != nil {
		return finish("fail", "解密 sqlTool 数据库口令失败: "+decErr.Error())
	}

	// Resolve replacement values without altering raw sqlContent beforehand.
	rawContent := step.Spec.String("sqlContent")
	sqlFile := strings.TrimSpace(fields["sqlFile"])
	if sqlFile == "" {
		sqlFile = strings.TrimSpace(fields["kittingFile"])
	}
	if rawContent == "" && sqlFile != "" {
		loaded, loadErr := s.loadSQLToolSource(ctx, tx, work.AppID, sqlFile)
		if loadErr != nil {
			return finish("fail", "读取 SQL 文件失败: "+loadErr.Error())
		}
		rawContent = loaded
	}

	replaces := step.Spec.Objects("replace")
	if len(replaces) > 0 {
		repExprs := map[string]string{}
		for i, r := range replaces {
			repExprs[fmt.Sprintf("v_%d", i)] = r.String("value")
		}
		resolvedReps, err := s.resolveStepFieldMap(ctx, tx, work, job, run, contract.SQLToolStepType, repExprs)
		if err != nil {
			return finish("fail", "解析 sqlTool 替换变量失败")
		}
		for i, r := range replaces {
			k := r.String("key")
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

	caFile := strings.TrimSpace(step.Spec.String("sslRootCert"))
	if caFile == "" {
		caFile = strings.TrimSpace(step.Spec.String("caFile"))
	}
	lockTimeoutSec := parseStepDurationSeconds(step.Spec["lockTimeoutSeconds"])
	stmtTimeoutSec := parseStepDurationSeconds(step.Spec["statementTimeoutSeconds"])

	return dispatch(&contract.PendingModelResource{
		Kind:   contract.SQLToolStepType,
		Action: "execute",
		SQLTool: &contract.SQLToolRequest{
			ConnectionRef:           step.Spec.String("connectionRef"),
			ConnectionURL:           fields["connectionUrl"],
			Username:                fields["username"],
			Password:                plainPassword,
			CAFile:                  caFile,
			SQLFile:                 sqlFile,
			SQLContent:              rawContent,
			SQLVersion:              strings.TrimSpace(fields["sqlVersion"]),
			ForceExecute:            forceExec,
			LockTimeoutSeconds:      lockTimeoutSec,
			StatementTimeoutSeconds: stmtTimeoutSec,
		},
	})
}

func (s Service) loadSQLToolSource(ctx context.Context, tx contract.AttachmentQueryer, app, sqlFile string) (string, error) {
	if sqlstep.HasParentPathSegment(sqlFile) {
		return "", errors.New("sqlFile 路径包含非法目录跳转")
	}
	// 1. S3/object-store reference (s3://bucket/key, legacy scheme, or size:md5:S3File:key)
	if strings.HasPrefix(sqlFile, "s3://") || (strings.HasPrefix(sqlFile, httpx.LegacyStoreScheme) || strings.HasPrefix(sqlFile, recordformat.V1().Reference.Object)) || strings.Contains(sqlFile, ":S3File:") {
		if !s.Store.Configured() {
			return "", errors.New("对象存储未配置")
		}
		bucket, key := s.KittingBucket, ""
		if strings.Contains(sqlFile, ":S3File:") {
			_, after, _ := strings.Cut(sqlFile, ":S3File:")
			key = strings.TrimPrefix(after, "/")
		} else {
			trimmed := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(sqlFile, "s3://"), httpx.LegacyStoreScheme), recordformat.V1().Reference.Object)
			b, k, ok := strings.Cut(trimmed, "/")
			if !ok || b == "" || k == "" {
				return "", errors.New("对象存储 SQL 路径格式无效")
			}
			bucket, key = b, k
		}
		data, err := s.Store.GetLimited(ctx, bucket, key, 4<<20)
		if err != nil {
			return "", errors.New("从对象存储下载 SQL 文件失败")
		}
		return string(data), nil
	}
	// 2. Check registered template attachment in unified software_artifacts.
	if _, data, pathStr, err := contract.FindTemplateAttachment(ctx, tx, sqlFile, app); err == nil {
		if len(data) > 0 {
			return string(data), nil
		}
		if pathStr != "" && s.KittingKitRoot != "" {
			if rel, relErr := filepath.Rel(filepath.Clean(s.KittingKitRoot), filepath.Clean(pathStr)); relErr == nil && !strings.HasPrefix(rel, "..") {
				if rawData, readErr := sqlstep.ReadKitFile(s.KittingKitRoot, rel, 4<<20); readErr == nil {
					return string(rawData), nil
				}
			}
		}
	}
	// 3. Local kit mount file (strictly confined under s.kittingKitRoot via os.OpenRoot)
	if s.KittingKitRoot != "" {
		data, err := sqlstep.ReadKitFile(s.KittingKitRoot, sqlFile, 4<<20)
		if err != nil {
			return "", err
		}
		return string(data), nil
	}
	return "", errors.New("未找到可读的 SQL 文件来源")
}

type sqlToolOutboundDialer struct {
	ctx context.Context
}

func (d sqlToolOutboundDialer) Dial(network, address string) (net.Conn, error) {
	return d.DialContext(d.ctx, network, address)
}

func (d sqlToolOutboundDialer) DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	ctx := d.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	return d.DialContext(ctx, network, address)
}

func (d sqlToolOutboundDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if ctx == nil {
		ctx = d.ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	dialFn := outbound.DialContext(nil, outbound.Purpose{
		Name: "deploy-sqltool",
	}, 15*time.Second)
	return dialFn(ctx, network, address)
}

func executeSQLTool(ctx context.Context, req *contract.SQLToolRequest) (string, error) {
	if req == nil {
		return "", errors.New("sqlTool 请求为空")
	}
	dsn, err := buildSQLToolPostgresDSN(req.ConnectionURL, req.Username, req.Password, req.CAFile)
	if err != nil {
		return "", err
	}
	stmts := splitSQLStatements(req.SQLContent)
	if len(stmts) == 0 {
		return "", errors.New("SQL 脚本内容为空")
	}

	connector, err := pq.NewConnector(dsn)
	if err != nil {
		return "", errors.New("无法初始化目标数据库连接")
	}
	connector.Dialer(sqlToolOutboundDialer{ctx: ctx})
	db := sql.OpenDB(connector)
	defer db.Close()
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(0)

	if err := db.PingContext(ctx); err != nil {
		if errors.Is(err, outbound.ErrDenied) {
			return "", fmt.Errorf("目标数据库连接被出站安全策略拒绝: %w", err)
		}
		return "", errors.New("无法连接目标数据库")
	}

	version := strings.TrimSpace(req.SQLVersion)
	outcome, shasum, err := sqlstep.Apply(ctx, db, sqlstep.Step{
		Version:          version,
		File:             req.SQLFile,
		Script:           req.SQLContent,
		Statements:       stmts,
		Force:            req.ForceExecute,
		LockTimeout:      time.Duration(req.LockTimeoutSeconds) * time.Second,
		StatementTimeout: time.Duration(req.StatementTimeoutSeconds) * time.Second,
	})
	if err != nil {
		return "", err
	}
	if outcome == sqlstep.AlreadyApplied {
		return fmt.Sprintf("SQL 版本 %s 已执行（摘要一致），跳过重复执行", version), nil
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
