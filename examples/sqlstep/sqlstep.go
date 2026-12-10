// Package sqlstep shows the database script step of 方案 5.6 with the four
// defects of audit 2026-12-09 problem 16 fixed:
//
//   - a connection string without sslmode gets verify-full, not disable;
//     a weaker mode set on purpose is kept and reported as a warning;
//   - the version check and the script run in one transaction behind an
//     advisory lock, with lock_timeout and statement_timeout set, so two
//     runs of the same version execute it once and a locked table fails the
//     step in bounded time instead of blocking the business;
//   - the version table is a parameter; an old table is used only when it is
//     listed in the setting "待改名的旧版本表", and is renamed first;
//   - script files are read through os.Root, so a symbolic link cannot reach
//     outside the kit mount.
package sqlstep

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/lib/pq"
)

// DefaultVersionTable records the executed versions in the target database.
const DefaultVersionTable = "hiops_sql_versions"

var (
	ErrDigestChanged    = errors.New("该版本已执行过，但脚本摘要不同；确认后用“强制执行”重跑")
	ErrLockTimeout      = errors.New("目标库对象被锁住，在设定时间内没有等到")
	ErrStatementTimeout = errors.New("脚本执行超过设定时间，已取消并回滚")
)

// TargetDSN builds the connection string for a target database from the
// step's data source (jdbc:postgresql:// or postgres://). The returned
// warnings belong in the template check.
func TargetDSN(raw, username, password, caFile string) (string, []string, error) {
	raw = strings.TrimSpace(raw)
	lower := strings.ToLower(raw)
	var pgURL string
	switch {
	case strings.HasPrefix(lower, "jdbc:postgresql://"):
		pgURL = "postgres://" + raw[len("jdbc:postgresql://"):]
	case strings.HasPrefix(lower, "postgres://"), strings.HasPrefix(lower, "postgresql://"):
		pgURL = raw
	default:
		return "", nil, errors.New("只支持 PostgreSQL 协议的数据源")
	}
	u, err := url.Parse(pgURL)
	if err != nil || u.Host == "" {
		return "", nil, errors.New("数据源格式不正确")
	}
	if username != "" {
		u.User = url.UserPassword(username, password)
	}
	q := u.Query()
	var warnings []string
	switch mode := q.Get("sslmode"); mode {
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

// Step is one execution of a script file against a target database.
type Step struct {
	Version string
	File    string
	Script  string // the whole file; it runs in one transaction, so no CONCURRENTLY
	Force   bool   // re-run a version that was recorded with another digest

	VersionTable string // DefaultVersionTable when empty
	// PendingRenames is the setting "待改名的旧版本表": when the version
	// table does not exist yet, the first of these that exists is renamed
	// to it before the step runs. The upgrade (P4-14) aligns its columns.
	PendingRenames []string

	WaitTimeout      time.Duration // waiting for another step on the same version table; default 1 minute
	LockTimeout      time.Duration // the script waiting for a table lock; default 5 seconds
	StatementTimeout time.Duration // one statement of the script; default 10 minutes
}

// Outcome tells what Apply did.
type Outcome int

const (
	Applied Outcome = iota + 1
	AlreadyApplied
)

var identifier = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)

// Apply runs the step. Steps on the same version table in the same schema
// run one after another: the lock is taken per version table, which also
// keeps the creation of the table itself safe.
func Apply(ctx context.Context, db *sql.DB, s Step) (Outcome, error) {
	table := s.VersionTable
	if table == "" {
		table = DefaultVersionTable
	}
	for _, name := range append([]string{table}, s.PendingRenames...) {
		if !identifier.MatchString(name) {
			return 0, fmt.Errorf("表名 %q 只能用小写字母、数字和下划线", name)
		}
	}
	sum := sha256.Sum256([]byte(s.Script))
	digest := hex.EncodeToString(sum[:])

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if err := setLocal(ctx, tx, "lock_timeout", or(s.WaitTimeout, time.Minute)); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('sqlstep:' || current_schema() || '.' || $1, 0))`, table); err != nil {
		return 0, classify(err)
	}
	if err := setLocal(ctx, tx, "lock_timeout", or(s.LockTimeout, 5*time.Second)); err != nil {
		return 0, err
	}
	if err := setLocal(ctx, tx, "statement_timeout", or(s.StatementTimeout, 10*time.Minute)); err != nil {
		return 0, err
	}
	if err := renamePending(ctx, tx, table, s.PendingRenames); err != nil {
		return 0, classify(err)
	}
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+table+` (
 sql_version text PRIMARY KEY,
 file_name text NOT NULL DEFAULT '',
 shasum text NOT NULL DEFAULT '',
 execute_type text NOT NULL DEFAULT '',
 execute_date text NOT NULL DEFAULT '')`); err != nil {
		return 0, classify(err)
	}
	var recorded string
	err = tx.QueryRowContext(ctx, `SELECT shasum FROM `+table+` WHERE sql_version=$1`, s.Version).Scan(&recorded)
	found := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, classify(err)
	}
	if found && !s.Force {
		if recorded == digest {
			// Commit: a pending rename done above must stay.
			return AlreadyApplied, classify(tx.Commit())
		}
		return 0, ErrDigestChanged
	}
	if _, err := tx.ExecContext(ctx, s.Script); err != nil {
		return 0, fmt.Errorf("执行脚本 %s 失败：%w", s.File, classify(err))
	}
	kind := "normal"
	if found {
		kind = "force"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO `+table+` (sql_version, file_name, shasum, execute_type, execute_date)
 VALUES ($1, $2, $3, $4, to_char(now(), 'YYYY-MM-DD HH24:MI:SS'))
 ON CONFLICT (sql_version) DO UPDATE SET file_name=excluded.file_name, shasum=excluded.shasum,
  execute_type=excluded.execute_type, execute_date=excluded.execute_date`, s.Version, s.File, digest, kind); err != nil {
		return 0, classify(err)
	}
	if err := tx.Commit(); err != nil {
		return 0, classify(err)
	}
	return Applied, nil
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
	_, err := tx.ExecContext(ctx, `SELECT set_config($1, $2, true)`, name, fmt.Sprintf("%dms", d.Milliseconds()))
	return err
}

// classify names the two timeouts, so the step record says why it failed.
func classify(err error) error {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		switch pqErr.Code {
		case "55P03": // lock_not_available
			return fmt.Errorf("%w：%s", ErrLockTimeout, pqErr.Message)
		case "57014": // query_canceled
			return fmt.Errorf("%w：%s", ErrStatementTimeout, pqErr.Message)
		}
	}
	return err
}

func or(d, fallback time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return fallback
}
