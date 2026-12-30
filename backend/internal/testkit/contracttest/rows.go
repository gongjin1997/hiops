package contracttest

import (
	"database/sql/driver"
	"io"
)

// Rows 为接口契约测试的合成数据库返回固定查询结果。
type Rows struct {
	Names  []string
	Values [][]driver.Value
}

func (r *Rows) Columns() []string { return r.Names }
func (r *Rows) Close() error      { return nil }
func (r *Rows) Next(dest []driver.Value) error {
	if len(r.Values) == 0 {
		return io.EOF
	}
	copy(dest, r.Values[0])
	r.Values = r.Values[1:]
	return nil
}

// AuthSettings 返回建库时写入的登录策略。
func AuthSettings() driver.Rows {
	return &Rows{Names: []string{"password_expiry_days", "password_notice_days", "max_concurrent_sessions", "idle_timeout_minutes", "absolute_timeout_hours"},
		Values: [][]driver.Value{{int64(90), int64(7), int64(5), int64(30), int64(12)}}}
}
