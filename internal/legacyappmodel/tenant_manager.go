package legacyappmodel

import (
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const TenantManagerPrefix = ServicePrefix + "/tenantManagerData"
const tenantManagerFamily = "op_tenant_manager_data_t"

func (s service) registerTenantManager(mux *http.ServeMux, access func(http.Handler) http.Handler) {
	for name, handler := range map[string]operation{
		"query": s.queryTenantManager, "save": s.saveTenantManager,
		"modify": s.modifyTenantManager, "delete": s.deleteTenantManager,
	} {
		mux.Handle("POST "+TenantManagerPrefix+"/"+name, access(s.handle(handler)))
	}
}

func (s service) saveTenantManager(r *http.Request, in document) (reply, error) {
	return s.writeTenantManager(r, in, false)
}

func (s service) modifyTenantManager(r *http.Request, in document) (reply, error) {
	return s.writeTenantManager(r, in, true)
}

func (s service) writeTenantManager(r *http.Request, in document, update bool) (reply, error) {
	if err := validateTenantManager(in); err != nil {
		return reply{}, err
	}
	ctx, app, actor := r.Context(), appID(r), r.Header.Get("userid")
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	id := uuid()
	now := time.Now().Format(timeFormat)
	entry := document{"id": id, "appId": app, "createdBy": actor, "createdDate": now}
	if update {
		id = in.string("id")
		if id == "" || len(id) > 255 {
			return reply{}, modelError("id不能为空或超长")
		}
		entry, err = findDocument(ctx, tx, tenantManagerFamily, id, "id", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return reply{}, modelError("租户管理数据不存在或不可编辑")
		}
		if err != nil {
			return reply{}, err
		}
	}
	for _, key := range []string{"tenantObject", "e4xObject", "e4pObject"} {
		entry[key] = in[key]
	}
	entry["lastUpdatedBy"], entry["lastUpdatedDate"] = actor, now
	if err = saveDocument(ctx, tx, tenantManagerFamily, id, entry); err != nil {
		return reply{}, err
	}
	if err = tx.Commit(); err != nil {
		return reply{}, err
	}
	action := "tenant.manager.save"
	if update {
		action = "tenant.manager.modify"
	}
	s.record(r, action, id)
	return reply{Code: "200", Data: entry}, nil
}

func objectField(in document, key string) document {
	v, _ := in[key].(map[string]any)
	return v
}

func validateTenantManager(in document) error {
	tenant := objectField(in, "tenantObject")
	if tenant == nil {
		return modelError("租户对象不能为空")
	}
	requiredFields := []struct{ key, message string }{
		{"enterpriseName", "企业名称不能为空"}, {"enterprise", "企业不能为空"},
		{"enterpriseType", "企业类型不能为空"}, {"accountName", "根账号名称不能为空"}, {"account", "根账号不能为空"},
	}
	for _, f := range requiredFields {
		if value := tenant.string(f.key); strings.TrimSpace(value) == "" || len(value) > 255 {
			return modelError(f.message)
		}
	}
	for _, key := range []string{"e4xObject", "e4pObject"} {
		section := objectField(in, key)
		if section == nil {
			return modelError(key + "不能为空")
		}
		if objectField(section, "regionInfo") == nil {
			return modelError("租户区域信息不能为空")
		}
		if key == "e4xObject" && objectField(section, "e4xTenant") == nil {
			return modelError("租户企业信息不能为空")
		}
		if err := validateTenantServiceList(section, key); err != nil {
			return err
		}
		if extra := section["otherSecurityAreas"]; extra != nil {
			areas, ok := extra.([]any)
			if !ok || len(areas) > 100 {
				return modelError("附加安全区格式无效")
			}
			for _, area := range section.objects("otherSecurityAreas") {
				if objectField(area, "regionInfo") == nil {
					return modelError("附加安全区的区域信息不能为空")
				}
				if err := validateTenantServiceList(area, key); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func validateTenantServiceList(section document, owner string) error {
	values, ok := section["serviceList"].([]any)
	if !ok || len(values) > 100 {
		return modelError("租户服务信息须为数组，最多 100 项")
	}
	seen := map[string]bool{}
	for _, service := range section.objects("serviceList") {
		name := service.string("serviceName")
		if strings.TrimSpace(name) == "" || len(name) > 255 {
			return modelError("服务名称不能为空或超长")
		}
		if seen[name] {
			return modelError(owner + "服务名称存在重复")
		}
		seen[name] = true
	}
	return nil
}

func (s service) queryTenantManager(r *http.Request, in document) (reply, error) {
	page, size, err := pagination(in)
	if err != nil {
		return reply{}, err
	}
	sql := `SELECT id,payload FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2
 AND ($3='' OR coalesce(payload#>>'{tenantObject,enterprise}',payload->>'enterprise')=$3)
 AND ($4='' OR coalesce(payload#>>'{tenantObject,accountName}',payload->>'accountName')=$4)
 ORDER BY payload->>'lastUpdatedDate' DESC NULLS LAST,seq DESC`
	args := []any{tenantManagerFamily, appID(r), in.string("enterprise"), fieldAlias(in, "account_name", "accountName")}
	if page > 0 {
		sql += " LIMIT $5 OFFSET $6"
		args = append(args, size, (page-1)*size)
	}
	rows, err := s.db.QueryContext(r.Context(), sql, args...)
	if err != nil {
		return reply{}, err
	}
	records, err := readDocuments(rows, "id")
	if err != nil {
		return reply{}, fmt.Errorf("read tenant manager: %w", err)
	}
	return reply{Code: "200", Data: records}, nil
}

func (s service) deleteTenantManager(r *http.Request, in document) (reply, error) {
	id := in.string("id")
	if id == "" || len(id) > 255 {
		return reply{}, modelError("id不能为空或超长")
	}
	tx, err := s.lockWrites(r.Context())
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(r.Context(), `DELETE FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, tenantManagerFamily, id, appID(r))
	if err != nil {
		return reply{}, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return reply{}, err
	}
	if count == 0 {
		return reply{}, modelError("租户管理数据不存在或不可删除")
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "tenant.manager.delete", id)
	return reply{Code: "200"}, nil
}
