// Package configupdate 执行部署中的普通配置更新与环境参数登记，一批一起提交。
package configupdate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"hiops/internal/configcenter"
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
	Parameter string `json:"parameter,omitempty"`
	ItemID    string `json:"itemId"`
	Key       string `json:"key"`
	Value     string `json:"value"`
}

// Row 多记一个建栈时的修订号，执行前配置项又改过就不再改。
type Row struct {
	Item
	Revision int `json:"revision"`
}

var (
	ErrDifferent   = errors.New("同名环境参数已有不同值或受保护，请先核对参数配置")
	ErrDuplicate   = errors.New("同一配置项只能写一行")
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
			bad.Add(at, "请选择已有配置项和新值，或登记一个普通参数")
			continue
		}
		obj, _ := raws[i].(map[string]any)
		if _, register := obj["parameter"]; register || row.Parameter != "" {
			key := configcenter.ParameterName(&bad, at+".parameter", row.Parameter)
			value, ok := resolve(key)
			switch {
			case !register || len(obj) != 1 || key != row.Parameter || !ok:
				bad.Add(at+".parameter", "登记行只能指定一个非敏感文本或开关参数")
			case seen["env:"+key]:
				bad.Add(at+".parameter", ErrDuplicate.Error())
			case value != "" && (badValue(value) != "" || configcenter.Protected(value)):
				bad.Add(at+".parameter", "请核对参数值，受保护的内容不能登记")
			default:
				row.Key, row.Value = key, value
				seen["env:"+key] = true
			}
			continue
		}
		if strings.TrimSpace(row.ItemID) == "" || strings.TrimSpace(row.Key) == "" {
			bad.Add(at+".itemId", "请选择配置项")
		} else if seen["id:"+row.ItemID] {
			bad.Add(at+".itemId", "同一个配置项只能写一行")
		}
		seen["id:"+row.ItemID] = true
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

// current 按配置编号或同名环境键读取，返回顺序与输入行一致。
func current(ctx context.Context, q store.Queryer, env string, rows []Row, lock bool) ([]configcenter.Parameter, error) {
	ids, keys := make(map[string]int), make(map[string]int)
	for i, row := range rows {
		if row.Parameter != "" {
			keys[row.Parameter] = i
		} else {
			ids[row.ItemID] = i
		}
	}
	found, err := configcenter.ChangeTargets(ctx, q, env, slices.Collect(maps.Keys(ids)), slices.Collect(maps.Keys(keys)), lock)
	if err != nil {
		return nil, err
	}
	now := make([]configcenter.Parameter, len(rows))
	for _, item := range found {
		if i, ok := ids[item.ID]; ok {
			now[i] = item
		}
		if i, ok := keys[item.Key]; ok && item.LabelID == "" && item.Service == "" {
			now[i] = item
		}
	}
	return now, nil
}

// verify 对照建栈时的目标。登记只补缺，同值不重复写入。
func verify(rows []Row, now []configcenter.Parameter) []error {
	out := make([]error, len(rows))
	seen := map[string]bool{}
	for i, row := range rows {
		item := now[i]
		switch {
		case item.ID != "" && seen[item.ID]:
			out[i] = ErrDuplicate
		case row.Parameter != "" && item.ID != "" && (item.Protected || row.Value != "" && item.Value != row.Value):
			out[i] = ErrDifferent
		case row.Parameter == "" && (item.ID == "" || item.Key != row.Key || item.Protected):
			out[i] = ErrUnavailable
		case row.Revision != 0 && (row.Revision != item.Revision || row.ItemID != item.ID):
			out[i] = ErrConflict
		}
		seen[item.ID] = true
	}
	return out
}

// 同一部署中每个配置只能由一个步骤写入。组合模板按成员共享登记表。
func Check(ctx context.Context, db *sql.DB, env string, rows []Row, path string, fields *httpx.FieldErrors, claimed map[string]bool) error {
	now, err := current(ctx, db, env, rows, false)
	if err != nil {
		return err
	}
	for i, problem := range verify(rows, now) {
		target := "id:" + now[i].ID
		if now[i].ID == "" {
			target = "env:" + rows[i].Parameter
		}
		if problem == nil && claimed[target] {
			problem = ErrDuplicate
		}
		if problem != nil {
			field := "itemId"
			if rows[i].Parameter != "" {
				field = "parameter"
			}
			fields.Add(fmt.Sprintf("%s[%d].%s", path, i, field), problem.Error())
			continue
		}
		claimed[target] = true
		rows[i].ItemID, rows[i].Revision = now[i].ID, now[i].Revision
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
