package legacydelivery

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"io"
	"liveops/internal/legacyobject"
	"net/http"
	"strconv"
	"strings"
	"time"

	"liveops/internal/legacymodel"
)

const parameterTable = "legacy_deploy_parameter_version"
const parameterSort = " ORDER BY last_updated_time DESC,id"

var parameterFields = []preparationField{
	{"id", "id"}, {"key_name", "keyName"}, {"key_value", "keyValue"}, {"encrypt_tag", "encryptTag"}, {"parameter_type", "parameterType"},
	{"appid", "appid"}, {"mapping", "mapping"}, {"version_tag", "versionTag"}, {"version_time", "versionTime"}, {"batch_id", "batchId"},
	{"created_by", "createdBy"}, {"created_time", "createdTime"}, {"last_updated_by", "lastUpdatedBy"}, {"last_updated_time", "lastUpdatedTime"}, {"description", "description"},
}

var parameterColumns = []column{{key: "keyName", title: "变量名", width: 24}, {key: "keyValue", title: "变量值", width: 32},
	{key: "description", title: "变量说明", width: 24}, {key: "appid", title: "APPID", width: 35}, {key: "mapping", title: "资源栈名称", width: 32}}

func (s service) registerDeliveryParameters(mux *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options) {
	mount(mux, wrap, ParameterPrefix, []route{
		{"GET", "", false, s.listParameters}, {"GET", "/service/last", false, s.lastServiceParameters},
		{"GET", "/viewversion", false, s.parameterHistory}, {"POST", "/create/project/service", true, s.saveOneParameter},
		{"PUT", "/update/project/service", true, s.saveOneParameter}, {"DELETE", "/delete/project/service", true, s.deleteServiceParameter},
	}, s, opts.Storage)
	for _, kind := range []string{"service", "global"} {
		mountExact(mux, wrap, "POST", ParameterPrefix+"/save/project/"+kind, func(w http.ResponseWriter, r *http.Request) {
			if strings.TrimSpace(r.URL.Query().Get("projectId")) == "" {
				legacymodel.Write(w, r, bad("projectId不能为空"))
				return
			}
			raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
			if err != nil {
				legacymodel.Write(w, r, systemError())
				return
			}
			data, problem := legacymodel.ParseJSON(string(raw), '[')
			if problem != "" {
				legacymodel.Write(w, r, bad(problem+"  请检查参数中的JSON类型参数"))
				return
			}
			values, _ := data.([]any)
			if len(values) > 5000 {
				legacymodel.Write(w, r, bad("服务参数最多支持 5000 条"))
				return
			}
			rows := make([]object, len(values))
			for index, v := range values {
				rows[index] = asObject(v)
			}
			writePreparationTx(s, w, r, func(tx *sql.Tx) (result, error) {
				_, reason, err := s.saveParameterBatch(tx, r, kind, rows)
				if err != nil || reason != "" {
					return bad(reason), err
				}
				return preparationMessage("保存成功"), nil
			})
		})
	}
	mountExact(mux, wrap, "GET", ParameterPrefix+"/service/last/excel", s.exportServiceParameters)
	s.registerPreparationBookImports(mux, wrap, opts, ParameterPrefix+"/service/last/excel/import", serviceParameterBookRows, s.saveParameterBook)
}

func parameterAliases(rows []object) []object {
	for _, row := range rows {
		if strings.HasPrefix(str(row["keyValue"]), protectedGlobalPrefix) || str(row["encryptTag"]) == "1" {
			row["keyValue"] = maskedStorageKey
		}
		row["key"], row["value"] = row["keyName"], row["keyValue"]
	}
	return rows
}

func (s service) listParameters(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	if raw := r.URL.Query().Get("versionTime"); raw != "" {
		if _, err := strconv.ParseInt(raw, 10, 64); err != nil {
			return systemError(), nil
		}
	}
	out, err := pagedPreparation(tx, r, parameterFields, parameterTable, parameterSort, []preparationField{
		{"id=", "id"}, {"key_name=", "keyName"}, {"parameter_type=", "parameterType"}, {"appid=", "appid"}, {"mapping=", "mapping"},
		{"version_tag=", "versionTag"}, {"version_time=", "versionTime"}, {"batch_id=", "batchId"}, {"key_name ~ ", "keyword"},
	})
	if err == nil && out.Code == "200" {
		parameterAliases(out.Data.(object)["list"].([]object))
	}
	return out, err
}

