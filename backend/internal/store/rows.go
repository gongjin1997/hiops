package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/lib/pq"
)

// TextList 把未指定的清单写成空数组，避免驱动将 nil 切片写成 NULL。
func TextList(s []string) pq.StringArray {
	if s == nil {
		return []string{}
	}
	return s
}

// PersonName 是一段查询：把记下的账号编号换成现在的姓名，没有姓名的用登录名。
// 系统自己做的（scheduler、system）和已经查不到的账号照原样返回。column 只能是代码里写死的列名。
func PersonName(column string) string {
	return `coalesce((SELECT coalesce(nullif(u.name,''),u.username) FROM iam_users u WHERE u.id=` + column + `),` + column + `)`
}

// Queryer 是能查一批行的连接、数据库或事务。
type Queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// ErrWriteCount 表示写入成功返回，但实际行数与已核定的目标不一致。
var ErrWriteCount = errors.New("数据库写入条数与预期不符")

// RequireOne 检查单行写入的执行结果。调用者已确认目标，应写入一条；少写时必须回滚整个事务。
func RequireOne(result sql.Result, err error) error {
	return RequireRows(result, err, 1)
}

// RequireRows 在同一事务提交、记录审计前检查已确认的单条或批量写入。
func RequireRows(result sql.Result, err error, expected int) error {
	if err != nil {
		return err
	}
	if result == nil {
		return ErrWriteCount
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != int64(expected) {
		return ErrWriteCount
	}
	return nil
}

// CopyRows 在调用方的事务里逐行写入。COPY 只有在最后刷新时才报告实际行数。
// 行准备失败或列数不符时停止，避免把空行当作刷新指令。返回错误时调用方须回滚事务。
func CopyRows[T any](ctx context.Context, tx *sql.Tx, table string, columns []string, items []T, values func(int, T) ([]any, error)) error {
	if len(items) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, pq.CopyIn(table, columns...))
	if err != nil {
		return err
	}
	defer stmt.Close()
	for i, item := range items {
		row, err := values(i, item)
		if err != nil {
			return err
		}
		if len(row) == 0 || len(row) != len(columns) {
			return errors.New("批量写入的列数不一致")
		}
		if _, err := stmt.ExecContext(ctx, row...); err != nil {
			return err
		}
	}
	result, err := stmt.ExecContext(ctx)
	return RequireRows(result, err, len(items))
}

// EachRow 逐行读取，查询、扫描或迭代失败都返回错误。失败时调用方应丢弃已收集的内容。
func EachRow(ctx context.Context, q Queryer, read func(*sql.Rows) error, query string, args ...any) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := read(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Rows 只在全部行读取成功后返回列表。没有行时返回空切片，读取失败时返回 nil。
func Rows[T any](ctx context.Context, q Queryer, scan func(row *sql.Rows, to *T) error, query string, args ...any) ([]T, error) {
	out := []T{}
	err := EachRow(ctx, q, func(row *sql.Rows) error {
		var item T
		if err := scan(row, &item); err != nil {
			return err
		}
		out = append(out, item)
		return nil
	}, query, args...)
	if err != nil {
		return nil, err
	}
	return out, nil
}

// CursorPage 的查询应取 limit+1 行。多出的一行只表示还有下一页，
// 不交给 scan，以便从本页最后一项及它的排序字段生成游标。
func CursorPage[T any](ctx context.Context, q Queryer, limit int, scan func(*sql.Rows, *T) error, cursor func(*T) string, query string, args ...any) ([]T, string, error) {
	if limit <= 0 {
		return nil, "", errors.New("分页数量必须大于零")
	}
	items := make([]T, limit)
	n, more := 0, false
	err := EachRow(ctx, q, func(row *sql.Rows) error {
		if n == limit {
			more = true
			return nil
		}
		if err := scan(row, &items[n]); err != nil {
			return err
		}
		n++
		return nil
	}, query, args...)
	if err != nil {
		return nil, "", err
	}
	next := ""
	if more {
		next = cursor(&items[n-1])
	}
	return items[:n:n], next, nil
}

// ReadSnapshot 让分页总数、明细和引用统计看见同一批已提交的数据。
func ReadSnapshot(ctx context.Context, db *sql.DB, read func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return read(tx)
}

// Write 在一个事务内完成业务写入，任一步骤返回错误或请求中断都不提交。
func Write(ctx context.Context, db *sql.DB, change func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = change(tx); err != nil {
		return err
	}
	return tx.Commit()
}
