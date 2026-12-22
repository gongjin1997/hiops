package preparation

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"hiops/internal/configcenter"
	"hiops/internal/configcenter/dictionarybook"
	"hiops/internal/delivery/wire"
)

const dictionaryTable = "config_dictionaries"

var dictionaryFields = []wire.PreparationField{
	{Column: "id", Key: "id"}, {Column: "parent_id", Key: "pid"}, {Column: "item_type", Key: "type"},
	{Column: "code", Key: "key"}, {Column: "value", Key: "value"}, {Column: "ext_value1", Key: "extValue1"},
	{Column: "ext_value2", Key: "extValue2"}, {Column: "ext_value3", Key: "extValue3"}, {Column: "description", Key: "description"},
	{Column: "created_by", Key: "createdBy"}, {Column: "created_at", Key: "createdTime"},
	{Column: "updated_by", Key: "lastUpdatedBy"}, {Column: "updated_at", Key: "lastUpdatedTime"},
	// These fields determine protection for the whole row. Neither is a legacy output column.
	{Column: "ext_value4", Key: "extValue4"}, {Column: "remark", Key: "remark"}, {Column: "name", Key: "storedName"},
}

func protectedDictionaryRow(row wire.Object) bool {
	return dictionarybook.Protected(wire.Str(row["type"]), wire.Str(row["storedName"]), wire.Str(row["value"]), wire.Str(row["description"]),
		wire.Str(row["extValue1"]), wire.Str(row["extValue2"]), wire.Str(row["extValue3"]), wire.Str(row["extValue4"]), wire.Str(row["remark"]))
}

var dictionaryPrivateColumns = []string{"value", "description", "extValue1", "extValue2", "extValue3"}

func protectedDictionaryIdentity(row wire.Object) bool {
	return dictionarybook.Protected("", wire.Str(row["id"]), wire.Str(row["pid"]), wire.Str(row["key"]), wire.Str(row["type"]))
}

func redactDictionaryRow(row wire.Object) {
	if protectedDictionaryRow(row) {
		for _, k := range dictionaryPrivateColumns {
			row[k] = ""
		}
	}
	delete(row, "extValue4")
	delete(row, "remark")
	delete(row, "storedName")
}

// Legacy clients echo the blank fields of a masked row. Never treat those
// blanks as new values, even if a submitted type would remove the protection.
func protectDictionaryUpdate(ctx context.Context, tx *sql.Tx, id string, in wire.Object) (keep bool, problem string, err error) {
	rows, err := Rows(ctx, tx, dictionaryFields, dictionaryTable, " WHERE namespace='delivery' AND id=$1 FOR UPDATE", id)
	if err != nil || len(rows) == 0 || !protectedDictionaryRow(rows[0]) {
		return false, "", err
	}
	for _, k := range dictionaryPrivateColumns {
		if wire.Str(in[k]) != "" {
			return false, "不支持覆盖受保护内容", nil
		}
	}
	for _, k := range []string{"key", "type", "pid"} {
		if wire.Str(in[k]) != wire.Str(rows[0][k]) {
			return false, "请在数据字典页面修改受保护项", nil
		}
	}
	return true, "", nil
}

func (s service) listDictionary(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
	return PagedWhere(tx, r, dictionaryFields, dictionaryTable, "namespace='delivery'", " ORDER BY updated_at DESC,id",
		[]wire.PreparationField{{Column: "id=", Key: "id"}, {Column: "parent_id=", Key: "pid"}, {Column: "code=", Key: "key"}, {Column: "code ~ ", Key: "keyFuzzy"}})
}

