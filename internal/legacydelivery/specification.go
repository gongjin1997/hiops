package legacydelivery

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"liveops/internal/legacymodel"
)

//go:embed specification_index.sql
var SpecificationSchema string

const SpecificationPrefix = "/liveops/model/api/deploy/service/specification"
const specificationTable = "legacy_deploy_service_specification"
const specificationSelect = `SELECT id,service_name,app_id,template_match,parameter_name,cpu_apply,cpu_limit,
 memory_apply,memory_limit,node_apply,description,created_by,created_time,last_updated_by,last_updated_time FROM ` + specificationTable

const specificationSelectV535 = `SELECT id,service_name,app_id,template_match,parameter_name,cpu_apply,cpu_limit,
 memory_apply,memory_limit,node_apply,description,created_by,created_time,last_updated_by,last_updated_time,
 coalesce(enable_tag,'1'),coalesce(specification_type,'默认规格') FROM ` + specificationTable

type specificationGroup struct {
	service     string
	application sql.NullString
	template    sql.NullString
}

type specificationRow struct {
	specificationGroup
	id, parameter, cpu, cpuLimit, memory, memoryLimit string
	nodes                                             int64
	description, creator, editor                      sql.NullString
	created, edited                                   *time.Time
	enableTag, specType                               string
}

