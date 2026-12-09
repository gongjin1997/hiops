package delivery

import (
	"context"
	"database/sql"
	"net/http"
	"strings"

	"hiops/internal/configcenter"
	"hiops/internal/delivery/wire"
)

const dictionaryTable = "config_dictionaries"

var dictionaryFields = []preparationField{
	{"id", "id"}, {"parent_id", "pid"}, {"item_type", "type"}, {"code", "key"}, {"value", "value"},
	{"ext_value1", "extValue1"}, {"ext_value2", "extValue2"}, {"ext_value3", "extValue3"}, {"description", "description"},
	{"created_by", "createdBy"}, {"created_at", "createdTime"}, {"updated_by", "lastUpdatedBy"}, {"updated_at", "lastUpdatedTime"},
}

func (s service) listDictionary(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	return pagedPreparationWhere(tx, r, dictionaryFields, dictionaryTable, "namespace='delivery'", " ORDER BY updated_at DESC,id",
		[]preparationField{{"id=", "id"}, {"parent_id=", "pid"}, {"code=", "key"}, {"code ~ ", "keyFuzzy"}})
}

func validateDictionary(in object, update bool) string {
	id := fieldRule{key: "id", label: "id", max: 64}
	if update {
		id.missing = "id不能为空"
	}
	return checkFields(in, id, fieldRule{key: "pid", label: "pid", missing: "pid不能为空", max: 64},
		fieldRule{"type", "类型", "类型不能为空", "类型只能由只能由英文、数字和._-组成", 64, asciiIdentifier},
		fieldRule{"key", "关键字", "关键字不能为空", "关键字只能由只能由英文、数字和._-组成", 64, asciiIdentifier},
		fieldRule{key: "description", label: "描述", max: 255})
}

func opaquePreparationValue(v string) bool {
	return strings.HasPrefix(v, "SM4GCM:") || strings.HasPrefix(v, "AESGCM:")
}

func (s service) saveDictionary(tx *sql.Tx, r *http.Request, in object) (result, error) {
	update := r.Method == http.MethodPut
	if invalid := validateDictionary(in, update); invalid != "" {
		return bad(invalid), nil
	}
	if strings.EqualFold(str(in["encrypt"]), "true") && in["value"] != nil && !opaquePreparationValue(str(in["value"])) {
		return bad("尚未配置数据字典加密服务"), nil
	}
	ctx := r.Context()
	if err := lockPreparation(ctx, tx, "dictionary"); err != nil {
		return result{}, err
	}
	id := str(in["id"])
	if !update {
		id = ""
	}
	if reason, err := dictionaryDuplicate(ctx, tx, str(in["key"]), id); reason != "" || err != nil {
		return bad(reason), err
	}
	if update {
		if reason, err := checkDictionaryParent(ctx, tx, id, str(in["pid"])); reason != "" || err != nil {
			return bad(reason), err
		}
	}
	if update {
		return success(nil), putDictionary(ctx, tx, id, in, actor(r), true, false)
	}
	id, err := wire.NewID()
	if err != nil {
		return result{}, err
	}
	return success(id), putDictionary(ctx, tx, id, in, actor(r), false, false)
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

func preparationText(v any) any {
	if v == nil {
		return nil
	}
	return str(v)
}

func normalizedDeliveryText(v any) any {
	if v == nil {
		return nil
	}
	return configcenter.NormalizeDeliveryDictionaryLabel(str(v))
}

func putDictionary(ctx context.Context, tx *sql.Tx, id string, in object, user string, update, fromBook bool) error {
	pid := str(in["pid"])
	if pid == "" {
		pid = "0"
	}
	code := str(in["key"])
	desc := normalizedDeliveryText(in["description"])
	name := code
	if ds, ok := desc.(string); ok && strings.TrimSpace(ds) != "" {
		name = strings.TrimSpace(ds)
	}
	fields := []any{id, pid, str(in["type"]), code, name, normalizedDeliveryText(in["value"]),
		preparationText(in["extValue1"]), preparationText(in["extValue2"]), preparationText(in["extValue3"]), desc}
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

func (s service) deleteDictionary(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	id := r.URL.Query().Get("id")
	if strings.TrimSpace(id) == "" {
		return bad("id不能为空"), nil
	}
	ctx := r.Context()
	if err := lockPreparation(ctx, tx, "dictionary"); err != nil {
		return result{}, err
	}
	changed, err := tx.ExecContext(ctx, `WITH RECURSIVE tree(id) AS (
 SELECT id FROM config_dictionaries WHERE namespace='delivery' AND id=$1
 UNION SELECT d.id FROM config_dictionaries d JOIN tree t ON d.parent_id=t.id WHERE d.namespace='delivery'
) DELETE FROM config_dictionaries WHERE namespace='delivery' AND id IN (SELECT id FROM tree)`, id)
	if err != nil {
		return result{}, err
	}
	n, err := changed.RowsAffected()
	if err == nil && n == 0 {
		return bad("数据不存在"), nil
	}
	return success(nil), err
}

func dictionaryLookup(ctx context.Context, tx *sql.Tx, key string) (string, error) {
	var value string
	err := tx.QueryRowContext(ctx, `SELECT coalesce(value,'') FROM config_dictionaries WHERE namespace='delivery' AND code=$1 ORDER BY id LIMIT 1`, key).Scan(&value)
	if err == sql.ErrNoRows || opaquePreparationValue(value) {
		return "", nil
	}
	return value, err
}