func (s service) lastServiceParameters(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	rows, err := prepRows(r.Context(), tx, parameterFields, parameterTable, " WHERE parameter_type='service' AND version_tag='last'"+parameterSort)
	return success(parameterAliases(rows)), err
}

func (s service) parameterHistory(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	id := r.URL.Query().Get("id")
	if strings.TrimSpace(id) == "" {
		return bad("id不能为空"), nil
	}
	ctx := r.Context()
	matches, err := prepRows(ctx, tx, parameterFields, parameterTable, " WHERE id=$1", id)
	if err != nil {
		return result{}, err
	}
	if len(matches) == 0 {
		return bad("根据id查询不到记录"), nil
	}
	row := matches[0]
	where := " WHERE parameter_type=$1 AND key_name=$2"
	args := []any{row["parameterType"], row["keyName"]}
	if strings.EqualFold(str(row["parameterType"]), "service") {
		if mapping := str(row["mapping"]); mapping != "" {
			where += " AND mapping=$3"
			args = append(args, mapping)
		}
	} else if app := str(row["appid"]); app != "" {
		where += " AND appid=$3"
		args = append(args, app)
	}
	records, err := prepRows(ctx, tx, parameterFields, parameterTable, where+parameterSort+" LIMIT 100", args...)
	if err != nil {
		return result{}, err
	}
	var current object
	history := make([]object, 0, len(records))
	for _, v := range records {
		if v["versionTag"] == "last" {
			current = v
		} else {
			history = append(history, v)
		}
	}
	if current != nil {
		history = append([]object{current}, history...)
	}
	return success(parameterAliases(history)), nil
}

func validateParameter(in object, update bool) string {
	id := fieldRule{key: "id", label: "id", max: 64}
	if update {
		id.missing = "id不能为空"
	}
	return checkFields(in, id, fieldRule{"keyName", "参数名", "参数名不能为空", "参数名只能由只能由中文、英文、数字和._-组成", 64, cjkIdentifier},
		fieldRule{"appid", "所属应用", "", "所属应用只能由只能由中文、英文、数字和._-组成", 64, cjkIdentifier},
		fieldRule{"mapping", "模板匹配", "模板匹配不能为空", "模板匹配只能由只能由中文、英文、数字和._-组成", 64, cjkIdentifier}, fieldRule{key: "description", label: "描述", max: 255})
}

