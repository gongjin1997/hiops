// Package sqlstep implements the hardened PostgreSQL database script execution
// step (方案 5.6):
//
//   - Defaults sslmode to verify-full when omitted; weaker explicit sslmodes
//     (verify-ca/require/disable) are preserved with warnings for template validation.
//   - Runs version check, SQL execution, and version recording inside a single
//     transaction serialized by pg_advisory_xact_lock with explicit lock_timeout
//     and statement_timeout so concurrent runs execute a version strictly once
//     and locked tables fail in bounded time.
package sqlstep

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/lib/pq"
)

var (
	ErrDigestChanged      = errors.New("已执行的 SQL 与当前脚本内容不一致")
	ErrLockTimeout        = errors.New("目标库对象被锁住，在设定时间内没有等到")
	ErrStatementTimeout   = errors.New("脚本执行超过设定时间，已取消并回滚")
	ErrTransactionControl = errors.New("SQL 脚本不允许包含事务控制语句（BEGIN/COMMIT/ROLLBACK/SAVEPOINT 等），执行器已自动在单事务内执行")
)

// Scope separates version histories within one schema. Product and service
// are both empty for environment templates.
type Scope struct {
	Environment string
	Product     string
	Service     string
}

type Step struct {
	Version, File                 string
	Script                        Source
	Force                         bool
	LockTimeout, StatementTimeout time.Duration
}

type Result struct {
	Digest                   string
	Skipped                  bool
	Statements               int
	RowsAffected, DurationMS int64
}

type ledger struct {
	*sql.Tx
	Scope
	table string
}

// Both templates and product migrations serialize on the destination schema.
// Pin the qualified table before running scripts that may set search_path.
func (s Scope) begin(ctx context.Context, db *sql.DB, lock, statement time.Duration) (*ledger, error) {
	if s.Environment == "" || (s.Product == "") != (s.Service == "") {
		return nil, errors.New("数据库脚本缺少环境或产品服务")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, errors.New("无法连接已登记的数据库，请核对连接设置")
	}
	ready := false
	defer func() {
		if !ready {
			_ = tx.Rollback()
		}
	}()
	var schema string
	if err := setLocal(ctx, tx, "lock_timeout", time.Minute); err != nil {
		return nil, err
	}
	if err := tx.QueryRowContext(ctx, `SELECT current_schema() FROM pg_advisory_xact_lock(hashtextextended('sqlstep:' || current_schema() || '.hiops_sql_versions',0))`).Scan(&schema); err != nil {
		return nil, classify(err, "无法锁定目标库的 SQL 版本记录")
	}
	if err := setLocal(ctx, tx, "lock_timeout", orDuration(lock, 5*time.Second)); err != nil {
		return nil, err
	}
	if err := setLocal(ctx, tx, "statement_timeout", orDuration(statement, 10*time.Minute)); err != nil {
		return nil, err
	}
	ready = true
	return &ledger{tx, s, pq.QuoteIdentifier(schema) + ".hiops_sql_versions"}, nil
}

const rowScope = "environment_id=$1 AND product=$2 AND service_name=$3 AND sql_version=$4"

func (l *ledger) recorded(ctx context.Context, version string) (string, error) {
	var digest string
	err := l.QueryRowContext(ctx, `SELECT shasum FROM `+l.table+` WHERE `+rowScope+` FOR UPDATE`, l.Environment, l.Product, l.Service, version).Scan(&digest)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if raw, e := hex.DecodeString(digest); err != nil || e != nil || len(raw) != sha256.Size {
		return "", errors.New("无法核实目标库的 SQL 版本记录")
	}
	return digest, nil
}

func (l *ledger) execute(ctx context.Context, script Source, digest string, r *Result) error {
	n := 0
	got, err := script.walk(ctx, func(stmt string) error {
		n++
		res, err := l.ExecContext(ctx, stmt)
		if err != nil {
			return classify(err, fmt.Sprintf("第 %d 条 SQL 执行失败，已回滚", n))
		}
		affected, _ := res.RowsAffected()
		r.RowsAffected += affected
		r.Statements++
		return nil
	})
	if err == nil && got != digest {
		return ErrDigestChanged
	}
	return err
}

func (l *ledger) finish(start time.Time, r Result) (Result, error) {
	if err := l.Commit(); err != nil {
		return Result{}, errors.New("提交 SQL 事务失败，请核对数据库执行结果")
	}
	r.DurationMS = time.Since(start).Milliseconds()
	return r, nil
}

