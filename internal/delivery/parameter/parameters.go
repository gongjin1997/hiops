package parameter

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/specification"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
)

const ParameterPrefix = httpx.LegacyPrefix + "/model/api/deploy/parameter/version"
const parameterTable = "legacy_deploy_parameter_version"
const parameterSort = " ORDER BY last_updated_time DESC,id"

type service struct {
	wire.Service
}

var parameterFields = []wire.PreparationField{
	{Column: "id", Key: "id"}, {Column: "key_name", Key: "keyName"}, {Column: "key_value", Key: "keyValue"},
	{Column: "encrypt_tag", Key: "encryptTag"}, {Column: "parameter_type", Key: "parameterType"},
	{Column: "appid", Key: "appid"}, {Column: "mapping", Key: "mapping"}, {Column: "version_tag", Key: "versionTag"},
	{Column: "version_time", Key: "versionTime"}, {Column: "batch_id", Key: "batchId"},
	{Column: "created_by", Key: "createdBy"}, {Column: "created_time", Key: "createdTime"},
	{Column: "last_updated_by", Key: "lastUpdatedBy"}, {Column: "last_updated_time", Key: "lastUpdatedTime"},
	{Column: "description", Key: "description"},
}

var parameterColumns = []wire.Column{
	{Key: "keyName", Title: "变量名", Width: 24},
	{Key: "keyValue", Title: "变量值", Width: 32},
	{Key: "description", Title: "变量说明", Width: 24},
	{Key: "appid", Title: "APPID", Width: 35},
	{Key: "mapping", Title: "资源栈名称", Width: 32},
}

var ParameterColumns = parameterColumns

func RegisterDeliveryParameters(mux *http.ServeMux, base wire.Service, wrap func(http.Handler) http.Handler, opts wire.Options) {
	s := service{Service: base}
	wire.Mount(mux, wrap, ParameterPrefix, []wire.Route{
		{Method: "GET", Suffix: "", Body: false, Invoke: s.listParameters},
		{Method: "GET", Suffix: "/service/last", Body: false, Invoke: s.lastServiceParameters},
		{Method: "GET", Suffix: "/viewversion", Body: false, Invoke: s.parameterHistory},
		{Method: "POST", Suffix: "/create/project/service", Body: true, Invoke: s.saveOneParameter},
		{Method: "PUT", Suffix: "/update/project/service", Body: true, Invoke: s.saveOneParameter},
		{Method: "DELETE", Suffix: "/delete/project/service", Body: true, Invoke: s.deleteServiceParameter},
	}, base, opts.Storage)
	for _, kind := range []string{"service", "global"} {
		wire.MountExact(mux, wrap, "POST", ParameterPrefix+"/save/project/"+kind, func(w http.ResponseWriter, r *http.Request) {
			if strings.TrimSpace(r.URL.Query().Get("projectId")) == "" {
				wire.Write(w, r, wire.Bad("projectId不能为空"))
				return
			}
			raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
			if err != nil {
				wire.Write(w, r, wire.SystemError())
				return
			}
			data, problem := wire.ParseJSON(string(raw), '[')
			if problem != "" {
				wire.Write(w, r, wire.Bad(problem+"  请检查参数中的JSON类型参数"))
				return
			}
			values, _ := data.([]any)
			if len(values) > 5000 {
				wire.Write(w, r, wire.Bad("服务参数最多支持 5000 条"))
				return
			}
			rows := make([]wire.Object, len(values))
			for index, v := range values {
				rows[index] = wire.AsObject(v)
			}
			preparation.WriteTx(base, w, r, func(tx *sql.Tx) (wire.Result, error) {
				_, reason, err := s.saveParameterBatch(tx, r, kind, rows)
				if err != nil || reason != "" {
					return wire.Bad(reason), err
				}
				return wire.PreparationMessage("保存成功"), nil
			})
		})
	}
	wire.MountExact(mux, wrap, "GET", ParameterPrefix+"/service/last/excel", s.exportServiceParameters)
	preparation.RegisterBookImports(mux, base, wrap, opts, ParameterPrefix+"/service/last/excel/import", serviceParameterBookRows, s.saveParameterBook)
}

func parameterAliases(rows []wire.Object) []wire.Object {
	for _, row := range rows {
		if strings.HasPrefix(wire.Str(row["keyValue"]), wire.ProtectedGlobalPrefix) || wire.Str(row["encryptTag"]) == "1" {
			row["keyValue"] = wire.MaskedStorageKey
		}
		row["key"], row["value"] = row["keyName"], row["keyValue"]
	}
	return rows
}

