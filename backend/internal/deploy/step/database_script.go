package step

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/deploy/sqlstep"
	"hiops/internal/environment/dbconn"
	"hiops/internal/httpx"
)

// Service runs database steps with the SQL files of one environment. DB is the
// pool of the environment, KitRoot the kit directory of the server.
type Service struct {
	DB      *sql.DB
	KitRoot string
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
	return c
}

// ExecuteDatabaseScript runs the text or file of c on db, a connection opened
// for this dispatch. skipped means the version was already applied.
func (s Service) ExecuteDatabaseScript(ctx context.Context, db *sql.DB, c DatabaseScript) (message string, skipped bool, err error) {
	file, script := cmp.Or(c.SQLFile, c.KittingFile), c.SQLContent
	if file != "" {
		if script, err = s.readSQLFile(ctx, file); err != nil {
			return "", false, err
		}
	}
	return ExecuteSQL(ctx, db, file, script, c)
}

// ExecuteSQL runs SQL that was read and checked by the caller, such as a file
// of a product version, with the replacements and version record of c.
func ExecuteSQL(ctx context.Context, db *sql.DB, file, script string, c DatabaseScript) (string, bool, error) {
	for _, r := range c.Replace {
		script = strings.ReplaceAll(script, r.Key, r.Value)
	}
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
