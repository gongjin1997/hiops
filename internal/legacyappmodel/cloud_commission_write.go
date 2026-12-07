package legacyappmodel

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"
)

func (s service) writeCloudCommission(r *http.Request, in document, edit bool) (reply, error) {
	ctx, app, actor := r.Context(), appID(r), r.Header.Get("userid")
	role := in.string("commissionRole")
	if app == "" || actor == "" || role != "Manager" && role != "Owner" {
		return reply{}, modelError("委托连接需要有效应用、操作人和授权角色")
	}
	for _, key := range []string{"enterpriseName", "projectName"} {
		if len(in.string(key)) > 512 {
			return reply{}, modelError("云委托账号名称过长")
		}
	}
	id, project, enterprise := in.string("id"), in.string("project"), in.string("enterprise")
	if edit {
		if !groupKey.MatchString(id) || len(id) > 255 || project != "" || enterprise != "" {
			return reply{}, modelError("请指定有效账号标识，企业和项目不能修改")
		}
		if s.configuredCloudConnection(id) {
			return reply{}, modelError("云连接账号正由环境提供方配置使用")
		}
		current, err := s.readOwnedCloudConnection(ctx, app, id)
		if err != nil {
			return reply{}, err
		}
		project, enterprise = current.string("project"), current.string("enterprise")
	} else {
		id = uuid()
	}
	if !groupKey.MatchString(project) || len(project) > 255 || strings.TrimSpace(enterprise) == "" ||
		len(enterprise) > 255 || strings.ContainsAny(enterprise, "\r\n\x00") {
		return reply{}, modelError("云委托账号的项目或企业无效")
	}

	issuer, token, err := s.cloudCommissionSession(ctx, app, project)
	if err != nil {
		return reply{}, err
	}
	grant, err := s.provider.cloudRuntime.requestCommissionToken(ctx, issuer.string("project"), project, role, token)
	if err != nil {
		return reply{}, err
	}
	if grant == "" {
		return reply{}, modelError("云项目未授权该委托角色")
	}

	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	now := time.Now().Format(timeFormat)
	row := document{"id": id, "appId": app, "enterprise": enterprise, "project": project,
		"createdBy": actor, "createdDate": now}
	action := "cloud.account.save"
	if edit {
		row, err = findDocument(ctx, tx, cloudAccountFamily, id, "id", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return reply{}, modelError("此id对应的云连接账号不存在")
		}
		if err != nil {
			return reply{}, err
		}
		if pendingCloudAccountAuthorization(row) {
			return reply{}, modelError("云连接授权仍待核对")
		}
		if row.string("enterprise") != enterprise || row.string("project") != project {
			return reply{}, modelError("云连接账号范围已变化，请重新查询")
		}
		action = "cloud.account.update"
	} else {
		var exists bool
		err = tx.QueryRowContext(ctx, `
SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE family=$1 AND payload->>'appId'=$2
 AND payload->>'enterprise'=$3 AND payload->>'project'=$4)`, cloudAccountFamily, app, enterprise, project).Scan(&exists)
		if err != nil {
			return reply{}, err
		}
		if exists {
			return reply{}, modelError("当前企业与项目下已经存在云连接账号")
		}
	}
	for _, key := range []string{"enterpriseName", "projectName"} {
		if value, ok := in[key].(string); ok {
			row[key] = value
		}
	}
	for _, field := range []string{"sealedSecret", "secret", "authorization", "access_token", "token"} {
		delete(row, field)
	}
	row["account"], row["useCommission"], row["commissionRole"] = issuer.string("account"), "true", role
	row["credentialMode"], row["lastUpdatedBy"], row["lastUpdatedDate"] = "commission", actor, now
	if edit {
		if err = saveDocument(ctx, tx, cloudAccountFamily, id, row); err != nil {
			return reply{}, err
		}
		err = tx.Commit()
	} else {
		err = s.saveAuthorizedCloudConnection(r, tx, row)
	}
	if err != nil {
		return reply{}, err
	}
	s.record(r, action, id)
	return reply{Code: "200", Data: publicCloudAccount(row)}, nil
}

func (s service) configuredCloudConnection(id string) bool {
	if s.provider == nil || s.provider.cloudRuntime == nil {
		return false
	}
	settings := s.provider.cloudRuntime.catalog
	return id != "" && (id == settings.CommissionIssuerID || id == settings.OrderAccountID)
}