func (s service) listParameters(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
	if raw := r.URL.Query().Get("versionTime"); raw != "" {
		if _, err := strconv.ParseInt(raw, 10, 64); err != nil {
			return wire.SystemError(), nil
		}
	}
	out, err := preparation.Paged(tx, r, parameterFields, parameterTable, parameterSort, []wire.PreparationField{
		{Column: "id=", Key: "id"}, {Column: "key_name=", Key: "keyName"},
		{Column: "parameter_type=", Key: "parameterType"}, {Column: "appid=", Key: "appid"},
		{Column: "mapping=", Key: "mapping"}, {Column: "version_tag=", Key: "versionTag"},
		{Column: "version_time=", Key: "versionTime"}, {Column: "batch_id=", Key: "batchId"},
		{Column: "key_name ~ ", Key: "keyword"},
	})
	if err == nil && out.Code == "200" {
		parameterAliases(out.Data.(wire.Object)["list"].([]wire.Object))
	}
	return out, err
}

func (s service) lastServiceParameters(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
	rows, err := preparation.Rows(r.Context(), tx, parameterFields, parameterTable, " WHERE parameter_type='service' AND version_tag='last'"+parameterSort)
	return wire.Success(parameterAliases(rows)), err
}

func (s service) parameterHistory(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
	id := r.URL.Query().Get("id")
	if strings.TrimSpace(id) == "" {
		return wire.Bad("id不能为空"), nil
	}
	ctx := r.Context()
	matches, err := preparation.Rows(ctx, tx, parameterFields, parameterTable, " WHERE id=$1", id)
	if err != nil {
		return wire.Result{}, err
	}
	if len(matches) == 0 {
		return wire.Bad("根据id查询不到记录"), nil
	}
	row := matches[0]
	where := " WHERE parameter_type=$1 AND key_name=$2"
	args := []any{row["parameterType"], row["keyName"]}
	if strings.EqualFold(wire.Str(row["parameterType"]), "service") {
		if mapping := wire.Str(row["mapping"]); mapping != "" {
			where += " AND mapping=$3"
			args = append(args, mapping)
		}
	} else if app := wire.Str(row["appid"]); app != "" {
		where += " AND appid=$3"
		args = append(args, app)
	}
	records, err := preparation.Rows(ctx, tx, parameterFields, parameterTable, where+parameterSort+" LIMIT 100", args...)
	if err != nil {
		return wire.Result{}, err
	}
	var current wire.Object
	history := make([]wire.Object, 0, len(records))
	for _, v := range records {
		if v["versionTag"] == "last" {
			current = v
		} else {
			history = append(history, v)
		}
	}
	if current != nil {
		history = append([]wire.Object{current}, history...)
	}
	return wire.Success(parameterAliases(history)), nil
}