func parameterIDs(ctx context.Context, tx *sql.Tx, kind, scope, key string) ([]string, error) {
	column := "mapping"
	if kind == "global" {
		column = "appid"
	}
	rows, err := tx.QueryContext(ctx, "SELECT id FROM legacy_deploy_parameter_version WHERE parameter_type=$1 AND version_tag='last' AND "+column+"=$2 AND key_name=$3 ORDER BY last_updated_time DESC,id LIMIT 2", kind, scope, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

const serviceParameterKey = "关键字（资源栈名称+变量名）重复"

func (s service) saveOneParameter(tx *sql.Tx, r *http.Request, in object) (result, error) {
	update := r.Method == http.MethodPut
	if reason := validateParameter(in, update); reason != "" {
		return bad(reason), nil
	}
	ctx := r.Context()
	if err := lockPreparation(ctx, tx, "parameters"); err != nil {
		return result{}, err
	}
	id := str(in["id"])
	ids, err := parameterIDs(ctx, tx, "service", str(in["mapping"]), str(in["keyName"]))
	if err != nil {
		return result{}, err
	}
	if len(ids) > 1 {
		return bad(serviceParameterKey), nil
	}
	if len(ids) == 1 {
		if !update {
			return bad("新增" + serviceParameterKey), nil
		}
		if !strings.EqualFold(ids[0], id) {
			return bad("修改" + serviceParameterKey), nil
		}
	}
	rule, err := dictionaryLookup(ctx, tx, "parameter.version.encrypt.keyword")
	if err != nil {
		return result{}, err
	}
	if problem, err := s.protectParameter(ctx, tx, "service", id, rule, in); err != nil || problem != "" {
		return bad(problem), err
	}
	if update {
		return success(nil), putParameter(ctx, tx, "service", id, in, actor(r), true, false)
	}
	id, err = legacymodel.NewID()
	if err != nil {
		return result{}, err
	}
	return success(id), putParameter(ctx, tx, "service", id, in, actor(r), false, false)
}

func putParameter(ctx context.Context, tx *sql.Tx, kind, id string, in object, user string, update, batch bool) error {
	now := time.Now().UnixMilli()
	var batchID, tag any
	if batch {
		batchID, tag = strconv.FormatInt(now, 10), "0"
	}
	if strings.HasPrefix(str(in["keyValue"]), protectedGlobalPrefix) {
		tag = "1"
	}
	args := []any{id, str(in["keyName"]), preparationText(in["keyValue"]), kind, preparationText(in["appid"]), preparationText(in["mapping"]),
		now, batchID, tag, user, preparationText(in["description"])}
	if update {
		_, err := tx.ExecContext(ctx, `UPDATE legacy_deploy_parameter_version SET key_name=$2,key_value=coalesce($3,key_value),
appid=coalesce(nullif($5,''),appid),mapping=coalesce(nullif($6,''),mapping),version_time=$7,batch_id=coalesce($8,batch_id),
encrypt_tag=coalesce($9,encrypt_tag),last_updated_by=coalesce(nullif($10,''),last_updated_by),last_updated_time=clock_timestamp(),
description=coalesce($11,description) WHERE id=$1 AND parameter_type=$4 AND version_tag='last'`, args...)
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO legacy_deploy_parameter_version(id,key_name,key_value,parameter_type,appid,mapping,version_tag,
version_time,batch_id,encrypt_tag,created_by,created_time,last_updated_by,last_updated_time,description)
VALUES($1,$2,$3,$4,$5,$6,'last',$7,$8,$9,$10,clock_timestamp(),$10,clock_timestamp(),$11)`, args...)
	return err
}

func (s service) deleteServiceParameter(tx *sql.Tx, r *http.Request, in object) (result, error) {
	for _, k := range []string{"mapping", "keyName"} {
		if strings.TrimSpace(str(in[k])) == "" {
			return bad(k + "不能为空"), nil
		}
	}
	ctx := r.Context()
	if err := lockPreparation(ctx, tx, "parameters"); err != nil {
		return result{}, err
	}
	ids, err := parameterIDs(ctx, tx, "service", str(in["mapping"]), str(in["keyName"]))
	if err != nil || len(ids) == 0 {
		return preparationMessage("删除成功"), err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM legacy_deploy_parameter_version WHERE id=$1`, ids[0])
	return preparationMessage("删除成功"), err
}

func (s service) saveParameterBatch(tx *sql.Tx, r *http.Request, kind string, rows []object) (int, string, error) {
	return s.saveParametersChanged(tx, r, kind, rows, strings.TrimSpace, nil)
}
func (s service) saveParametersChanged(tx *sql.Tx, r *http.Request, kind string, rows []object, trim func(string) string, changes *[]object) (int, string, error) {
	ctx := r.Context()
	if err := lockPreparation(ctx, tx, "parameters"); err != nil {
		return 0, "", err
	}
	scopeKey := "mapping"
	if kind == "global" {
		scopeKey = "appid"
	}
	encryption, err := dictionaryLookup(ctx, tx, "parameter.version.encrypt.keyword")
	if err != nil {
		return 0, "", err
	}
	changed := 0
	for _, row := range rows {
		key, scope := str(row["keyName"]), str(row[scopeKey])
		if trim(key) == "" {
			return 0, "keyName不能为空", nil
		}
		if trim(scope) == "" {
			return 0, scopeKey + "不能为空", nil
		}
		ids, err := parameterIDs(ctx, tx, kind, scope, key)
		if err != nil {
			return 0, "", err
		}
		if len(ids) > 1 {
			return 0, serviceParameterKey, nil
		}
		if row["keyValue"] == nil {
			row["keyValue"] = ""
		}
		id := ""
		if len(ids) == 1 {
			id = ids[0]
		}
		if problem, err := s.protectParameter(ctx, tx, kind, id, encryption, row); err != nil || problem != "" {
			return 0, problem, err
		}
		if len(ids) == 1 {
			var val, desc, appid, mapping *string
			if err := tx.QueryRowContext(ctx, `SELECT key_value,description,appid,mapping FROM legacy_deploy_parameter_version WHERE id=$1`, id).Scan(&val, &desc, &appid, &mapping); err != nil {
				return 0, "", err
			}
			if sameParameterText(row["keyValue"], val) && sameParameterText(row["description"], desc) && sameParameterText(row["appid"], appid) && sameParameterText(row["mapping"], mapping) {
				continue
			}
			if sameParameterText(row["keyValue"], val) && !sameParameterText(row["description"], desc) && row["description"] == nil {
				row["description"] = ""
			}
		} else {
			id, err = legacymodel.NewID()
			if err != nil {
				return 0, "", err
			}
		}
		if err := putParameter(ctx, tx, kind, id, row, actor(r), len(ids) == 1, true); err != nil {
			return 0, "", err
		}
		if changes != nil {
			change := object{"id": id, "mapping": row["mapping"], "keyName": key, "keyValue": row["keyValue"], "description": row["description"], "appid": row["appid"], "parameterType": kind}
			if strings.HasPrefix(str(change["keyValue"]), protectedGlobalPrefix) {
				change["keyValue"] = maskedStorageKey
			}
			*changes = append(*changes, change)
		}
		changed++
	}
	return changed, "", nil
}

func sameParameterText(input any, stored *string) bool {
	if stored == nil {
		return input == nil
	}
	return input != nil && str(input) == *stored
}

func parameterRequiresCipher(rule, key string) bool {
	switch strings.ToLower(rule) {
	case "", "false", "no":
		return false
	case "all", "true", "yes":
		return true
	}
	for _, text := range strings.Split(strings.ToLower(rule), ",") {
		if text != "" && strings.Contains(strings.ToLower(key), text) {
			return true
		}
	}
	return false
}

func snapshotDeliveryParameters(ctx context.Context, tx *sql.Tx, project string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM legacy_deploy_parameter_version WHERE version_tag='project' AND batch_id=$1 AND parameter_type IN ('global','service')`, project); err != nil {
		return err
	}
	rows, err := prepRows(ctx, tx, []preparationField{{"id", "id"}}, parameterTable, " WHERE version_tag='last' AND parameter_type IN ('global','service') ORDER BY id")
	if err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	for _, row := range rows {
		id, err := legacymodel.NewID()
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO legacy_deploy_parameter_version(id,key_name,key_value,encrypt_tag,parameter_type,appid,mapping,version_tag,
version_time,batch_id,created_by,created_time,last_updated_by,last_updated_time,description)
SELECT $1,key_name,key_value,encrypt_tag,parameter_type,appid,mapping,'project',$2,$3,created_by,created_time,last_updated_by,last_updated_time,description
FROM legacy_deploy_parameter_version WHERE id=$4`, id, now, project, row["id"]); err != nil {
			return err
		}
	}
	// Java 535 ParameterVersionRunner.saveHistory(projectId): snapshot active specs with history_type='project'.
	if specHistoryTableExists(ctx, tx) && specV535Enabled(ctx, tx) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+specificationHistoryTable+` WHERE project_id=$1 AND history_type='project'`, project); err != nil {
			return err
		}
		specIDs, err := tx.QueryContext(ctx, `SELECT id FROM `+specificationTable+` WHERE coalesce(nullif(enable_tag,''),'1')='1' ORDER BY id`)
		if err != nil {
			return err
		}
		var ids []string
		for specIDs.Next() {
			var sid string
			if err := specIDs.Scan(&sid); err != nil {
				specIDs.Close()
				return err
			}
			ids = append(ids, sid)
		}
		specIDs.Close()
		if err := specIDs.Err(); err != nil {
			return err
		}
		for _, sid := range ids {
			if err := recordSpecificationHistory(ctx, tx, sid, project, "project", "system"); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s service) exportServiceParameters(w http.ResponseWriter, r *http.Request) {
	tx, err := s.db.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		legacymodel.Write(w, r, dbError())
		return
	}
	defer tx.Rollback()
	where := " WHERE parameter_type='service' AND version_tag='last'"
	var args []any
	for _, f := range []preparationField{{"mapping", "mapping"}, {"key_name", "keyName"}} {
		if v := r.URL.Query().Get(f.key); v != "" {
			args = append(args, v)
			where += fmt.Sprintf(" AND %s=$%d", f.column, len(args))
		}
	}
	rows, err := prepRows(r.Context(), tx, parameterFields, parameterTable, where+" ORDER BY mapping,key_name,id", args...)
	if err != nil {
		legacymodel.Write(w, r, dbError())
		return
	}
	if len(rows) == 0 {
		legacymodel.Write(w, r, bad("导出服务参数出错：服务参数没有数据，不能导出"))
		return
	}
	sendPreparationBook(w, r, "serviceParameter", "serviceParameter", parameterColumns, parameterAliases(rows))
}

