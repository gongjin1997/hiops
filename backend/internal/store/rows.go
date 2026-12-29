package store

import (
	"context"
	"database/sql"

	"github.com/lib/pq"
)

// TextList 把未指定的清单写成空数组，避免驱动将 nil 切片写成 NULL。
func TextList(s []string) pq.StringArray {
	if s == nil {
		return []string{}
	}
	return s
}

// Queryer 是能查一批行的连接、数据库或事务。
type Queryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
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

// ReadSnapshot 让分页总数、明细和引用统计看见同一批已提交的数据。
func ReadSnapshot(ctx context.Context, db *sql.DB, read func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return read(tx)
}