func validateParameter(in wire.Object, update bool) string {
	id := wire.FieldRule{Key: "id", Label: "id", Max: 64}
	if update {
		id.Missing = "id不能为空"
	}
	return wire.CheckFields(in, id,
		wire.FieldRule{Key: "keyName", Label: "参数名", Missing: "参数名不能为空", PatternMessage: "参数名只能由只能由中文、英文、数字和._-组成", Max: 64, Pattern: wire.CJKIdentifier},
		wire.FieldRule{Key: "appid", Label: "所属应用", Missing: "", PatternMessage: "所属应用只能由只能由中文、英文、数字和._-组成", Max: 64, Pattern: wire.CJKIdentifier},
		wire.FieldRule{Key: "mapping", Label: "模板匹配", Missing: "模板匹配不能为空", PatternMessage: "模板匹配只能由只能由中文、英文、数字和._-组成", Max: 64, Pattern: wire.CJKIdentifier},
		wire.FieldRule{Key: "description", Label: "描述", Max: 255})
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

func (s service) saveOneParameter(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
	update := r.Method == http.MethodPut
	if reason := validateParameter(in, update); reason != "" {
		return wire.Bad(reason), nil
	}
	ctx := r.Context()
	if err := preparation.Lock(ctx, tx, "parameters"); err != nil {
		return wire.Result{}, err
	}
	id := wire.Str(in["id"])
	ids, err := parameterIDs(ctx, tx, "service", wire.Str(in["mapping"]), wire.Str(in["keyName"]))
	if err != nil {
		return wire.Result{}, err
	}
	if len(ids) > 1 {
		return wire.Bad(serviceParameterKey), nil
	}
	if len(ids) == 1 {
		if !update {
			return wire.Bad("新增" + serviceParameterKey), nil
		}
		if !strings.EqualFold(ids[0], id) {
			return wire.Bad("修改" + serviceParameterKey), nil
		}
	}
	rule, err := preparation.DictionaryLookup(ctx, tx, "parameter.version.encrypt.keyword")
	if err != nil {
		return wire.Result{}, err
	}
	if problem, err := s.protectParameter(ctx, tx, "service", id, rule, in); err != nil || problem != "" {
		return wire.Bad(problem), err
	}
	if update {
		return wire.Success(nil), putParameter(ctx, tx, "service", id, in, wire.Actor(r), true, false)
	}
	id, err = wire.NewID()
	if err != nil {
		return wire.Result{}, err
	}
	return wire.Success(id), putParameter(ctx, tx, "service", id, in, wire.Actor(r), false, false)
}

func putParameter(ctx context.Context, tx *sql.Tx, kind, id string, in wire.Object, user string, update, batch bool) error {
	now := time.Now().UnixMilli()
	var batchID, tag any
	if batch {
		batchID, tag = strconv.FormatInt(now, 10), "0"
	}
	if strings.HasPrefix(wire.Str(in["keyValue"]), wire.ProtectedGlobalPrefix) {
		tag = "1"
	}
	args := []any{id, wire.Str(in["keyName"]), preparation.Text(in["keyValue"]), kind, preparation.Text(in["appid"]), preparation.Text(in["mapping"]),
		now, batchID, tag, user, preparation.Text(in["description"])}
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

func (s service) deleteServiceParameter(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
	for _, k := range []string{"mapping", "keyName"} {
		if strings.TrimSpace(wire.Str(in[k])) == "" {
			return wire.Bad(k + "不能为空"), nil
		}
	}
	ctx := r.Context()
	if err := preparation.Lock(ctx, tx, "parameters"); err != nil {
		return wire.Result{}, err
	}
	ids, err := parameterIDs(ctx, tx, "service", wire.Str(in["mapping"]), wire.Str(in["keyName"]))
	if err != nil || len(ids) == 0 {
		return wire.PreparationMessage("删除成功"), err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM legacy_deploy_parameter_version WHERE id=$1`, ids[0])
	return wire.PreparationMessage("删除成功"), err
}

func (s service) saveParameterBatch(tx *sql.Tx, r *http.Request, kind string, rows []wire.Object) (int, string, error) {
	return s.saveParametersChanged(tx, r, kind, rows, strings.TrimSpace, nil)
}

func (s service) saveParametersChanged(tx *sql.Tx, r *http.Request, kind string, rows []wire.Object, trim func(string) string, changes *[]wire.Object) (int, string, error) {
	ctx := r.Context()
	if err := preparation.Lock(ctx, tx, "parameters"); err != nil {
		return 0, "", err
	}
	scopeKey := "mapping"
	if kind == "global" {
		scopeKey = "appid"
	}
	encryption, err := preparation.DictionaryLookup(ctx, tx, "parameter.version.encrypt.keyword")
	if err != nil {
		return 0, "", err
	}
	changed := 0
	for _, row := range rows {
		key, scope := wire.Str(row["keyName"]), wire.Str(row[scopeKey])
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
			id, err = wire.NewID()
			if err != nil {
				return 0, "", err
			}
		}
		if err := putParameter(ctx, tx, kind, id, row, wire.Actor(r), len(ids) == 1, true); err != nil {
			return 0, "", err
		}
		if changes != nil {
			change := wire.Object{"id": id, "mapping": row["mapping"], "keyName": key, "keyValue": row["keyValue"], "description": row["description"], "appid": row["appid"], "parameterType": kind}
			if strings.HasPrefix(wire.Str(change["keyValue"]), wire.ProtectedGlobalPrefix) {
				change["keyValue"] = wire.MaskedStorageKey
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
	return input != nil && wire.Str(input) == *stored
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

func SnapshotDeliveryParameters(ctx context.Context, tx *sql.Tx, project string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM legacy_deploy_parameter_version WHERE version_tag='project' AND batch_id=$1 AND parameter_type IN ('global','service')`, project); err != nil {
		return err
	}
	rows, err := preparation.Rows(ctx, tx, []wire.PreparationField{{Column: "id", Key: "id"}}, parameterTable, " WHERE version_tag='last' AND parameter_type IN ('global','service') ORDER BY id")
	if err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	for _, row := range rows {
		id, err := wire.NewID()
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
	if specification.HistoryTableExists(ctx, tx) && specification.V535Enabled(ctx, tx) {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+specification.HistoryTable+` WHERE project_id=$1 AND history_type='project'`, project); err != nil {
			return err
		}
		specIDs, err := tx.QueryContext(ctx, `SELECT id FROM `+specification.Table+` WHERE coalesce(nullif(enable_tag,''),'1')='1' ORDER BY id`)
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
			if err := specification.RecordHistory(ctx, tx, sid, project, "project", "system"); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s service) exportServiceParameters(w http.ResponseWriter, r *http.Request) {
	tx, err := s.DB.BeginTx(r.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		wire.Write(w, r, wire.DBError())
		return
	}
	defer tx.Rollback()
	where := " WHERE parameter_type='service' AND version_tag='last'"
	var args []any
	for _, f := range []wire.PreparationField{{Column: "mapping", Key: "mapping"}, {Column: "key_name", Key: "keyName"}} {
		if v := r.URL.Query().Get(f.Key); v != "" {
			args = append(args, v)
			where += fmt.Sprintf(" AND %s=$%d", f.Column, len(args))
		}
	}
	rows, err := preparation.Rows(r.Context(), tx, parameterFields, parameterTable, where+" ORDER BY mapping,key_name,id", args...)
	if err != nil {
		wire.Write(w, r, wire.DBError())
		return
	}
	if len(rows) == 0 {
		wire.Write(w, r, wire.Bad("导出服务参数出错：服务参数没有数据，不能导出"))
		return
	}
	preparation.SendBook(w, r, "serviceParameter", "serviceParameter", parameterColumns, parameterAliases(rows))
}

// StringUtil.isNullEmpty in the original service-parameter import uses Java
// String.trim, which strips only leading and trailing units up to U+0020.
func trimServiceParameterImport(value string) string {
	return strings.TrimFunc(value, func(r rune) bool { return r <= ' ' })
}

func uniqueServiceParameterRows(rows []wire.Object) []wire.Object {
	seen := make(map[string]struct{}, len(rows))
	accepted := make([]wire.Object, 0, len(rows))
	for _, row := range rows {
		mapping, name := wire.Str(row["mapping"]), wire.Str(row["keyName"])
		if trimServiceParameterImport(mapping) == "" || trimServiceParameterImport(name) == "" {
			continue
		}
		key := ServiceParameterDedupKey(mapping, name)
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		accepted = append(accepted, row)
	}
	return accepted
}

func (s service) saveParameterBook(tx *sql.Tx, r *http.Request, rows []wire.Object) (wire.Result, error) {
	accepted := uniqueServiceParameterRows(rows)
	if len(accepted) == 0 {
		return wire.PreparationMessage("导入成功，总共导入0个服务参数"), nil
	}
	changed, reason, err := s.saveParametersChanged(tx, r, "service", accepted, trimServiceParameterImport, nil)
	if reason != "" || err != nil {
		return wire.Bad(reason), err
	}
	return wire.PreparationMessage(fmt.Sprintf("导入成功，总共导入%d个服务参数，其中更改%d个", len(accepted), changed)), nil
}

func parameterCipherScope(kind string, data wire.Object) string {
	if kind == "global" {
		return wire.Str(data["appid"]) + "/" + wire.Str(data["keyName"])
	}
	return serviceParameterCipherScope(wire.Str(data["mapping"]), wire.Str(data["keyName"]))
}

func serviceParameterCipherScope(mapping, name string) string {
	return "service/" + mapping + "/" + name
}

// Keep a protected value in its original scope across directory exports, Excel
// round trips and retries. Rebind it when an authorized edit changes its key.
func (s service) protectParameter(ctx context.Context, tx *sql.Tx, kind, id, rule string, row wire.Object) (string, error) {
	incoming := wire.Str(row["keyValue"])
	scope := parameterCipherScope(kind, row)
	required := parameterRequiresCipher(rule, wire.Str(row["keyName"]))
	var prior, key, appid, mapping string
	if id != "" {
		err := tx.QueryRowContext(ctx, "SELECT coalesce(key_value,''),key_name,coalesce(appid,''),coalesce(mapping,'') FROM legacy_deploy_parameter_version WHERE id=$1 AND parameter_type=$2 AND version_tag='last'", id, kind).Scan(&prior, &key, &appid, &mapping)
		if err != nil && err != sql.ErrNoRows {
			return "", err
		}
	}
	known := strings.HasPrefix(prior, wire.ProtectedGlobalPrefix)
	if known {
		oldScope := parameterCipherScope(kind, wire.Object{"keyName": key, "appid": appid, "mapping": mapping})
		plain, problem := wire.VisibleParameterValue(prior, "1", oldScope, s.CredentialKey, true)
		if problem != "" {
			return problem, nil
		}
		if incoming == wire.MaskedStorageKey || row["keyValue"] == nil || incoming == prior {
			incoming = plain
		}
		if incoming == plain && oldScope == scope {
			row["keyValue"] = prior
			return "", nil
		}
	}
	if strings.HasPrefix(incoming, wire.ProtectedGlobalPrefix) {
		return "参数密文不能由客户端指定", nil
	}
	if !known && (!required || incoming == "" || wire.OpaquePreparationValue(incoming)) {
		return "", nil
	}
	raw, err := keyring.SealCredential(s.CredentialKey, scope, incoming)
	if err != nil {
		return "加密参数需要本地凭据密钥", nil
	}
	row["keyValue"] = wire.ProtectedGlobalPrefix + base64.RawStdEncoding.EncodeToString(raw)
	return "", nil
}