// Apply executes and records one script in a single transaction. Inline
// template SQL has no version and runs every time without creating a table.
func Apply(ctx context.Context, db *sql.DB, scope Scope, s Step) (Result, error) {
	start := time.Now()
	version := strings.TrimSpace(s.Version)
	if scope.Product != "" && (version == "" || s.Force) {
		return Result{}, errors.New("产品 SQL 需要明确版本且不能强制重复执行")
	}
	digest, err := s.Script.walk(ctx, nil)
	if err != nil {
		return Result{}, err
	}
	l, err := scope.begin(ctx, db, s.LockTimeout, s.StatementTimeout)
	if err != nil {
		return Result{}, err
	}
	defer l.Rollback()
	r := Result{Digest: digest}
	kind := "normal"
	if scope.Product != "" {
		kind = "delivery"
	}
	if version != "" {
		_, err = l.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS `+l.table+` (
 environment_id text, product text, service_name text, sql_version text,
 file_name text NOT NULL, shasum text NOT NULL, execute_type text NOT NULL,
 execute_date timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(environment_id,product,service_name,sql_version))`)
		if err != nil {
			return Result{}, classify(err, "建立 SQL 版本记录失败")
		}
		prev, err := l.recorded(ctx, version)
		if err != nil {
			return Result{}, err
		}
		switch {
		case prev == "":
		case s.Force:
			kind = "force"
		case prev == r.Digest:
			r.Skipped = true
			return l.finish(start, r)
		case scope.Product != "":
			return Result{}, fmt.Errorf("%w。SQL 版本 %s 已执行过且内容不同，已执行摘要 %s，本次摘要 %s", ErrDigestChanged, version, prev, r.Digest)
		default:
			return Result{}, ErrDigestChanged
		}
	}
	if err := l.execute(ctx, s.Script, digest, &r); err != nil {
		return Result{}, err
	}
	if version != "" {
		_, err = l.ExecContext(ctx, `INSERT INTO `+l.table+`(environment_id,product,service_name,sql_version,file_name,shasum,execute_type)
 VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(environment_id,product,service_name,sql_version) DO UPDATE SET
 file_name=excluded.file_name,shasum=excluded.shasum,execute_type=excluded.execute_type,execute_date=excluded.execute_date`,
			scope.Environment, scope.Product, scope.Service, version, s.File, r.Digest, kind)
		if err != nil {
			return Result{}, classify(err, "写入 SQL 版本记录失败")
		}
	}
	return l.finish(start, r)
}

type AppliedVersion struct{ Version, Digest string }
type Undo struct {
	From    AppliedVersion
	Script  Source
	Timeout time.Duration
}

// Rollback checks the entire chain, including the retained version, before
// undoing any step. Removing the markers commits together with every script.
func Rollback(ctx context.Context, db *sql.DB, scope Scope, steps []Undo, keep AppliedVersion) (Result, error) {
	start := time.Now()
	if len(steps) == 0 || scope.Product == "" {
		return Result{}, errors.New("缺少产品数据库回退链")
	}
	digests := make([]string, len(steps))
	for i, s := range steps {
		digest, err := s.Script.walk(ctx, nil)
		if err != nil {
			return Result{}, err
		}
		digests[i] = digest
	}
	l, err := scope.begin(ctx, db, 0, 0)
	if err != nil {
		return Result{}, err
	}
	defer l.Rollback()
	verify := func(v AppliedVersion) error {
		got, err := l.recorded(ctx, v.Version)
		if err != nil {
			return err
		}
		if got == "" || got != v.Digest {
			return fmt.Errorf("已执行 SQL 版本 %s 的摘要与回退链不符", v.Version)
		}
		return nil
	}
	if err := verify(keep); err != nil {
		return Result{}, err
	}
	for _, s := range steps {
		if err := verify(s.From); err != nil {
			return Result{}, err
		}
	}
	var r Result
	for i, s := range steps {
		timeout := orDuration(s.Timeout, 5*time.Minute)
		if err := setLocal(ctx, l.Tx, "statement_timeout", timeout); err != nil {
			return Result{}, err
		}
		stepCtx, cancel := context.WithTimeout(ctx, timeout)
		err = l.execute(stepCtx, s.Script, digests[i], &r)
		cancel()
		if err != nil {
			return Result{}, fmt.Errorf("回退 SQL 版本 %s 失败，%w", s.From.Version, err)
		}
		res, err := l.ExecContext(ctx, `DELETE FROM `+l.table+` WHERE `+rowScope+` AND shasum=$5`, scope.Environment, scope.Product, scope.Service, s.From.Version, s.From.Digest)
		if err != nil {
			return Result{}, classify(err, "更新 SQL 回退记录失败")
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return Result{}, fmt.Errorf("SQL 版本 %s 已变更", s.From.Version)
		}
	}
	return l.finish(start, r)
}

func setLocal(ctx context.Context, tx *sql.Tx, name string, d time.Duration) error {
	ms := d.Milliseconds()
	if ms < 1 {
		ms = 1
	}
	_, err := tx.ExecContext(ctx, `SELECT set_config($1, $2, true)`, name, fmt.Sprintf("%dms", ms))
	if err != nil {
		return errors.New("无法设置 SQL 执行时限")
	}
	return nil
}

// Driver diagnostics may contain connection details and SQL text.
func classify(err error, message string) error {
	var e *pq.Error
	if errors.As(err, &e) {
		switch e.Code {
		case "55P03":
			return ErrLockTimeout
		case "57014":
			return ErrStatementTimeout
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrStatementTimeout
	}
	return errors.New(message)
}

func orDuration(d, fallback time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return fallback
}