func validateDictionary(in wire.Object, update bool) string {
	id := wire.FieldRule{Key: "id", Label: "id", Max: 64}
	if update {
		id.Missing = "id不能为空"
	}
	return wire.CheckFields(in, id, wire.FieldRule{Key: "pid", Label: "pid", Missing: "pid不能为空", Max: 64},
		wire.FieldRule{Key: "type", Label: "类型", Missing: "类型不能为空", PatternMessage: "类型只能由只能由英文、数字和._-组成", Max: 64, Pattern: wire.ASCIIIdentifier},
		wire.FieldRule{Key: "key", Label: "关键字", Missing: "关键字不能为空", PatternMessage: "关键字只能由只能由英文、数字和._-组成", Max: 64, Pattern: wire.ASCIIIdentifier},
		wire.FieldRule{Key: "description", Label: "描述", Max: 255})
}

func (s service) saveDictionary(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
	update := r.Method == http.MethodPut
	if invalid := validateDictionary(in, update); invalid != "" {
		return wire.Bad(invalid), nil
	}
	if strings.EqualFold(wire.Str(in["encrypt"]), "true") && in["value"] != nil && !wire.OpaquePreparationValue(wire.Str(in["value"])) {
		return wire.Bad("尚未配置数据字典加密服务"), nil
	}
	ctx := r.Context()
	if err := Lock(ctx, tx, "dictionary"); err != nil {
		return wire.Result{}, err
	}
	id := wire.Str(in["id"])
	if !update {
		id = ""
	}
	if reason, err := dictionaryDuplicate(ctx, tx, wire.Str(in["key"]), id); reason != "" || err != nil {
		return wire.Bad(reason), err
	}
	if update {
		if reason, err := checkDictionaryParent(ctx, tx, id, wire.Str(in["pid"])); reason != "" || err != nil {
			return wire.Bad(reason), err
		}
	}
	if update {
		keep, problem, err := protectDictionaryUpdate(ctx, tx, id, in)
		if err != nil || problem != "" {
			return wire.Bad(problem), err
		}
		if keep {
			return wire.Success(nil), nil
		}
		return wire.Success(nil), putDictionary(ctx, tx, id, in, wire.Actor(r), true, false)
	}
	id, err := wire.NewID()
	if err != nil {
		return wire.Result{}, err
	}
	return wire.Success(id), putDictionary(ctx, tx, id, in, wire.Actor(r), false, false)
}

func dictionaryDuplicate(ctx context.Context, tx *sql.Tx, key, id string) (string, error) {
	var count int
	var match *string
	if err := tx.QueryRowContext(ctx, `SELECT count(*),min(id) FROM config_dictionaries WHERE namespace='delivery' AND code=$1`, key).Scan(&count, &match); err != nil {
		return "", err
	}
	switch {
	case count > 1:
		return "数据字典编码重复", nil
	case count == 1 && id == "":
		return "新增数据字典编码重复", nil
	case count == 1 && !strings.EqualFold(id, *match):
		return "修改数据字典编码重复", nil
	default:
		return "", nil
	}
}

func checkDictionaryParent(ctx context.Context, tx *sql.Tx, id, parent string) (string, error) {
	var cycle bool
	err := tx.QueryRowContext(ctx, `WITH RECURSIVE ancestors(id) AS (
 VALUES ($1::text) UNION SELECT d.parent_id FROM config_dictionaries d JOIN ancestors a ON d.id=a.id WHERE d.namespace='delivery' AND d.parent_id IS NOT NULL AND d.parent_id<>''
) SELECT EXISTS(SELECT 1 FROM ancestors WHERE id=$2)`, parent, id).Scan(&cycle)
	if cycle {
		return "数据字典父级不能循环引用", nil
	}
	return "", err
}

func Text(v any) any {
	if v == nil {
		return nil
	}
	return wire.Str(v)
}

func normalizedDeliveryText(v any) any {
	if v == nil {
		return nil
	}
	return configcenter.NormalizeDeliveryDictionaryLabel(wire.Str(v))
}

