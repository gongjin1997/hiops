// Package sqlstep implements the hardened PostgreSQL database script execution
// step (方案 5.6):
//
//   - Defaults sslmode to verify-full when omitted; weaker explicit sslmodes
//     (verify-ca/require/disable) are preserved with warnings for template validation.
//   - Runs version check, SQL execution, and version recording inside a single
//     transaction serialized by pg_advisory_xact_lock with explicit lock_timeout
//     and statement_timeout so concurrent runs execute a version strictly once
//     and locked tables fail in bounded time.
//   - Reads local SQL files exclusively through os.Root so symlinks cannot escape
//     the mounted kit directory.
package sqlstep

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/lib/pq"
)

// DefaultVersionTable records executed SQL versions in the target database.
const DefaultVersionTable = "hiops_sql_versions"

var (
	ErrDigestChanged      = errors.New("该版本已执行过，但脚本摘要不同；确认后用“强制执行”重跑")
	ErrLockTimeout        = errors.New("目标库对象被锁住，在设定时间内没有等到")
	ErrStatementTimeout   = errors.New("脚本执行超过设定时间，已取消并回滚")
	ErrTransactionControl = errors.New("SQL 脚本不允许包含事务控制语句（BEGIN/COMMIT/ROLLBACK/SAVEPOINT 等），执行器已自动在单事务内执行")
)

var (
	riskyJDBCProps = []string{"allowloadlocalinfile", "allowurlinlocalinfile", "socketfactory"}
	identifier     = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
)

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