func specificationRows(ctx context.Context, tx *sql.Tx, suffix string, args ...any) ([]specificationRow, error) {
	v535 := specV535Enabled(ctx, tx)
	query := specificationSelect + suffix
	if v535 {
		query = specificationSelectV535 + suffix
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []specificationRow{}
	for rows.Next() {
		var row specificationRow
		if v535 {
			if err := rows.Scan(&row.id, &row.service, &row.application, &row.template, &row.parameter, &row.cpu, &row.cpuLimit,
				&row.memory, &row.memoryLimit, &row.nodes, &row.description, &row.creator, &row.created, &row.editor, &row.edited,
				&row.enableTag, &row.specType); err != nil {
				return nil, err
			}
		} else {
			if err := rows.Scan(&row.id, &row.service, &row.application, &row.template, &row.parameter, &row.cpu, &row.cpuLimit,
				&row.memory, &row.memoryLimit, &row.nodes, &row.description, &row.creator, &row.created, &row.editor, &row.edited); err != nil {
				return nil, err
			}
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (row specificationRow) payload() object {
	out := object{
		"id": row.id, "serviceName": row.service, "appId": row.application.String, "templateMatch": row.template.String,
		"parameterName": row.parameter, "cpuApply": row.cpu, "cpuLimit": row.cpuLimit, "memoryApply": row.memory,
		"memoryLimit": row.memoryLimit, "nodeApply": row.nodes, "description": row.description.String,
		"createdBy": row.creator.String, "createdTime": date(row.created), "lastUpdatedBy": row.editor.String, "lastUpdatedTime": date(row.edited),
	}
	if row.enableTag != "" {
		out["enableTag"] = row.enableTag
	}
	if row.specType != "" {
		out["specificationType"] = row.specType
	}
	return out
}

func (s service) registerSpecification(mux *http.ServeMux, wrap func(http.Handler) http.Handler, opts Options) {
	mount(mux, wrap, SpecificationPrefix, []route{
		{"GET", "", false, s.listSpecifications}, {"POST", "", true, s.saveSpecification},
		{"PUT", "", true, s.saveSpecification}, {"DELETE", "", false, s.deleteSpecification},
	}, s, opts.Storage)
	mountExact(mux, wrap, http.MethodPost, SpecificationPrefix+"/view", s.viewSpecifications)
	s.registerSpecificationBooks(mux, wrap, opts)
	s.registerSpecificationV535(mux, wrap, opts)
}

func (s service) listSpecifications(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	q := r.URL.Query()
	where := " WHERE true"
	var args []any
	v535 := specV535Enabled(r.Context(), tx)
	fields := []preparationField{{"id", "id"}, {"service_name", "serviceName"}, {"template_match", "templateMatch"}, {"parameter_name", "parameterName"}}
	if v535 {
		fields = append(fields, preparationField{"enable_tag", "enableTag"}, preparationField{"specification_type", "specificationType"})
	}
	for _, f := range fields {
		if value := strings.Join(q[f.key], ","); value != "" {
			args = append(args, value)
			where += fmt.Sprintf(" AND %s=$%d", f.column, len(args))
		}
	}
	if keyword := strings.Join(q["keyword"], ","); keyword != "" {
		args = append(args, keyword)
		where += fmt.Sprintf(" AND (service_name ~ $%[1]d OR app_id ~ $%[1]d OR template_match ~ $%[1]d OR parameter_name ~ $%[1]d)", len(args))
	}
	rows, err := specificationRows(r.Context(), tx, where+" ORDER BY service_name,app_id,template_match,last_updated_time DESC,id", args...)
	if err != nil {
		return result{}, err
	}
	sums, valid := specificationTotals(rows)
	if !valid {
		return systemError(), nil
	}
	if v535 && len(sums) > 0 {
		if typeMap, err := specTypeListByTemplate(r.Context(), tx); err == nil {
			for _, sum := range sums {
				tm := str(sum["templateMatch"])
				if types := typeMap[tm]; len(types) > 0 {
					sum["specificationTypeList"] = types
				}
			}
		}
	}
	list := make([]object, 0, len(rows))
	for _, row := range rows {
		list = append(list, row.payload())
	}
	return success(object{"list": list, "sum": sums}), nil
}

func (s service) saveSpecification(tx *sql.Tx, r *http.Request, in object) (result, error) {
	update := r.Method == http.MethodPut
	if failure, ok := validateSpecificationJSON(in, update); !ok {
		return failure, nil
	}
	ctx := r.Context()
	if err := lockCatalog(ctx, tx); err != nil {
		return result{}, err
	}
	id := ""
	if update {
		id = str(in["id"])
	}
	if reason, err := checkSpecificationKey(ctx, tx, in, id); reason != "" || err != nil {
		return bad(reason), err
	}
	if update {
		if err := persistSpecification(ctx, tx, id, actor(r), in, true); err != nil {
			return result{}, err
		}
		if err := recordSpecificationHistory(ctx, tx, id, "", "update", actor(r)); err != nil {
			return result{}, err
		}
		return success(nil), nil
	}
	id, err := legacymodel.NewID()
	if err != nil {
		return systemError(), nil
	}
	if err := persistSpecification(ctx, tx, id, actor(r), in, false); err != nil {
		return result{}, err
	}
	if err := recordSpecificationHistory(ctx, tx, id, "", "add", actor(r)); err != nil {
		return result{}, err
	}
	if specV535Enabled(ctx, tx) {
		if err := noticeCreateSpecification(ctx, tx, actor(r), in); err != nil {
			return result{}, err
		}
	}
	return success(id), nil
}

func noticeCreateSpecification(ctx context.Context, tx *sql.Tx, operator string, in object) error {
	tm := str(in["templateMatch"])
	if tm == "" {
		return nil
	}
	inputSpecType := strings.TrimSpace(str(in["specificationType"]))
	if inputSpecType == "" {
		inputSpecType = defaultSpecificationType
	}
	typeRows, err := tx.QueryContext(ctx, `SELECT DISTINCT coalesce(nullif(specification_type,''),'默认规格') FROM `+specificationTable+` WHERE template_match=$1`, tm)
	if err != nil {
		return err
	}
	var otherTypes []string
	for typeRows.Next() {
		var st string
		if err := typeRows.Scan(&st); err != nil {
			typeRows.Close()
			return err
		}
		if st != "" && st != inputSpecType {
			otherTypes = append(otherTypes, st)
		}
	}
	typeRows.Close()
	if err := typeRows.Err(); err != nil {
		return err
	}
	for _, st := range otherTypes {
		key := append(specificationKey(in), st)
		_, count, err := matchingSpecification(ctx, tx, key)
		if err != nil {
			return err
		}
		if count > 0 {
			continue
		}
		clone := object{}
		for k, v := range in {
			clone[k] = v
		}
		clone["specificationType"] = st
		clone["enableTag"] = "0"
		cloneID, err := legacymodel.NewID()
		if err != nil {
			return err
		}
		if err := persistSpecification(ctx, tx, cloneID, operator, clone, false); err != nil {
			return err
		}
		if err := recordSpecificationHistory(ctx, tx, cloneID, "", "add", operator); err != nil {
			return err
		}
	}
	return nil
}

func (s service) deleteSpecification(tx *sql.Tx, r *http.Request, _ object) (result, error) {
	id := r.URL.Query().Get("id")
	if strings.TrimSpace(id) == "" {
		return missingID(), nil
	}
	ctx := r.Context()
	if err := lockCatalog(ctx, tx); err != nil {
		return result{}, err
	}
	if specV535Enabled(ctx, tx) {
		var svcName, appID, tm, paramName, enableTag string
		err := tx.QueryRowContext(ctx, `SELECT service_name,app_id,template_match,parameter_name,coalesce(nullif(enable_tag,''),'1')
 FROM `+specificationTable+` WHERE id=$1`, id).Scan(&svcName, &appID, &tm, &paramName, &enableTag)
		if err == sql.ErrNoRows {
			return success(nil), nil
		}
		if err != nil {
			return result{}, err
		}
		if enableTag == "1" {
			var enabledCount int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM `+specificationTable+`
 WHERE service_name=$1 AND app_id=$2 AND template_match=$3 AND coalesce(nullif(enable_tag,''),'1')='1'`,
				svcName, appID, tm).Scan(&enabledCount); err != nil {
				return result{}, err
			}
			if enabledCount <= 1 {
				return bad("生效规格只剩下一条数据，不能删除"), nil
			}
		}
		// DeploySpecificationNoticeUtil.deleteNotice: cascade delete matching parameter across all specificationTypes.
		rows, err := tx.QueryContext(ctx, `SELECT id FROM `+specificationTable+`
 WHERE service_name=$1 AND app_id=$2 AND template_match=$3 AND parameter_name=$4`, svcName, appID, tm, paramName)
		if err != nil {
			return result{}, err
		}
		var deleteIDs []string
		for rows.Next() {
			var did string
			if err := rows.Scan(&did); err != nil {
				rows.Close()
				return result{}, err
			}
			deleteIDs = append(deleteIDs, did)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return result{}, err
		}
		for _, did := range deleteIDs {
			if err := recordSpecificationHistory(ctx, tx, did, "", "delete", actor(r)); err != nil {
				return result{}, err
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+specificationTable+" WHERE id=$1", did); err != nil {
				return result{}, err
			}
		}
		return success(nil), nil
	}
	if err := recordSpecificationHistory(ctx, tx, id, "", "delete", actor(r)); err != nil {
		return result{}, err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM "+specificationTable+" WHERE id=$1", id)
	return success(nil), err
}

const duplicateSpecification = "关键字（服务名称+APPID+资源栈名称+变量名）重复"

func specificationKey(in object) []any {
	return []any{str(in["serviceName"]), str(in["appId"]), str(in["templateMatch"]), str(in["parameterName"])}
}

func matchingSpecification(ctx context.Context, tx *sql.Tx, key []any) (string, int, error) {
	var count int
	var id string
	if specV535Enabled(ctx, tx) && len(key) == 5 {
		err := tx.QueryRowContext(ctx, `SELECT coalesce(min(id), ''),count(*) FROM `+specificationTable+
			` WHERE service_name=$1 AND app_id=$2 AND template_match=$3 AND parameter_name=$4 AND coalesce(nullif(specification_type,''),'默认规格')=$5`, key...).Scan(&id, &count)
		return id, count, err
	}
	err := tx.QueryRowContext(ctx, `SELECT coalesce(min(id), ''),count(*) FROM `+specificationTable+
		` WHERE service_name=$1 AND app_id=$2 AND template_match=$3 AND parameter_name=$4`, key[:4]...).Scan(&id, &count)
	return id, count, err
}

func checkSpecificationKey(ctx context.Context, tx *sql.Tx, in object, id string) (string, error) {
	key := specificationKey(in)
	if reason, err := checkSpecificationCatalog(ctx, tx, key); reason != "" || err != nil {
		return reason, err
	}
	if specV535Enabled(ctx, tx) {
		specType := strings.TrimSpace(str(in["specificationType"]))
		if specType == "" {
			specType = defaultSpecificationType
		}
		key = append(key, specType)
	}
	match, count, err := matchingSpecification(ctx, tx, key)
	if err != nil {
		return "", err
	}
	if count > 1 || count == 1 && (id == "" || !strings.EqualFold(match, id)) {
		return duplicateSpecification, nil
	}
	return "", nil
}

func checkSpecificationCatalog(ctx context.Context, tx *sql.Tx, key []any) (string, error) {
	var found bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+catalogTable+
		` WHERE service_name=$1 AND app_id=$2 AND template_match=$3)`, key[:3]...).Scan(&found); err != nil {
		return "", err
	}
	if !found {
		return "对应服务列表记录不存在", nil
	}
	return "", nil
}

func persistSpecification(ctx context.Context, tx *sql.Tx, id, operator string, in object, update bool) error {
	values := []any{id, operator}
	values = append(values, specificationKey(in)...)
	for _, k := range []string{"cpuApply", "cpuLimit", "memoryApply", "memoryLimit"} {
		values = append(values, str(in[k]))
	}
	values = append(values, in["nodeApply"], preparationText(in["description"]))
	if specV535Enabled(ctx, tx) {
		specType := strings.TrimSpace(str(in["specificationType"]))
		if specType == "" {
			specType = defaultSpecificationType
		}
		enableTag := strings.TrimSpace(str(in["enableTag"]))
		if enableTag == "" {
			enableTag = "1"
		}
		if update {
			values = append(values, specType)
			_, err := tx.ExecContext(ctx, `UPDATE `+specificationTable+` SET service_name=$3,app_id=$4,template_match=$5,
 parameter_name=$6,cpu_apply=$7,cpu_limit=$8,memory_apply=$9,memory_limit=$10,node_apply=$11,
 last_updated_by=coalesce(nullif($2,''),last_updated_by),last_updated_time=clock_timestamp(),description=coalesce($12,description),
 specification_type=coalesce(nullif($13,''),specification_type) WHERE id=$1`, values...)
			return err
		}
		values = append(values, enableTag, specType)
		_, err := tx.ExecContext(ctx, `INSERT INTO `+specificationTable+` (id,created_by,last_updated_by,service_name,app_id,template_match,
 parameter_name,cpu_apply,cpu_limit,memory_apply,memory_limit,node_apply,description,enable_tag,specification_type,created_time,last_updated_time)
 VALUES($1,$2,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,clock_timestamp(),clock_timestamp())`, values...)
		return err
	}
	if update {
		_, err := tx.ExecContext(ctx, `UPDATE `+specificationTable+` SET service_name=$3,app_id=$4,template_match=$5,
 parameter_name=$6,cpu_apply=$7,cpu_limit=$8,memory_apply=$9,memory_limit=$10,node_apply=$11,
 last_updated_by=coalesce(nullif($2,''),last_updated_by),last_updated_time=clock_timestamp(),description=coalesce($12,description) WHERE id=$1`, values...)
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO `+specificationTable+` (id,created_by,last_updated_by,service_name,app_id,template_match,
 parameter_name,cpu_apply,cpu_limit,memory_apply,memory_limit,node_apply,description,created_time,last_updated_time)
 VALUES($1,$2,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,clock_timestamp(),clock_timestamp())`, values...)
	return err
}

func (s service) viewSpecifications(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, preparationBookLimit))
	if err != nil {
		legacymodel.Write(w, r, systemError())
		return
	}
	data, problem := legacymodel.ParseJSON(string(raw), '[')
	if problem != "" {
		legacymodel.Write(w, r, bad(problem+"  请检查参数中的JSON类型参数"))
		return
	}
	request, ok := data.([]any)
	if !ok {
		legacymodel.Write(w, r, result{Code: "201", Message: "api请求数据解析失败"})
		return
	}
	for _, value := range request {
		if entry := asObject(value); entry == nil {
			legacymodel.Write(w, r, bad("列表对象实体不能为空"))
			return
		} else if msg := missingSpecificationFields(entry, 3); msg != "" {
			legacymodel.Write(w, r, bad(msg))
			return
		}
	}
	if len(request) == 0 {
		legacymodel.Write(w, r, preparationMessage("查询成功"))
		return
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		legacymodel.Write(w, r, systemError())
		return
	}
	writePreparationTx(s, w, r, func(tx *sql.Tx) (result, error) {
		rows, err := specificationRows(r.Context(), tx, `
 JOIN jsonb_array_elements($1::jsonb) WITH ORDINALITY AS requested(v,position)
 ON service_name=v->>'serviceName' AND app_id=v->>'appId' AND template_match=v->>'templateMatch'
 AND (coalesce(v->>'parameterName','')='' OR parameter_name=v->>'parameterName')
 ORDER BY requested.position,parameter_name,id`, string(encoded))
		if err != nil {
			return result{}, err
		}
		values := make([]object, 0, len(rows)*5)
		for _, row := range rows {
			values = append(values, row.parameters()...)
		}
		return result{Code: "200", Message: "查询成功", Data: values}, nil
	})
}

var specificationParameterSuffixes = [...]string{"CPU", "CPULimit", "Memory", "MemoryLimit", "Replicas"}

func specificationParameterName(parameter, suffix string) string {
	return "spec@" + parameter + suffix
}

func (row specificationRow) parameters() []object {
	fieldValues := [len(specificationParameterSuffixes)]string{row.cpu, row.cpuLimit, row.memory, row.memoryLimit, strconv.FormatInt(row.nodes, 10)}
	values := make([]object, 0, len(specificationParameterSuffixes))
	for i, suffix := range specificationParameterSuffixes {
		values = append(values, object{"serviceName": row.service, "appId": row.application.String, "templateMatch": row.template.String,
			"parameterName": row.parameter, "specParameterName": specificationParameterName(row.parameter, suffix), "specParameterValue": fieldValues[i]})
	}
	return values
}
