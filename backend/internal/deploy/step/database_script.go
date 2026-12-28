package step

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/sqlstep"
	"hiops/internal/environment/dbconn"
	"hiops/internal/httpx"
)

type Service struct {
	contract.Service
}

func New(base contract.Service) Service {
	return Service{Service: base}
}

// DatabaseScript is the public config of a name-based template step. Explicit
// fields keep credentials, URI overrides and delivery-only data out of templates.
type DatabaseScript struct {
	ConnectionRef string `json:"connectionRef" required:"true"`
	SQLContent    string `json:"sqlContent" choice:"source"`
	SQLFile       string `json:"sqlFile" choice:"source"`
	KittingFile   string `json:"kittingFile" choice:"source"`
	SQLVersion    string `json:"sqlVersion" requiredFor:"sqlFile,kittingFile"`
	ForceExecute  bool   `json:"forceExecute"`
	Replace       []struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	} `json:"replace" field:"replacements"`
	LockTimeoutSeconds      int `json:"lockTimeoutSeconds"`
	StatementTimeoutSeconds int `json:"statementTimeoutSeconds"`
}

func ParseDatabaseScript(raw json.RawMessage, path, label string, fields *httpx.FieldErrors) DatabaseScript {
	var c DatabaseScript
	add := func(field, msg string) { fields.Add(path+"."+field, label+" "+msg) }
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		add("connectionRef", "请按名称选择已登记的数据库连接，步骤不能指定地址、账号、密码或其他连接参数")
		return DatabaseScript{}
	}
	if !dbconn.ValidName(c.ConnectionRef) {
		add("connectionRef", "请选择本环境已登记的数据库连接")
	}
	c.CheckSource(add)
	return c
}

// CheckSource validates a script independently of the deployment environment.
func (c DatabaseScript) CheckSource(add func(string, string)) {
	sources := 0
	for _, v := range []string{c.SQLContent, c.SQLFile, c.KittingFile} {
		if strings.TrimSpace(v) != "" {
			sources++
		}
	}
	if sources != 1 {
		add("sqlContent", "请选择一种 SQL 来源并填写内容或文件")
	}
	if strings.TrimSpace(c.SQLContent) != "" {
		if utf8.RuneCountInString(c.SQLContent) > 2000 {
			add("sqlContent", "SQL 文本不能超过 2000 字")
		}
		if c.SQLVersion != "" {
			add("sqlVersion", "直接编写的 SQL 不记录版本")
		}
		if c.ForceExecute {
			add("forceExecute", "直接编写的 SQL 每次都执行，不能设置强制重跑")
		}
	} else if strings.TrimSpace(c.SQLVersion) == "" || utf8.RuneCountInString(c.SQLVersion) > 64 {
		add("sqlVersion", "文件需要 1 至 64 字的 SQL 版本号")
	}
	for _, field := range []string{"sqlFile", "kittingFile"} {
		file := c.SQLFile
		if field == "kittingFile" {
			file = c.KittingFile
		}
		if sqlstep.HasParentPathSegment(file) || utf8.RuneCountInString(file) > 512 || strings.TrimSpace(file) != file {
			add(field, "请检查 SQL 文件路径")
		}
	}
	if c.LockTimeoutSeconds < 0 || c.LockTimeoutSeconds > 86400 {
		add("lockTimeoutSeconds", "锁超时时间须在 0 到 86400 秒之间")
	}
	if c.StatementTimeoutSeconds < 0 || c.StatementTimeoutSeconds > 86400 {
		add("statementTimeoutSeconds", "超时时间须在 0 到 86400 秒之间")
	}
	seen := map[string]bool{}
	for i, r := range c.Replace {
		if strings.TrimSpace(r.Key) == "" || seen[r.Key] {
			add(fmt.Sprintf("replace[%d].key", i), "替换键不能为空或重复")
		}
		if strings.TrimSpace(r.Value) == "" {
			add(fmt.Sprintf("replace[%d].value", i), "替换值不能为空")
		}
		seen[r.Key] = true
	}
}

// ExecuteDatabaseScript uses the SQL kit reader and the SQL
// version transaction. The connection is resolved after admission, at dispatch.
func (s Service) ExecuteDatabaseScript(ctx context.Context, db *sql.DB, c DatabaseScript) (message string, skipped bool, err error) {
	file := c.SQLFile
	if file == "" {
		file = c.KittingFile
	}
	script := c.SQLContent
	if file != "" {
		data, err := s.loadSQLToolSource(ctx, file)
		if err != nil {
			return "", false, errors.New("无法读取本环境的 SQL 文件，请核对来源、文件和权限")
		}
		script = data
	}
	for _, r := range c.Replace {
		script = strings.ReplaceAll(script, r.Key, r.Value)
	}
	return applyDatabaseScript(ctx, db, file, script, c)
}

// ExecuteDatabaseScriptText executes pre-verified SQL content (such as an
// immutable product-version SQL file) using the same replacement and versioned
// transaction rules as ExecuteDatabaseScript.
func (s Service) ExecuteDatabaseScriptText(ctx context.Context, db *sql.DB, file, script string, c DatabaseScript) (message string, skipped bool, err error) {
	for _, r := range c.Replace {
		script = strings.ReplaceAll(script, r.Key, r.Value)
	}
	return applyDatabaseScript(ctx, db, file, script, c)
}

func applyDatabaseScript(ctx context.Context, db *sql.DB, file, script string, c DatabaseScript) (string, bool, error) {
	stmts := splitSQLStatements(script)
	if len(stmts) == 0 {
		return "", false, errors.New("SQL 脚本内容为空")
	}
	outcome, _, err := sqlstep.Apply(ctx, db, sqlstep.Step{
		File: file, Version: strings.TrimSpace(c.SQLVersion), Script: script, Statements: stmts, Force: c.ForceExecute,
		LockTimeout: time.Duration(c.LockTimeoutSeconds) * time.Second, StatementTimeout: time.Duration(c.StatementTimeoutSeconds) * time.Second,
	})
	if err != nil {
		for _, known := range []error{sqlstep.ErrTransactionControl, sqlstep.ErrDigestChanged, sqlstep.ErrLockTimeout, sqlstep.ErrStatementTimeout} {
			if errors.Is(err, known) {
				return "", false, known
			}
		}
		// lib/pq errors can include server addresses, SQL fragments and role names.
		var index int
		if _, scanErr := fmt.Sscanf(err.Error(), "执行第 %d 条 SQL 失败", &index); scanErr == nil && index > 0 {
			return "", false, fmt.Errorf("第 %d 条 SQL 执行失败，已回滚", index)
		}
		return "", false, errors.New("数据库连接或 SQL 执行失败，请核对登记、网络和脚本")
	}
	if outcome == sqlstep.AlreadyApplied {
		return "SQL 版本与摘要一致，跳过重复执行", true, nil
	}
	return fmt.Sprintf("数据库脚本执行成功，共 %d 条语句", len(stmts)), false, nil
}
