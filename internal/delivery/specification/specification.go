package specification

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

	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
)

//go:embed specification_index.sql
var SpecificationSchema string

const SpecificationPrefix = httpx.LegacyPrefix + "/model/api/deploy/service/specification"
const Table = "legacy_deploy_service_specification"
const specificationSelect = `SELECT id,service_name,app_id,template_match,parameter_name,cpu_apply,cpu_limit,
 memory_apply,memory_limit,node_apply,description,created_by,created_time,last_updated_by,last_updated_time FROM ` + Table

const specificationSelectV535 = `SELECT id,service_name,app_id,template_match,parameter_name,cpu_apply,cpu_limit,
 memory_apply,memory_limit,node_apply,description,created_by,created_time,last_updated_by,last_updated_time,
 coalesce(enable_tag,'1'),coalesce(specification_type,'默认规格') FROM ` + Table

type service struct {
	wire.Service
}

type specificationGroup struct {
	service     string
	application sql.NullString
	template    sql.NullString
}

type Row struct {
	specificationGroup
	ID                                            string
	parameter, cpu, cpuLimit, memory, memoryLimit string
	nodes                                         int64
	description, creator, editor                  sql.NullString
	created, edited                               *time.Time
	enableTag, specType                           string
}

func Rows(ctx context.Context, tx *sql.Tx, suffix string, args ...any) ([]Row, error) {
	v535 := V535Enabled(ctx, tx)
	query := specificationSelect + suffix
	if v535 {
		query = specificationSelectV535 + suffix
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Row{}
	for rows.Next() {
		var row Row
		if v535 {
			if err := rows.Scan(&row.ID, &row.service, &row.application, &row.template, &row.parameter, &row.cpu, &row.cpuLimit,
				&row.memory, &row.memoryLimit, &row.nodes, &row.description, &row.creator, &row.created, &row.editor, &row.edited,
				&row.enableTag, &row.specType); err != nil {
				return nil, err
			}
		} else {
			if err := rows.Scan(&row.ID, &row.service, &row.application, &row.template, &row.parameter, &row.cpu, &row.cpuLimit,
				&row.memory, &row.memoryLimit, &row.nodes, &row.description, &row.creator, &row.created, &row.editor, &row.edited); err != nil {
				return nil, err
			}
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

func (row Row) payload() wire.Object {
	out := wire.Object{
		"id": row.ID, "serviceName": row.service, "appId": row.application.String, "templateMatch": row.template.String,
		"parameterName": row.parameter, "cpuApply": row.cpu, "cpuLimit": row.cpuLimit, "memoryApply": row.memory,
		"memoryLimit": row.memoryLimit, "nodeApply": row.nodes, "description": row.description.String,
		"createdBy": row.creator.String, "createdTime": wire.Date(row.created), "lastUpdatedBy": row.editor.String, "lastUpdatedTime": wire.Date(row.edited),
	}
	if row.enableTag != "" {
		out["enableTag"] = row.enableTag
	}
	if row.specType != "" {
		out["specificationType"] = row.specType
	}
	return out
}

func Register(mux *http.ServeMux, base wire.Service, wrap func(http.Handler) http.Handler, opts wire.Options) {
	s := service{Service: base}
	wire.Mount(mux, wrap, SpecificationPrefix, []wire.Route{
		{Method: "GET", Suffix: "", Body: false, Invoke: s.listSpecifications},
		{Method: "POST", Suffix: "", Body: true, Invoke: s.saveSpecification},
		{Method: "PUT", Suffix: "", Body: true, Invoke: s.saveSpecification},
		{Method: "DELETE", Suffix: "", Body: false, Invoke: s.deleteSpecification},
	}, base, opts.Storage)
	wire.MountExact(mux, wrap, http.MethodPost, SpecificationPrefix+"/view", s.viewSpecifications)
	s.registerSpecificationBooks(mux, wrap, opts)
	s.registerSpecificationV535(mux, wrap, opts)
}

func (s service) listSpecifications(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
	q := r.URL.Query()
	where := " WHERE true"
	var args []any
	v535 := V535Enabled(r.Context(), tx)
	fields := []wire.PreparationField{
		{Column: "id", Key: "id"}, {Column: "service_name", Key: "serviceName"},
		{Column: "template_match", Key: "templateMatch"}, {Column: "parameter_name", Key: "parameterName"},
	}
	if v535 {
		fields = append(fields,
			wire.PreparationField{Column: "enable_tag", Key: "enableTag"},
			wire.PreparationField{Column: "specification_type", Key: "specificationType"},
		)
	}
	for _, f := range fields {
		if value := strings.Join(q[f.Key], ","); value != "" {
			args = append(args, value)
			where += fmt.Sprintf(" AND %s=$%d", f.Column, len(args))
		}
	}
	if keyword := strings.Join(q["keyword"], ","); keyword != "" {
		args = append(args, keyword)
		where += fmt.Sprintf(" AND (service_name ~ $%[1]d OR app_id ~ $%[1]d OR template_match ~ $%[1]d OR parameter_name ~ $%[1]d)", len(args))
	}
	rows, err := Rows(r.Context(), tx, where+" ORDER BY service_name,app_id,template_match,last_updated_time DESC,id", args...)
	if err != nil {
		return wire.Result{}, err
	}
	sums, valid := specificationTotals(rows)
	if !valid {
		return wire.SystemError(), nil
	}
	if v535 && len(sums) > 0 {
		if typeMap, err := specTypeListByTemplate(r.Context(), tx); err == nil {
			for _, sum := range sums {
				tm := wire.Str(sum["templateMatch"])
				if types := typeMap[tm]; len(types) > 0 {
					sum["specificationTypeList"] = types
				}
			}
		}
	}
	list := make([]wire.Object, 0, len(rows))
	for _, row := range rows {
		list = append(list, row.payload())
	}
	return wire.Success(wire.Object{"list": list, "sum": sums}), nil
}

func (s service) saveSpecification(tx *sql.Tx, r *http.Request, in wire.Object) (wire.Result, error) {
	update := r.Method == http.MethodPut
	if failure, ok := validateSpecificationJSON(in, update); !ok {
		return failure, nil
	}
	ctx := r.Context()
	if err := preparation.LockCatalog(ctx, tx); err != nil {
		return wire.Result{}, err
	}
	id := ""
	if update {
		id = wire.Str(in["id"])
	}
	if reason, err := checkSpecificationKey(ctx, tx, in, id); reason != "" || err != nil {
		return wire.Bad(reason), err
	}
	if update {
		if err := persistSpecification(ctx, tx, id, wire.Actor(r), in, true); err != nil {
			return wire.Result{}, err
		}
		if err := RecordHistory(ctx, tx, id, "", "update", wire.Actor(r)); err != nil {
			return wire.Result{}, err
		}
		return wire.Success(nil), nil
	}
	id, err := wire.NewID()
	if err != nil {
		return wire.SystemError(), nil
	}
	if err := persistSpecification(ctx, tx, id, wire.Actor(r), in, false); err != nil {
		return wire.Result{}, err
	}
	if err := RecordHistory(ctx, tx, id, "", "add", wire.Actor(r)); err != nil {
		return wire.Result{}, err
	}
	if V535Enabled(ctx, tx) {
		if err := noticeCreateSpecification(ctx, tx, wire.Actor(r), in); err != nil {
			return wire.Result{}, err
		}
	}
	return wire.Success(id), nil
}

func noticeCreateSpecification(ctx context.Context, tx *sql.Tx, operator string, in wire.Object) error {
	tm := wire.Str(in["templateMatch"])
	if tm == "" {
		return nil
	}
	inputSpecType := strings.TrimSpace(wire.Str(in["specificationType"]))
	if inputSpecType == "" {
		inputSpecType = defaultSpecificationType
	}
	typeRows, err := tx.QueryContext(ctx, `SELECT DISTINCT coalesce(nullif(specification_type,''),'默认规格') FROM `+Table+` WHERE template_match=$1`, tm)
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
		clone := wire.Object{}
		for k, v := range in {
			clone[k] = v
		}
		clone["specificationType"] = st
		clone["enableTag"] = "0"
		cloneID, err := wire.NewID()
		if err != nil {
			return err
		}
		if err := persistSpecification(ctx, tx, cloneID, operator, clone, false); err != nil {
			return err
		}
		if err := RecordHistory(ctx, tx, cloneID, "", "add", operator); err != nil {
			return err
		}
	}
	return nil
}

func (s service) deleteSpecification(tx *sql.Tx, r *http.Request, _ wire.Object) (wire.Result, error) {
	id := r.URL.Query().Get("id")
	if strings.TrimSpace(id) == "" {
		return wire.MissingID(), nil
	}
	ctx := r.Context()
	if err := preparation.LockCatalog(ctx, tx); err != nil {
		return wire.Result{}, err
	}
	if V535Enabled(ctx, tx) {
		var svcName, appID, tm, paramName, enableTag string
		err := tx.QueryRowContext(ctx, `SELECT service_name,app_id,template_match,parameter_name,coalesce(nullif(enable_tag,''),'1')
 FROM `+Table+` WHERE id=$1`, id).Scan(&svcName, &appID, &tm, &paramName, &enableTag)
		if err == sql.ErrNoRows {
			return wire.Success(nil), nil
		}
		if err != nil {
			return wire.Result{}, err
		}
		if enableTag == "1" {
			var enabledCount int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM `+Table+`
 WHERE service_name=$1 AND app_id=$2 AND template_match=$3 AND coalesce(nullif(enable_tag,''),'1')='1'`,
				svcName, appID, tm).Scan(&enabledCount); err != nil {
				return wire.Result{}, err
			}
			if enabledCount <= 1 {
				return wire.Bad("生效规格只剩下一条数据，不能删除"), nil
			}
		}
		// DeploySpecificationNoticeUtil.deleteNotice: cascade delete matching parameter across all specificationTypes.
		rows, err := tx.QueryContext(ctx, `SELECT id FROM `+Table+`
 WHERE service_name=$1 AND app_id=$2 AND template_match=$3 AND parameter_name=$4`, svcName, appID, tm, paramName)
		if err != nil {
			return wire.Result{}, err
		}
		var deleteIDs []string
		for rows.Next() {
			var did string
			if err := rows.Scan(&did); err != nil {
				rows.Close()
				return wire.Result{}, err
			}
			deleteIDs = append(deleteIDs, did)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return wire.Result{}, err
		}
		for _, did := range deleteIDs {
			if err := RecordHistory(ctx, tx, did, "", "delete", wire.Actor(r)); err != nil {
				return wire.Result{}, err
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+Table+" WHERE id=$1", did); err != nil {
				return wire.Result{}, err
			}
		}
		return wire.Success(nil), nil
	}
	if err := RecordHistory(ctx, tx, id, "", "delete", wire.Actor(r)); err != nil {
		return wire.Result{}, err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM "+Table+" WHERE id=$1", id)
	return wire.Success(nil), err
}

const duplicateSpecification = "关键字（服务名称+APPID+资源栈名称+变量名）重复"

func specificationKey(in wire.Object) []any {
	return []any{wire.Str(in["serviceName"]), wire.Str(in["appId"]), wire.Str(in["templateMatch"]), wire.Str(in["parameterName"])}
}

func matchingSpecification(ctx context.Context, tx *sql.Tx, key []any) (string, int, error) {
	var count int
	var id string
	if V535Enabled(ctx, tx) && len(key) == 5 {
		err := tx.QueryRowContext(ctx, `SELECT coalesce(min(id), ''),count(*) FROM `+Table+
			` WHERE service_name=$1 AND app_id=$2 AND template_match=$3 AND parameter_name=$4 AND coalesce(nullif(specification_type,''),'默认规格')=$5`, key...).Scan(&id, &count)
		return id, count, err
	}
	err := tx.QueryRowContext(ctx, `SELECT coalesce(min(id), ''),count(*) FROM `+Table+
		` WHERE service_name=$1 AND app_id=$2 AND template_match=$3 AND parameter_name=$4`, key[:4]...).Scan(&id, &count)
	return id, count, err
}

func checkSpecificationKey(ctx context.Context, tx *sql.Tx, in wire.Object, id string) (string, error) {
	key := specificationKey(in)
	if reason, err := checkSpecificationCatalog(ctx, tx, key); reason != "" || err != nil {
		return reason, err
	}
	if V535Enabled(ctx, tx) {
		specType := strings.TrimSpace(wire.Str(in["specificationType"]))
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
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+preparation.CatalogTable+
		` WHERE service_name=$1 AND app_id=$2 AND template_match=$3)`, key[:3]...).Scan(&found); err != nil {
		return "", err
	}
	if !found {
		return "对应服务列表记录不存在", nil
	}
	return "", nil
}

func persistSpecification(ctx context.Context, tx *sql.Tx, id, operator string, in wire.Object, update bool) error {
	values := []any{id, operator}
	values = append(values, specificationKey(in)...)
	for _, k := range []string{"cpuApply", "cpuLimit", "memoryApply", "memoryLimit"} {
		values = append(values, wire.Str(in[k]))
	}
	values = append(values, in["nodeApply"], preparation.Text(in["description"]))
	if V535Enabled(ctx, tx) {
		specType := strings.TrimSpace(wire.Str(in["specificationType"]))
		if specType == "" {
			specType = defaultSpecificationType
		}
		enableTag := strings.TrimSpace(wire.Str(in["enableTag"]))
		if enableTag == "" {
			enableTag = "1"
		}
		if update {
			values = append(values, specType)
			_, err := tx.ExecContext(ctx, `UPDATE `+Table+` SET service_name=$3,app_id=$4,template_match=$5,
 parameter_name=$6,cpu_apply=$7,cpu_limit=$8,memory_apply=$9,memory_limit=$10,node_apply=$11,
 last_updated_by=coalesce(nullif($2,''),last_updated_by),last_updated_time=clock_timestamp(),description=coalesce($12,description),
 specification_type=coalesce(nullif($13,''),specification_type) WHERE id=$1`, values...)
			return err
		}
		values = append(values, enableTag, specType)
		_, err := tx.ExecContext(ctx, `INSERT INTO `+Table+` (id,created_by,last_updated_by,service_name,app_id,template_match,
 parameter_name,cpu_apply,cpu_limit,memory_apply,memory_limit,node_apply,description,enable_tag,specification_type,created_time,last_updated_time)
 VALUES($1,$2,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,clock_timestamp(),clock_timestamp())`, values...)
		return err
	}
	if update {
		_, err := tx.ExecContext(ctx, `UPDATE `+Table+` SET service_name=$3,app_id=$4,template_match=$5,
 parameter_name=$6,cpu_apply=$7,cpu_limit=$8,memory_apply=$9,memory_limit=$10,node_apply=$11,
 last_updated_by=coalesce(nullif($2,''),last_updated_by),last_updated_time=clock_timestamp(),description=coalesce($12,description) WHERE id=$1`, values...)
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO `+Table+` (id,created_by,last_updated_by,service_name,app_id,template_match,
 parameter_name,cpu_apply,cpu_limit,memory_apply,memory_limit,node_apply,description,created_time,last_updated_time)
 VALUES($1,$2,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,clock_timestamp(),clock_timestamp())`, values...)
	return err
}

func (s service) viewSpecifications(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, preparation.BookLimit))
	if err != nil {
		wire.Write(w, r, wire.SystemError())
		return
	}
	data, problem := wire.ParseJSON(string(raw), '[')
	if problem != "" {
		wire.Write(w, r, wire.Bad(problem+"  请检查参数中的JSON类型参数"))
		return
	}
	request, ok := data.([]any)
	if !ok {
		wire.Write(w, r, wire.Result{Code: "201", Message: "api请求数据解析失败"})
		return
	}
	for _, value := range request {
		if entry := wire.AsObject(value); entry == nil {
			wire.Write(w, r, wire.Bad("列表对象实体不能为空"))
			return
		} else if msg := missingSpecificationFields(entry, 3); msg != "" {
			wire.Write(w, r, wire.Bad(msg))
			return
		}
	}
	if len(request) == 0 {
		wire.Write(w, r, wire.PreparationMessage("查询成功"))
		return
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		wire.Write(w, r, wire.SystemError())
		return
	}
	preparation.WriteTx(s.Service, w, r, func(tx *sql.Tx) (wire.Result, error) {
		rows, err := Rows(r.Context(), tx, `
 JOIN jsonb_array_elements($1::jsonb) WITH ORDINALITY AS requested(v,position)
 ON service_name=v->>'serviceName' AND app_id=v->>'appId' AND template_match=v->>'templateMatch'
 AND (coalesce(v->>'parameterName','')='' OR parameter_name=v->>'parameterName')
 ORDER BY requested.position,parameter_name,id`, string(encoded))
		if err != nil {
			return wire.Result{}, err
		}
		values := make([]wire.Object, 0, len(rows)*5)
		for _, row := range rows {
			values = append(values, row.Parameters()...)
		}
		return wire.Result{Code: "200", Message: "查询成功", Data: values}, nil
	})
}

var ParameterSuffixes = [...]string{"CPU", "CPULimit", "Memory", "MemoryLimit", "Replicas"}

func ParameterName(parameter, suffix string) string {
	return "spec@" + parameter + suffix
}

func (row Row) Parameters() []wire.Object {
	fieldValues := [len(ParameterSuffixes)]string{row.cpu, row.cpuLimit, row.memory, row.memoryLimit, strconv.FormatInt(row.nodes, 10)}
	values := make([]wire.Object, 0, len(ParameterSuffixes))
	for i, suffix := range ParameterSuffixes {
		values = append(values, wire.Object{"serviceName": row.service, "appId": row.application.String, "templateMatch": row.template.String,
			"parameterName": row.parameter, "specParameterName": ParameterName(row.parameter, suffix), "specParameterValue": fieldValues[i]})
	}
	return values
}
