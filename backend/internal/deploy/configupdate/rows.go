// Package configupdate 是部署里“更新配置”这一步：把一批普通配置项改成新值，整批一起成功或失败。
package configupdate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

const (
	Type     = "updateConfig"
	maxRows  = 200
	maxValue = 64 << 10
)

// Item 是模板步骤里写的一行：改哪个配置项、改成什么。
type Item struct {
	ItemID string `json:"itemId"`
	Key    string `json:"key"`
	Value  string `json:"value"`
}

// Row 多记一个建栈时的修订号，执行前配置项又改过就不再改。
type Row struct {
	Item
	Revision int `json:"revision"`
}

var (
	ErrUnavailable = errors.New("配置项已删除、改名或变成敏感项")
	ErrConflict    = errors.New("配置项已经改过，请重新核对后建栈")
	ErrPermission  = errors.New("原执行人的部署或配置写入权限已失效")
)

// Resolve 给出模板参数的值。known 为 false 表示不能引用这个参数；保存模板时参数还没有值，返回空串。
type Resolve func(key string) (value string, known bool)

// Parse 读模板步骤里的配置行，path 是它在请求里的位置。值写成 ${参数} 时整段换成参数的值。
func Parse(input map[string]any, path string, fields *httpx.FieldErrors, resolve Resolve) []Row {
	raws, ok := input["configs"].([]any)
	if !ok || len(input) != 1 || len(raws) == 0 || len(raws) > maxRows {
		fields.Add(path, fmt.Sprintf("请选择 1 至 %d 个配置项", maxRows))
		return nil
	}
	var bad httpx.FieldErrors
	rows, seen := make([]Row, len(raws)), map[string]bool{}
	for i := range raws {
		row, at := &rows[i], fmt.Sprintf("%s[%d]", path, i)
		raw, _ := json.Marshal(raws[i])
		if httpx.StrictJSON(strings.NewReader(string(raw)), &row.Item) != nil {
			bad.Add(at, "配置行只能有配置项编号、键和新值")
			continue
		}
		if strings.TrimSpace(row.ItemID) == "" || strings.TrimSpace(row.Key) == "" {
			bad.Add(at+".itemId", "请选择配置项")
		} else if seen[row.ItemID] {
			bad.Add(at+".itemId", "同一个配置项只能写一行")
		}
		seen[row.ItemID] = true
		if name, isRef := strings.CutPrefix(row.Value, "${"); isRef && strings.HasSuffix(name, "}") {
			value, known := resolve(strings.TrimSuffix(name, "}"))
			if !known {
				bad.Add(at+".value", "只能引用已声明的非敏感字符串或布尔参数")
				continue
			}
			if value == "" {
				continue // 还没到执行，参数没有值
			}
			row.Value = value
		}
		if problem := badValue(row.Value); problem != "" {
			bad.Add(at+".value", problem)
		}
	}
	if bad.Any() {
		for _, issue := range bad.List() {
			fields.Add(issue.Field, issue.Message)
		}
		return nil
	}
	return rows
}

func badValue(value string) string {
	switch {
	case strings.TrimSpace(value) == "":
		return "请填写新值"
	case len(value) > maxValue:
		return "新值不能超过 64 KB"
	case strings.ContainsRune(value, 0):
		return "新值不能包含空字符"
	case strings.Contains(value, "${"):
		return "引用参数时整个值只能写一个 ${参数}"
	}
	return ""
}

// Available 表示这个环境有没有能更新的配置项。
func Available(ctx context.Context, db *sql.DB) (ready bool, err error) {
	err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM config_items WHERE NOT sensitive)`).Scan(&ready)
	return ready, err
}

// current 读出这些配置项现在的键和修订号。敏感的当作不存在，lock 时锁到事务结束，等不到锁就报错。
func current(ctx context.Context, q store.Queryer, rows []Row, lock bool) (map[string]Row, error) {
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.ItemID
	}
	query := `SELECT id,key,revision FROM config_items WHERE id=ANY($1) AND NOT sensitive ORDER BY id`
	if lock {
		query += ` FOR UPDATE NOWAIT`
	}
	found, err := store.Rows(ctx, q, func(row *sql.Rows, r *Row) error { return row.Scan(&r.ItemID, &r.Key, &r.Revision) }, query, pq.Array(ids))
	out := make(map[string]Row, len(found))
	for _, row := range found {
		out[row.ItemID] = row
	}
	return out, err
}

// verify 对照现状核对每一行，一行一个结果，没问题的是 nil。
func verify(rows []Row, now map[string]Row) []error {
	out := make([]error, len(rows))
	for i, row := range rows {
		item, ok := now[row.ItemID]
		if !ok || item.Key != row.Key {
			out[i] = ErrUnavailable
		} else if row.Revision != 0 && row.Revision != item.Revision {
			out[i] = ErrConflict
		}
	}
	return out
}

// Check 核对配置项还在、没改名，并把现在的修订号记到每一行。
func Check(ctx context.Context, db *sql.DB, rows []Row, path string, fields *httpx.FieldErrors) error {
	now, err := current(ctx, db, rows, false)
	if err != nil {
		return err
	}
	for i, problem := range verify(rows, now) {
		if problem != nil {
			fields.Add(fmt.Sprintf("%s[%d].itemId", path, i), problem.Error())
			continue
		}
		rows[i].Revision = now[rows[i].ItemID].Revision
	}
	return nil
}

// Binding 是一批配置更新属于谁：换了环境、执行人或步骤就解不开。
type Binding struct{ Env, Actor, Step string }

func (b Binding) owner() string {
	raw, _ := json.Marshal(b)
	return "deploy/updateConfig/" + string(raw)
}

type sealedInput struct {
	Sealed []byte `json:"sealed"`
}

type batch struct {
	Rows    []Row
	TokenID string
}

// Freeze 把核对过的一批加密成步骤的执行输入。新值可能来自参数，不留明文。
func Freeze(key string, b Binding, rows []Row, tokenID string) (json.RawMessage, error) {
	raw, err := json.Marshal(batch{Rows: rows, TokenID: tokenID})
	if err != nil {
		return nil, err
	}
	sealed, err := keyring.SealBytes(key, b.owner(), raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(sealedInput{Sealed: sealed})
}

func open(key string, b Binding, input json.RawMessage) (out batch, err error) {
	var in sealedInput
	if err = json.Unmarshal(input, &in); err != nil {
		return out, err
	}
	raw, err := keyring.OpenBytes(key, b.owner(), in.Sealed)
	if err != nil {
		return out, err
	}
	return out, json.Unmarshal(raw, &out)
}