// TargetDSN parses a jdbc:postgresql:// or postgres:// data source and returns
// a lib/pq DSN together with any TLS security warnings for template checks.
func TargetDSN(raw, username, password, caFile string) (string, []string, error) {
	decoded := strings.TrimSpace(deepURLDecode(raw))
	if decoded == "" {
		return "", nil, errors.New("连接串不能为空")
	}
	lower := strings.ToLower(decoded)
	for _, prop := range riskyJDBCProps {
		if strings.Contains(lower, prop) {
			return "", nil, errors.New("connectionUrl contains risk properties")
		}
	}
	var pgURL string
	switch {
	case strings.HasPrefix(lower, "jdbc:postgresql://"):
		pgURL = "postgres://" + decoded[len("jdbc:postgresql://"):]
	case strings.HasPrefix(lower, "postgres://"), strings.HasPrefix(lower, "postgresql://"):
		pgURL = decoded
	default:
		return "", nil, errors.New("只支持 PostgreSQL 协议的数据源")
	}
	u, err := url.Parse(pgURL)
	if err != nil || u.Host == "" {
		return "", nil, errors.New("数据库连接串格式无效")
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
	var warnings []string
	switch mode := strings.ToLower(strings.TrimSpace(q.Get("sslmode"))); mode {
	case "":
		q.Set("sslmode", "verify-full")
	case "verify-full":
	case "verify-ca":
		warnings = append(warnings, "sslmode=verify-ca 只校验证书签发机构，不校验主机名")
	case "require":
		warnings = append(warnings, "sslmode=require 加密但不校验证书，可能连到冒充的数据库")
	case "disable":
		warnings = append(warnings, "sslmode=disable 不加密：账号、密码和数据都以明文传输")
	default:
		return "", nil, fmt.Errorf("不支持的 sslmode：%s", mode)
	}
	if caFile != "" && q.Get("sslrootcert") == "" {
		q.Set("sslrootcert", caFile)
	}
	if q.Get("connect_timeout") == "" {
		q.Set("connect_timeout", "10")
	}
	u.RawQuery = q.Encode()
	return u.String(), warnings, nil
}

// HasParentPathSegment reports whether any slash-delimited path segment equals "..".
func HasParentPathSegment(p string) bool {
	if strings.ContainsRune(p, '\x00') {
		return true
	}
	norm := strings.ReplaceAll(p, "\\", "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

// ReadKitFile reads a regular file confined strictly inside kitRoot via os.Root,
// blocking path traversal and symlinks escaping the kit mount.
func ReadKitFile(kitRoot, relPath string, maxBytes int64) ([]byte, error) {
	if strings.TrimSpace(kitRoot) == "" {
		return nil, errors.New("齐套挂载目录未配置")
	}
	if HasParentPathSegment(relPath) {
		return nil, errors.New("SQL 文件路径包含非法目录跳转")
	}
	rel := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(relPath)), "/")
	if rel == "" {
		return nil, errors.New("SQL 文件路径为空")
	}
	root, err := os.OpenRoot(kitRoot)
	if err != nil {
		return nil, fmt.Errorf("无法打开齐套挂载目录：%w", err)
	}
	defer root.Close()
	f, err := root.Open(filepath.FromSlash(rel))
	if err != nil {
		return nil, fmt.Errorf("本地 SQL 文件不可读或越界：%w", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("SQL 文件不是普通文件")
	}
	if maxBytes <= 0 {
		maxBytes = 4 << 20
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("SQL 文件超过大小上限")
	}
	return data, nil
}

// Step configures one execution against a target PostgreSQL database.
type Step struct {
	Version    string
	File       string
	Script     string
	Statements []string // optional pre-split statements; falls back to []string{Script}
	Force      bool

	VersionTable   string
	PendingRenames []string
	// LegacyReadTable is an optional read-only compatibility table checked inside
	// the same advisory-locked transaction until P4-14 removes hardcoded legacy names.
	LegacyReadTable string

	WaitTimeout      time.Duration // waiting for another step on the same version table; default 1 minute
	LockTimeout      time.Duration // DDL/DML waiting for a table lock; default 5 seconds
	StatementTimeout time.Duration // statement execution limit; default 10 minutes
}

// Outcome describes what Apply did.
type Outcome int

const (
	Applied Outcome = iota + 1
	AlreadyApplied
)

// Apply executes s inside one advisory-locked transaction with bounded lock and
// statement timeouts.
func Apply(ctx context.Context, db *sql.DB, s Step) (Outcome, string, error) {
	table := strings.TrimSpace(s.VersionTable)
	if table == "" {
		table = DefaultVersionTable
	}
	toValidate := append([]string{table}, s.PendingRenames...)
	if s.LegacyReadTable != "" {
		toValidate = append(toValidate, s.LegacyReadTable)
	}
	for _, name := range toValidate {
		if !identifier.MatchString(name) {
			return 0, "", fmt.Errorf("表名 %q 只能用小写字母、数字和下划线", name)
		}
	}
	stmts := s.Statements
	if len(stmts) == 0 && strings.TrimSpace(s.Script) != "" {
		stmts = []string{s.Script}
	}
	if len(stmts) == 0 {
		return 0, "", errors.New("SQL 脚本内容为空")
	}
	if err := RejectTransactionControlStatements(stmts); err != nil {
		return 0, "", err
	}

	sum := sha256.Sum256([]byte(s.Script))
	digest := hex.EncodeToString(sum[:])

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, "", fmt.Errorf("开启目标库事务失败：%w", err)
	}
	defer tx.Rollback()

	if err := setLocal(ctx, tx, "lock_timeout", orDuration(s.WaitTimeout, time.Minute)); err != nil {
		return 0, "", err
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('sqlstep:' || current_schema() || '.' || $1, 0))`, table); err != nil {
		return 0, "", classify(err)
	}
	if err := setLocal(ctx, tx, "lock_timeout", orDuration(s.LockTimeout, 5*time.Second)); err != nil {
		return 0, "", err
	}
	if err := setLocal(ctx, tx, "statement_timeout", orDuration(s.StatementTimeout, 10*time.Minute)); err != nil {
		return 0, "", err
	}
	if err := renamePending(ctx, tx, table, s.PendingRenames); err != nil {
		return 0, "", classify(err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+table+` (
 sql_version text PRIMARY KEY,
 file_name text NOT NULL DEFAULT '',
 shasum text NOT NULL DEFAULT '',
 execute_type text NOT NULL DEFAULT '',
 execute_date text NOT NULL DEFAULT '')`); err != nil {
		return 0, "", fmt.Errorf("初始化 SQL 版本表失败：%w", classify(err))
	}

	version := strings.TrimSpace(s.Version)
	found := false
	if version != "" {
		var recorded string
		err = tx.QueryRowContext(ctx, `SELECT shasum FROM `+table+` WHERE sql_version=$1`, version).Scan(&recorded)
		if err == nil {
			found = true
			if !s.Force {
				if recorded == digest {
					return AlreadyApplied, digest, classify(tx.Commit())
				}
				return 0, digest, ErrDigestChanged
			}
		} else if errors.Is(err, sql.ErrNoRows) {
			if !s.Force && s.LegacyReadTable != "" {
				var legacyExists bool
				if regErr := tx.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, s.LegacyReadTable).Scan(&legacyExists); regErr == nil && legacyExists {
					var legacyFound int
					if qErr := tx.QueryRowContext(ctx, `SELECT 1 FROM `+s.LegacyReadTable+` WHERE version=$1 LIMIT 1`, version).Scan(&legacyFound); qErr == nil && legacyFound == 1 {
						return AlreadyApplied, digest, classify(tx.Commit())
					}
				}
			}
		} else {
			return 0, "", classify(err)
		}
	}

	for i, stmt := range stmts {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return 0, "", fmt.Errorf("执行第 %d 条 SQL 失败：%w", i+1, classify(err))
		}
	}

	if version != "" {
		kind := "normal"
		if found {
			kind = "force"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+table+` (sql_version, file_name, shasum, execute_type, execute_date)
 VALUES ($1, $2, $3, $4, to_char(now(), 'YYYY-MM-DD HH24:MI:SS'))
 ON CONFLICT (sql_version) DO UPDATE SET file_name=excluded.file_name, shasum=excluded.shasum,
  execute_type=excluded.execute_type, execute_date=excluded.execute_date`, version, s.File, digest, kind); err != nil {
			return 0, "", fmt.Errorf("写入 SQL 版本记录失败：%w", classify(err))
		}
	}

	if err := tx.Commit(); err != nil {
		return 0, "", classify(err)
	}
	return Applied, digest, nil
}

func renamePending(ctx context.Context, tx *sql.Tx, table string, pending []string) error {
	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil || exists {
		return err
	}
	for _, old := range pending {
		if err := tx.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, old).Scan(&exists); err != nil {
			return err
		}
		if exists {
			_, err := tx.ExecContext(ctx, `ALTER TABLE `+old+` RENAME TO `+table)
			return err
		}
	}
	return nil
}

func setLocal(ctx context.Context, tx *sql.Tx, name string, d time.Duration) error {
	ms := d.Milliseconds()
	if ms < 1 {
		ms = 1
	}
	_, err := tx.ExecContext(ctx, `SELECT set_config($1, $2, true)`, name, fmt.Sprintf("%dms", ms))
	return err
}

func classify(err error) error {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		switch pqErr.Code {
		case "55P03":
			return fmt.Errorf("%w：%s", ErrLockTimeout, pqErr.Message)
		case "57014":
			return fmt.Errorf("%w：%s", ErrStatementTimeout, pqErr.Message)
		}
	}
	return err
}

func orDuration(d, fallback time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return fallback
}

// RejectTransactionControlStatements rejects top-level SQL transaction-control statements
// (BEGIN, START TRANSACTION, COMMIT, END, ROLLBACK, ABORT, SAVEPOINT, RELEASE [SAVEPOINT],
// PREPARE TRANSACTION, COMMIT PREPARED, ROLLBACK PREPARED) so scripts cannot silently break
// out of the single advisory-locked transaction used by Apply.
func RejectTransactionControlStatements(stmts []string) error {
	for _, raw := range stmts {
		w1, w2 := leadingSQLKeywords(raw)
		if w1 == "" {
			continue
		}
		switch w1 {
		case "BEGIN", "COMMIT", "END", "ROLLBACK", "ABORT", "SAVEPOINT":
			return fmt.Errorf("%w（检测到 %s）", ErrTransactionControl, w1)
		case "START":
			if w2 == "TRANSACTION" {
				return fmt.Errorf("%w（检测到 START TRANSACTION）", ErrTransactionControl)
			}
		case "RELEASE":
			if w2 == "SAVEPOINT" || w2 != "" {
				return fmt.Errorf("%w（检测到 RELEASE SAVEPOINT）", ErrTransactionControl)
			}
		case "PREPARE":
			if w2 == "TRANSACTION" {
				return fmt.Errorf("%w（检测到 PREPARE TRANSACTION）", ErrTransactionControl)
			}
		}
	}
	return nil
}

// leadingSQLKeywords strips leading whitespace and -- / /* */ comments and returns the
// first two uppercase ASCII identifier words from stmt.
func leadingSQLKeywords(stmt string) (string, string) {
	i := 0
	n := len(stmt)
	skipSpaceAndComments := func() {
		for i < n {
			c := stmt[i]
			if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
				i++
				continue
			}
			if c == '-' && i+1 < n && stmt[i+1] == '-' {
				i += 2
				for i < n && stmt[i] != '\n' {
					i++
				}
				continue
			}
			if c == '/' && i+1 < n && stmt[i+1] == '*' {
				i += 2
				depth := 1
				for i < n && depth > 0 {
					if stmt[i] == '/' && i+1 < n && stmt[i+1] == '*' {
						depth++
						i += 2
					} else if stmt[i] == '*' && i+1 < n && stmt[i+1] == '/' {
						depth--
						i += 2
					} else {
						i++
					}
				}
				continue
			}
			break
		}
	}
	readWord := func() string {
		skipSpaceAndComments()
		start := i
		for i < n {
			c := stmt[i]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' {
				i++
			} else {
				break
			}
		}
		return strings.ToUpper(stmt[start:i])
	}
	return readWord(), readWord()
}