func putDictionary(ctx context.Context, tx *sql.Tx, id string, in wire.Object, user string, update, fromBook bool) error {
	pid := wire.Str(in["pid"])
	if pid == "" {
		pid = "0"
	}
	code := wire.Str(in["key"])
	desc := normalizedDeliveryText(in["description"])
	name := code
	if ds, ok := desc.(string); ok && strings.TrimSpace(ds) != "" {
		name = strings.TrimSpace(ds)
	}
	fields := []any{id, pid, wire.Str(in["type"]), code, name, normalizedDeliveryText(in["value"]),
		Text(in["extValue1"]), Text(in["extValue2"]), Text(in["extValue3"]), desc}
	if update && fromBook {
		_, err := tx.ExecContext(ctx, `UPDATE config_dictionaries SET parent_id=$2,parent_code=$2,item_type=$3,code=$4,name=$5,value=$6,
ext_value1=coalesce(nullif($7,''),ext_value1),ext_value2=coalesce(nullif($8,''),ext_value2),ext_value3=coalesce(nullif($9,''),ext_value3),
description=$10,updated_by=$11,updated_at=coalesce($12::timestamptz,clock_timestamp()) WHERE namespace='delivery' AND id=$1`, append(fields, in["lastUpdatedBy"], in["lastUpdatedTime"])...)
		return err
	}
	if update {
		_, err := tx.ExecContext(ctx, `UPDATE config_dictionaries SET parent_id=$2,parent_code=$2,item_type=$3,code=$4,name=$5,value=$6,
ext_value1=coalesce(nullif($7,''),ext_value1),ext_value2=coalesce(nullif($8,''),ext_value2),ext_value3=coalesce(nullif($9,''),ext_value3),
description=$10,updated_by=$11,updated_at=clock_timestamp() WHERE namespace='delivery' AND id=$1`, append(fields, user)...)
		return err
	}
	if fromBook {
		_, err := tx.ExecContext(ctx, `INSERT INTO config_dictionaries(id,namespace,parent_id,parent_code,item_type,code,name,value,ext_value1,ext_value2,ext_value3,description,
created_by,created_at,updated_by,updated_at) VALUES($1,'delivery',$2,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,coalesce($12::timestamptz,clock_timestamp()),$13,coalesce($14::timestamptz,clock_timestamp()))`,
			append(fields, in["createdBy"], in["createdTime"], in["lastUpdatedBy"], in["lastUpdatedTime"])...)
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO config_dictionaries(id,namespace,parent_id,parent_code,item_type,code,name,value,ext_value1,ext_value2,ext_value3,description,
created_by,created_at,updated_by,updated_at) VALUES($1,'delivery',$2,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,clock_timestamp(),$11,clock_timestamp())`, append(fields, user)...)
	return err
}

func (s service) deleteDictionary(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
	id := r.URL.Query().Get("id")
	if strings.TrimSpace(id) == "" {
		return wire.Bad("id不能为空"), nil
	}
	ctx := r.Context()
	if err := Lock(ctx, tx, "dictionary"); err != nil {
		return wire.Result{}, err
	}
	changed, err := tx.ExecContext(ctx, `WITH RECURSIVE tree(id) AS (
 SELECT id FROM config_dictionaries WHERE namespace='delivery' AND id=$1
 UNION SELECT d.id FROM config_dictionaries d JOIN tree t ON d.parent_id=t.id WHERE d.namespace='delivery'
) DELETE FROM config_dictionaries WHERE namespace='delivery' AND id IN (SELECT id FROM tree)`, id)
	if err != nil {
		return wire.Result{}, err
	}
	n, err := changed.RowsAffected()
	if err == nil && n == 0 {
		return wire.Bad("数据不存在"), nil
	}
	return wire.Success(nil), err
}

func DictionaryLookup(ctx context.Context, tx *sql.Tx, key string) (string, error) {
	var value string
	err := tx.QueryRowContext(ctx, `SELECT coalesce(value,'') FROM config_dictionaries WHERE namespace='delivery' AND code=$1 ORDER BY id LIMIT 1`, key).Scan(&value)
	if err == sql.ErrNoRows || wire.OpaquePreparationValue(value) {
		return "", nil
	}
	return value, err
}