// StringUtil.isNullEmpty in the original service-parameter import uses Java
// String.trim, which strips only leading and trailing units up to U+0020.
func trimServiceParameterImport(value string) string {
	return strings.TrimFunc(value, func(r rune) bool { return r <= ' ' })
}

func uniqueServiceParameterRows(rows []object) []object {
	seen := make(map[string]struct{}, len(rows))
	accepted := make([]object, 0, len(rows))
	for _, row := range rows {
		mapping, name := str(row["mapping"]), str(row["keyName"])
		if trimServiceParameterImport(mapping) == "" || trimServiceParameterImport(name) == "" {
			continue
		}
		key := serviceParameterDedupKey(mapping, name)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		accepted = append(accepted, row)
	}
	return accepted
}

func (s service) saveParameterBook(tx *sql.Tx, r *http.Request, rows []object) (result, error) {
	accepted := uniqueServiceParameterRows(rows)
	if len(accepted) == 0 {
		return preparationMessage("导入成功，总共导入0个服务参数"), nil
	}
	changed, reason, err := s.saveParametersChanged(tx, r, "service", accepted, trimServiceParameterImport, nil)
	if reason != "" || err != nil {
		return bad(reason), err
	}
	return preparationMessage(fmt.Sprintf("导入成功，总共导入%d个服务参数，其中更改%d个", len(accepted), changed)), nil
}

