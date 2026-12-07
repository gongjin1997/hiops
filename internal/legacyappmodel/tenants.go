package legacyappmodel

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const TenantPrefix = ServicePrefix + "/tenantData"
const tenantFamily = "op_tenants_t"

var tenantIdentities = []string{"enterpriseId", "projectId", "account"}
var tenantCloudFields = []string{
	"enterpriseId", "enterpriseName", "projectId", "projectName", "account", "accountName", "region", "regionName",
	"azone", "azName", "securityAreaName", "securityArea", "flavorType", "flavor", "imageId", "number", "alias",
}
var tenantEditableFields = []string{
	"region", "regionName", "azone", "azName", "securityArea", "securityAreaName", "flavor", "flavorType", "bizType",
	"flavorName", "imageId", "imageName", "number", "alias", "volumes", "imageVolumes", "extendParam", "e4xObject", "serviceList",
}

func (s service) registerTenants(mux *http.ServeMux, access func(http.Handler) http.Handler) {
	for route, op := range map[string]operation{
		"createSubTenant": s.createTenantResources, "saveTenatDatas": s.saveTenantData, "queryTenatDatas": s.queryTenantData, "modifyTenatDatas": s.modifyTenantData,
	} {
		mux.Handle("POST "+TenantPrefix+"/"+route, access(s.handle(op)))
	}
}

func validateTenantCloud(in document, prefix string) error {
	for _, key := range tenantCloudFields {
		if v := in.string(key); strings.TrimSpace(v) == "" || len(v) > 255 {
			return modelError("请求参数的" + prefix + key + "不能为空或超长!")
		}
	}
	for _, kind := range []string{"volumes", "imageVolumes"} {
		raw, known := in[kind].([]any)
		if !known && in[kind] != nil || len(raw) > 100 || kind == "imageVolumes" && len(raw) == 0 {
			return modelError("请求参数" + prefix + kind + "无效")
		}
		for _, v := range in.objects(kind) {
			if v.string("volume_size") == "" || v.string("volume_category") == "" {
				return modelError("磁盘配置的 volume_size 和 volume_category 不能为空")
			}
		}
	}
	if raw := in["extendParam"]; raw != nil {
		extend := objectField(in, "extendParam")
		for _, field := range []string{"charge_type", "period_type", "period_num"} {
			if extend.string(field) == "" {
				return modelError("请求参数extendParam.charge_type/period_type/period_num不能为空!")
			}
		}
	}
	return nil
}

func (s service) saveTenantData(r *http.Request, in document) (reply, error) {
	if err := validateTenantCloud(in, ""); err != nil {
		return reply{}, err
	}
	e4x := objectField(in, "e4xObject")
	if e4x == nil {
		return reply{}, modelError("请求参数e4xObject对象不能为空!")
	}
	if err := validateTenantCloud(e4x, "e4xObject."); err != nil {
		return reply{}, err
	}
	ctx, app, actor := r.Context(), appID(r), r.Header.Get("userid")
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	var duplicate bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2
 AND payload->>'enterpriseId'=$3 AND payload->>'projectId'=$4 AND payload->>'recordKind' IS DISTINCT FROM $5)`,
		tenantFamily, app, in.string("enterpriseId"), in.string("projectId"), modelEC2TenantKind).Scan(&duplicate); err != nil {
		return reply{}, err
	}
	if duplicate {
		return reply{}, modelError("相同企业租户和项目下不能重复添加数据!")
	}
	id, now := uuid(), time.Now().Format(timeFormat)
	row := document{"tenantId": id, "appId": app, "createBy": actor, "createDate": now, "lasteUpdateBy": actor, "lasteUpadteDate": now}
	for _, key := range tenantCloudFields {
		row[key] = in.string(key)
	}
	for _, key := range tenantEditableFields {
		if value, present := in[key]; present {
			row[key] = value
		}
	}
	if err = saveDocument(ctx, tx, tenantFamily, id, row); err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "tenant.data.save", id)
	return reply{Code: "200", Data: row}, nil
}

func (s service) modifyTenantData(r *http.Request, in document) (reply, error) {
	id := in.string("tid")
	if id == "" || len(id) > 255 {
		return reply{}, modelError("传入的参数tid不能为空或超长")
	}
	ctx, app := r.Context(), appID(r)
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	row, err := findDocument(ctx, tx, tenantFamily, id, "tenantId", app, false)
	if errors.Is(err, sql.ErrNoRows) || err == nil && row.string("recordKind") == modelEC2TenantKind {
		return reply{}, modelError("传入的数据id不存在或不可编辑")
	}
	if err != nil {
		return reply{}, err
	}
	for _, key := range tenantIdentities {
		if row.string(key) != in.string(key) {
			return reply{}, modelError(key + "字段不能进行修改!")
		}
	}
	for _, key := range tenantEditableFields {
		if v, ok := in[key]; ok && v != nil {
			if str, ok := v.(string); ok && str == "" {
				continue
			}
			if xs, ok := v.([]any); ok && len(xs) == 0 && (key == "volumes" || key == "imageVolumes") {
				continue
			}
			row[key] = v
		}
	}
	if err := validateTenantCloud(row, ""); err != nil {
		return reply{}, err
	}
	if nested := objectField(row, "e4xObject"); nested == nil {
		return reply{}, modelError("请求参数e4xObject对象不能为空!")
	} else if err := validateTenantCloud(nested, "e4xObject."); err != nil {
		return reply{}, err
	}
	row["lasteUpdateBy"], row["lasteUpadteDate"] = r.Header.Get("userid"), time.Now().Format(timeFormat)
	if err = saveDocument(ctx, tx, tenantFamily, id, row); err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "tenant.data.modify", id)
	return reply{Code: "200"}, nil
}

func (s service) queryTenantData(r *http.Request, in document) (reply, error) {
	app := appID(r)
	if requested := in.string("appid"); requested != "" && requested != app {
		return reply{}, modelError("不能查询当前应用范围外的租户")
	}
	page, size, err := pagination(in)
	if err != nil {
		return reply{}, err
	}
	query := `SELECT id,payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2
 AND ($3='' OR id=$3) AND ($4='' OR payload->>'enterpriseId'=$4)
 AND ($5='' OR payload->>'projectId'=$5) AND ($6='' OR payload->>'account'=$6)
 ORDER BY payload->>'lasteUpadteDate' DESC NULLS LAST,seq DESC`
	args := []any{tenantFamily, app, in.string("tenantId"), in.string("enterpriseId"), in.string("projectId"), in.string("account")}
	if page > 0 {
		query += " LIMIT $7 OFFSET $8"
		args = append(args, size, (page-1)*size)
	}
	rows, err := s.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		return reply{}, fmt.Errorf("query tenant data: %w", err)
	}
	data, err := readDocuments(rows, "tenantId")
	return reply{Code: "200", Data: data}, err
}
