package legacyappmodel

import (
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"

	"liveops/internal/legacyobject"
)

const CloudAccountPrefix = ServicePrefix + "/iamAccount"
const cloudAccountFamily = "dp_iamaccount"

func (s service) queryCloudAccounts(r *http.Request, in document) (reply, error) {
	page, size, err := pagination(in)
	if err != nil {
		return reply{}, err
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	criteria := ` FROM liveops_deployment_doc
WHERE family=$1 AND payload->>'appId'=$2
  AND ($3='' OR id=$3) AND ($4='' OR payload->>'enterprise'=$4)
  AND ($5='' OR payload->>'account'=$5) AND ($6='' OR payload->>'project'=$6)`
	args := []any{cloudAccountFamily, appID(r), in.string("id"), in.string("enterprise"), in.string("account"), in.string("project")}
	out := reply{Code: "200"}
	query := `SELECT id, payload - ARRAY['secret','sealedSecret','password','token','accessToken','securityToken']::text[]` + criteria +
		" ORDER BY payload->>'lastUpdatedDate' DESC NULLS LAST,seq DESC"
	if page > 0 {
		var total int
		if err := tx.QueryRowContext(ctx, "SELECT count(*)"+criteria, args...).Scan(&total); err != nil {
			return reply{}, err
		}
		out.Total = &total
		args = append(args, size, (page-1)*size)
		query += " LIMIT $7 OFFSET $8"
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return reply{}, err
	}
	accounts, err := readDocuments(rows, "id")
	if err != nil {
		return reply{}, err
	}
	for i, account := range accounts {
		accounts[i] = publicCloudAccount(account)
	}
	out.Data = accounts
	return out, tx.Commit()
}

func (s service) registerCloudAccounts(m *http.ServeMux, access func(http.Handler) http.Handler) {
	for name, op := range map[string]operation{
		"query": s.queryCloudAccounts, "save": s.saveCloudAccount, "update": s.updateCloudAccount, "delete": s.deleteCloudAccount,
		"check": s.checkCloudAccount, "queryRoleCommissions": s.queryCloudRoles,
	} {
		m.Handle("POST "+CloudAccountPrefix+"/"+name, access(s.handle(op)))
	}
}

func publicCloudAccount(entry document) document {
	view := document{"secret": "******"}
	for _, key := range []string{
		"id", "appId", "enterprise", "enterpriseName", "project", "projectName", "account", "useCommission",
		"commissionRole", "accountAuthPhase", "createdBy", "createdDate", "lastUpdatedBy", "lastUpdatedDate",
	} {
		if value, present := entry[key]; present {
			view[key] = value
		}
	}
	return view
}

func (s service) saveCloudAccount(r *http.Request, in document) (reply, error) {
	return s.writeCloudAccount(r, in, false)
}

func (s service) updateCloudAccount(r *http.Request, in document) (reply, error) {
	return s.writeCloudAccount(r, in, true)
}

func (s service) writeCloudAccount(r *http.Request, in document, edit bool) (reply, error) {
	switch in.string("useCommission") {
	case "false":
	case "true":
		return s.writeCloudCommission(r, in, edit)
	default:
		return reply{}, modelError("请求参数useCommission必须为 true 或 false")
	}
	if len(in.string("account")) > 255 || len(in.string("enterpriseName")) > 512 || len(in.string("projectName")) > 512 {
		return reply{}, modelError("云连接账号信息过长")
	}
	ctx, app, actor := r.Context(), appID(r), r.Header.Get("userid")
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	id, now := uuid(), time.Now().Format(timeFormat)
	var row document
	if edit {
		id = in.string("id")
		if id == "" || len(id) > 255 {
			return reply{}, modelError("请求参数id不能为空或超长")
		}
		if in.string("enterprise") != "" || in.string("project") != "" {
			return reply{}, modelError("不允许修改 enterprise 或 project 的值")
		}
		row, err = findDocument(ctx, tx, cloudAccountFamily, id, "id", app, false)
		if errors.Is(err, sql.ErrNoRows) {
			return reply{}, modelError("此id对应的iam账号不存在")
		}
		if err != nil {
			return reply{}, err
		}
		if pendingCloudAccountAuthorization(row) {
			return reply{}, modelError("云连接授权仍待核对")
		}
		if row.string("credentialMode") != "manual" && (strings.TrimSpace(in.string("account")) == "" ||
			in.string("secret") == "" || in.string("secret") == "******") {
			return reply{}, modelError("切换手工连接时须重新提供账号和密钥")
		}
	} else {
		enterprise, project := in.string("enterprise"), in.string("project")
		if strings.TrimSpace(enterprise) == "" || len(enterprise) > 255 || strings.TrimSpace(project) == "" || len(project) > 255 {
			return reply{}, modelError("请求参数 enterprise 和 project 不能为空或超长")
		}
		var exists bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc
WHERE family=$1 AND payload->>'appId'=$2 AND payload->>'enterprise'=$3 AND payload->>'project'=$4)`,
			cloudAccountFamily, app, enterprise, project).Scan(&exists)
		if err != nil {
			return reply{}, err
		}
		if exists {
			return reply{}, modelError("当前企业与项目下已经存在云连接账号")
		}
		row = document{
			"id": id, "appId": app, "enterprise": enterprise, "project": project,
			"createdBy": actor, "createdDate": now, "credentialMode": "manual",
		}
	}
	oldAccount := row.string("account")
	for _, key := range []string{"account", "projectName", "enterpriseName"} {
		if value, present := in[key].(string); present {
			row[key] = value
		}
	}
	if strings.TrimSpace(row.string("account")) == "" {
		return reply{}, modelError("请求参数account不能为空")
	}
	secret, _ := in["secret"].(string)
	if secret == "" || secret == "******" {
		if !edit || row.string("sealedSecret") == "" || oldAccount != row.string("account") {
			return reply{}, modelError("新建或更换账号须提供密钥")
		}
	} else {
		if len(secret) > 8192 {
			return reply{}, modelError("密钥超过长度限制")
		}
		sealed, err := legacyobject.SealCredential(s.credentialKey, cloudCredentialOwner(app, id), secret)
		if err != nil {
			return reply{}, modelError("云连接账号加密密钥尚未配置")
		}
		row["sealedSecret"] = base64.StdEncoding.EncodeToString(sealed)
	}
	for _, field := range []string{"secret", "authorization", "access_token", "token"} {
		delete(row, field)
	}
	row["credentialMode"] = "manual"
	row["useCommission"], row["commissionRole"] = "false", "noRole"
	row["lastUpdatedBy"], row["lastUpdatedDate"] = actor, now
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
	action := "cloud.account.save"
	if edit {
		action = "cloud.account.update"
	}
	s.record(r, action, id)
	return reply{Code: "200", Data: publicCloudAccount(row)}, nil
}

func cloudCredentialOwner(app, id string) string {
	return "appdeploy.cloud-account\x00" + app + "\x00" + id
}

func (s service) deleteCloudAccount(r *http.Request, in document) (reply, error) {
	id := in.string("id")
	if id == "" || len(id) > 255 {
		return reply{}, modelError("请求参数id不能为空或超长")
	}
	ctx, app := r.Context(), appID(r)
	tx, err := s.lockWrites(ctx)
	if err != nil {
		return reply{}, err
	}
	defer tx.Rollback()
	row, err := findDocument(ctx, tx, cloudAccountFamily, id, "id", app, false)
	if errors.Is(err, sql.ErrNoRows) {
		return reply{}, modelError("不存在此id所对应的云连接账号")
	}
	if err != nil {
		return reply{}, err
	}
	if mode := row.string("credentialMode"); mode != "manual" && mode != "commission" {
		return reply{}, modelError("历史云连接账号需先核对提供方授权")
	}
	if s.configuredCloudConnection(id) {
		return reply{}, modelError("云连接账号正由环境提供方配置使用")
	}
	var inUse bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE
  (family='dp_ec2template' AND payload->>'createdAppid'=$1 AND (payload->>'account'=$2 OR
    (payload->>'account'=$3 AND payload->>'projectId'=$4 AND payload->>'enterprise'=$5)))
  OR (family='op_tenants_t' AND payload->>'appId'=$1 AND payload->>'recordKind' IS DISTINCT FROM $6 AND
    (payload->>'account'=$2 OR (payload->>'account'=$3 AND payload->>'projectId'=$4 AND payload->>'enterpriseId'=$5)
    OR payload#>>'{e4xObject,account}'=$2 OR (payload#>>'{e4xObject,account}'=$3 AND
      payload#>>'{e4xObject,projectId}'=$4 AND payload#>>'{e4xObject,enterpriseId}'=$5))))`,
		app, id, row.string("account"), row.string("project"), row.string("enterprise"), modelEC2TenantKind).Scan(&inUse)
	if err != nil {
		return reply{}, err
	}
	if inUse {
		return reply{}, modelError("云连接账号正在被云主机模板或租户配置引用")
	}
	if supplied := in.string("project"); supplied != "" && supplied != row.string("project") {
		return reply{}, modelError("不允许撤销其他项目的云权限")
	}
	if s.accountAuthorization() != nil {
		if err := s.applyCloudAccountAuthorization(r, tx, row, true); err != nil {
			return reply{}, err
		}
		s.record(r, "cloud.account.delete", id)
		return reply{Code: "200", Data: document{"id": id}}, nil
	}
	if row.string("accountAuthPhase") != "" {
		return reply{}, modelError("需配置原批量授权提供方并核对云连接授权")
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM liveops_deployment_doc WHERE family=$1 AND id=$2 AND payload->>'appId'=$3`, cloudAccountFamily, id, app); err != nil {
		return reply{}, err
	}
	if err := tx.Commit(); err != nil {
		return reply{}, err
	}
	s.record(r, "cloud.account.delete", id)
	return reply{Code: "200", Data: document{"id": id}}, nil
}