func preparationMessage(message string) result {
	return result{Code: "200", Data: []any{}, Message: message}
}

func parameterCipherScope(kind string, data object) string {
	if kind == "global" {
		return str(data["appid"]) + "/" + str(data["keyName"])
	}
	return serviceParameterCipherScope(str(data["mapping"]), str(data["keyName"]))
}

func serviceParameterCipherScope(mapping, name string) string {
	return "service/" + mapping + "/" + name
}

// Keep a protected value in its original scope across directory exports, Excel
// round trips and retries. Rebind it when an authorized edit changes its key.
func (s service) protectParameter(ctx context.Context, tx *sql.Tx, kind, id, rule string, row object) (string, error) {
	incoming := str(row["keyValue"])
	scope := parameterCipherScope(kind, row)
	required := parameterRequiresCipher(rule, str(row["keyName"]))
	var prior, key, appid, mapping string
	if id != "" {
		err := tx.QueryRowContext(ctx, "SELECT coalesce(key_value,''),key_name,coalesce(appid,''),coalesce(mapping,'') FROM legacy_deploy_parameter_version WHERE id=$1 AND parameter_type=$2 AND version_tag='last'", id, kind).Scan(&prior, &key, &appid, &mapping)
		if err != nil && err != sql.ErrNoRows {
			return "", err
		}
	}
	known := strings.HasPrefix(prior, protectedGlobalPrefix)
	if known {
		oldScope := parameterCipherScope(kind, object{"keyName": key, "appid": appid, "mapping": mapping})
		plain, problem := visibleParameterValue(prior, "1", oldScope, s.credentialKey, true)
		if problem != "" {
			return problem, nil
		}
		if incoming == maskedStorageKey || row["keyValue"] == nil || incoming == prior {
			incoming = plain
		}
		if incoming == plain && oldScope == scope {
			row["keyValue"] = prior
			return "", nil
		}
	}
	if strings.HasPrefix(incoming, protectedGlobalPrefix) {
		return "参数密文不能由客户端指定", nil
	}
	if !known && (!required || incoming == "" || opaquePreparationValue(incoming)) {
		return "", nil
	}
	raw, err := legacyobject.SealCredential(s.credentialKey, scope, incoming)
	if err != nil {
		return "加密参数需要本地凭据密钥", nil
	}
	row["keyValue"] = protectedGlobalPrefix + base64.RawStdEncoding.EncodeToString(raw)
	return "", nil
}
