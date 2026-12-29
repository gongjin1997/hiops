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

// Rows 读出查询的全部行，每行由 scan 填进一个 T。没有行时返回空的切片，不是 nil。
func Rows[T any](ctx context.Context, q Queryer, scan func(row *sql.Rows, to *T) error, query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []T{}
	for rows.Next() {
		var item T
		if err = scan(rows, &item); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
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
